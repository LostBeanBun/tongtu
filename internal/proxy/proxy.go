package proxy

import (
	"bufio"
	"context"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"tongtu/internal/mitm"
	"tongtu/internal/resolver"
	"tongtu/internal/rules"
)

type Snapshot struct {
	Requests int64      `json:"requests"`
	Tunnels  int64      `json:"tunnels"` // 累计 CONNECT 隧道数
	Active   int64      `json:"active"`  // 当前活跃隧道数
	BytesIn  int64      `json:"bytes_in"`
	BytesOut int64      `json:"bytes_out"`
	Hosts    []HostStat `json:"hosts,omitempty"` // 按流量排序的前若干主机
}

type counters struct {
	requests atomic.Int64
	tunnels  atomic.Int64
	active   atomic.Int64
	bytesIn  atomic.Int64
	bytesOut atomic.Int64
}

// Proxy 是一个本地正向代理：
type Proxy struct {
	ruleSet            atomic.Pointer[rules.Set]
	lookup             LookupFunc
	log                *slog.Logger
	dialer             *net.Dialer
	tr                 *http.Transport
	rp                 *httputil.ReverseProxy
	c                  counters
	mitmMu             sync.RWMutex
	mitmActive         atomic.Bool
	mitmCa             *mitm.CA
	matchMITM          func(host string) bool
	fragMu             sync.RWMutex
	fragActive         atomic.Bool
	fragOpts           FragmentOptions
	matchFrag          func(host string) bool
	lookupAll          LookupAllFunc
	lookupAllUncached  LookupAllFunc
	mtr                *http.Transport
	mrp                *httputil.ReverseProxy
	mitmHandler        http.Handler
	goodMu             sync.Mutex
	good               map[string]goodEntry
	allowLoopback      bool
	skipUpstreamVerify bool           // 仅单元测试对自签 httptest.NewTLSServer 放行
	upstreamRoots      *x509.CertPool // 仅测试注入自定义根池（nil 表示使用系统根证书）
	warmPort           string
	hosts              *hostTable
	bufPool            *proxyBufferPool
}

// LookupFunc 解析主机名到 IP 列表（生产实现为 resolver.Resolver.Lookup）。
type LookupFunc func(ctx context.Context, host string) ([]net.IP, error)

// New 创建代理实例。
func New(rs *rules.Set, res *resolver.Resolver, log *slog.Logger) *Proxy {
	return NewWithLookup(rs, res.Lookup, log)
}

// NewWithLookup 与 New 相同，但允许注入解析函数（便于测试）。
func NewWithLookup(rs *rules.Set, lookup LookupFunc, log *slog.Logger) *Proxy {
	if log == nil {
		log = slog.Default()
	}
	p := &Proxy{
		lookup: lookup,
		log:    log,
		dialer: &net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		},
		good:    make(map[string]goodEntry),
		hosts:   newHostTable(maxTrackedHosts),
		bufPool: newProxyBufferPool(),
	}
	p.ruleSet.Store(rs)
	p.tr = forwardTransport(10 * time.Second)
	p.tr.DialContext = p.dialContext
	p.rp = p.reverseProxy(&countingTransport{base: p.tr, c: &p.c, hosts: p.hosts}, plainRewrite, "HTTP 转发失败", slog.LevelDebug)
	return p
}

// forwardTransport 是普通转发与无 SNI 反代共用的连接池配置。
func forwardTransport(tlsTimeout time.Duration) *http.Transport {
	return &http.Transport{
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          256,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   tlsTimeout,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true, // 纯透传，不改写 body
	}
}

// reverseProxy 组装两种转发共用的 ReverseProxy：剥离 Alt-Svc、复用缓冲区池，
// 并把上游失败统一成 502。rewrite 决定出站 URL 与 Host 头如何补齐。
func (p *Proxy) reverseProxy(tr http.RoundTripper, rewrite func(*httputil.ProxyRequest), errMsg string, level slog.Level) *httputil.ReverseProxy {
	return &httputil.ReverseProxy{
		Rewrite:        rewrite,
		Transport:      tr,
		ModifyResponse: stripAltSvc,
		BufferPool:     p.bufPool,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			p.log.Log(r.Context(), level, errMsg, "host", r.Host, "err", err)
			http.Error(w, "bad gateway: "+err.Error(), http.StatusBadGateway)
		},
	}
}

// plainRewrite 补全普通 HTTP 转发的出站目标。
func plainRewrite(pr *httputil.ProxyRequest) {
	if pr.Out.URL.Scheme == "" {
		pr.Out.URL.Scheme = "http"
	}
	pr.Out.Host = pr.Out.URL.Host
	pr.Out.Header.Del("Proxy-Connection")
}

// mitmRewrite 补全无 SNI 反代的出站目标；Host 头保持客户端原样（不带端口）。
func mitmRewrite(pr *httputil.ProxyRequest) {
	// MITM 隧道内必须强制出站 HTTPS，避免绝对 URI http:// 绕过无 SNI 拨号降级明文。
	pr.Out.URL.Scheme = "https"
	if pr.Out.URL.Host == "" || !strings.EqualFold(stripPort(pr.Out.URL.Host), stripPort(pr.Out.Host)) {
		pr.Out.URL.Host = pr.Out.Host
	}
	pr.Out.Header.Del("Proxy-Connection")
}

// countingTransport 把普通 HTTP 转发的请求/响应体字节也计入流量统计。
// CONNECT 隧道在字节层面另有 countingConn，两者互不重叠。
type countingTransport struct {
	base  http.RoundTripper
	c     *counters
	hosts *hostTable
}

func (t *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var hs *hostCounters
	if t.hosts != nil {
		host := req.URL.Host
		if host == "" {
			host = req.Host
		}
		hs = t.hosts.get(host)
	}
	if req.Body != nil && req.Body != http.NoBody {
		b := &countingBody{rc: req.Body, n: &t.c.bytesOut}
		if hs != nil {
			b.host = &hs.bytesOut // 请求体 = 上传
		}
		req.Body = b
	}
	resp, err := t.base.RoundTrip(req)
	if resp != nil && resp.Body != nil && resp.StatusCode != http.StatusSwitchingProtocols {
		b := &countingBody{rc: resp.Body, n: &t.c.bytesIn}
		if hs != nil {
			b.host = &hs.bytesIn // 响应体 = 下载
		}
		resp.Body = b
	}
	return resp, err
}

type countingBody struct {
	rc   io.ReadCloser
	n    *atomic.Int64
	host *atomic.Int64
}

func (b *countingBody) Read(p []byte) (int, error) {
	n, err := b.rc.Read(p)
	addBytes(n, b.n, b.host)
	return n, err
}

func (b *countingBody) Close() error { return b.rc.Close() }

func stripAltSvc(resp *http.Response) error {
	resp.Header.Del("Alt-Svc")
	return nil
}

// SetRules 运行时替换白名单规则（托盘切换加速服务组时调用）。并发安全。
func (p *Proxy) SetRules(rs *rules.Set) {
	if rs != nil {
		p.ruleSet.Store(rs)
	}
}

const proxyLoopHeader = "X-Tongtu-Proxy-Hop"

// ServeHTTP 实现 http.Handler。
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.c.requests.Add(1)
	hs := p.hosts.get(requestHost(r))
	if hs != nil {
		hs.requests.Add(1)
	}
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r, hs)
		return
	}
	if r.Header.Get(proxyLoopHeader) != "" {
		http.Error(w, "tongtu proxy: proxy loop detected", http.StatusLoopDetected)
		return
	}
	if !r.URL.IsAbs() {
		if r.Method == http.MethodGet && r.URL.Path == "/proxy.pac" {
			p.servePAC(w, r)
			return
		}
		if r.Host == "" {
			http.Error(w, "tongtu proxy: 请求必须使用绝对 URI", http.StatusBadRequest)
			return
		}
		if isSelfTarget(r.Context(), r.Host, "80") {
			http.Error(w, "tongtu proxy: 不能直接把代理自身作为目标主机", http.StatusBadRequest)
			return
		}
		if isRemoteLoopbackTarget(r.RemoteAddr, r.Host) {
			http.Error(w, "tongtu proxy: 禁止非本机客户端访问回环地址", http.StatusForbidden)
			return
		}
		r.URL.Scheme = "http"
		r.URL.Host = r.Host
	} else {
		if isSelfTarget(r.Context(), r.URL.Host, defaultPortForScheme(r.URL.Scheme)) {
			http.Error(w, "tongtu proxy: 不能将请求转发回代理自身", http.StatusLoopDetected)
			return
		}
		if isRemoteLoopbackTarget(r.RemoteAddr, r.URL.Host) {
			http.Error(w, "tongtu proxy: 禁止非本机客户端访问回环地址", http.StatusForbidden)
			return
		}
	}
	r.Header.Set(proxyLoopHeader, "1")
	p.rp.ServeHTTP(w, r)
}

func (p *Proxy) servePAC(w http.ResponseWriter, r *http.Request) {
	proxyAddr := validPACProxyAddr(r.Host)
	if proxyAddr == "" {
		if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok && la != nil {
			proxyAddr = validPACProxyAddr(la.String())
		}
	}
	rs := p.ruleSet.Load()
	script := "function FindProxyForURL(url, host) { return \"DIRECT\"; }\n"
	if rs != nil {
		script = rs.GeneratePAC(proxyAddr)
	}
	w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = io.WriteString(w, script)
}

// validPACProxyAddr 校验并规范化写入 PAC 脚本的 host:port，拒绝非法 Host 头注入 PAC 指令。
func validPACProxyAddr(raw string) string {
	addr := strings.TrimSpace(raw)
	if addr == "" || strings.ContainsAny(addr, " \t\r\n;\"'\\") {
		return ""
	}
	h, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return ""
	}
	if h == "" || h == "0.0.0.0" {
		h = "127.0.0.1"
	} else if h == "::" {
		h = "::1"
	}
	return net.JoinHostPort(h, port)
}

func defaultPortForScheme(scheme string) string {
	if strings.EqualFold(scheme, "https") {
		return "443"
	}
	return "80"
}

func isSelfTarget(ctx context.Context, target, defaultPort string) bool {
	if target == "" {
		return false
	}
	la, ok := ctx.Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || la == nil {
		return false
	}
	lHost, lPort, err := net.SplitHostPort(la.String())
	if err != nil || lPort == "" {
		return false
	}
	tHost, tPort, err := net.SplitHostPort(target)
	if err != nil {
		tHost, tPort = target, defaultPort
	}
	if tPort != lPort {
		return false
	}
	tHost = strings.Trim(strings.ToLower(strings.TrimSpace(tHost)), "[]")
	lHost = strings.Trim(strings.ToLower(strings.TrimSpace(lHost)), "[]")
	if tHost == lHost {
		return true
	}
	tIP := net.ParseIP(tHost)
	lIP := net.ParseIP(lHost)
	if tHost == "localhost" {
		return lHost == "localhost" || (lIP != nil && (lIP.IsLoopback() || lIP.IsUnspecified()))
	}
	if tIP != nil && (tIP.IsLoopback() || tIP.IsUnspecified()) && lIP != nil && (lIP.IsLoopback() || lIP.IsUnspecified()) {
		return true
	}
	return false
}

// isRemoteLoopbackTarget 拦截非本机客户端经代理访问本机回环地址，
// 防止 listen=0.0.0.0 时局域网设备借代理绕过 control 端口的回环隔离。
func isRemoteLoopbackTarget(remoteAddr, target string) bool {
	if remoteAddr == "" || target == "" {
		return false
	}
	rHost, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		rHost = remoteAddr
	}
	rIP := net.ParseIP(strings.Trim(strings.TrimSpace(rHost), "[]"))
	if rIP == nil || rIP.IsLoopback() {
		return false
	}
	return isLoopbackOrUnspecifiedHost(stripPort(target))
}

func isLoopbackOrUnspecifiedHost(host string) bool {
	h := strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	h = strings.TrimSuffix(h, ".")
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && (ip.IsLoopback() || ip.IsUnspecified())
}

func requestHost(r *http.Request) string {
	if r.URL != nil && r.URL.Host != "" {
		return r.URL.Host
	}
	return r.Host
}

func (p *Proxy) handleConnect(w http.ResponseWriter, r *http.Request, hs *hostCounters) {
	target := r.Host
	if target == "" {
		http.Error(w, "missing CONNECT target", http.StatusBadRequest)
		return
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "443")
	}
	if isSelfTarget(r.Context(), target, "443") {
		http.Error(w, "tongtu proxy: 不能 CONNECT 到代理自身", http.StatusLoopDetected)
		return
	}
	if isRemoteLoopbackTarget(r.RemoteAddr, target) {
		http.Error(w, "tongtu proxy: 禁止非本机客户端访问回环地址", http.StatusForbidden)
		return
	}
	if p.mitmMatch(stripPort(target)) {
		p.handleMITMConnect(w, r, target, hs)
		return
	}
	up, err := p.dialContext(r.Context(), "tcp", target)
	if err != nil {
		p.log.Debug("CONNECT 上游拨号失败", "target", target, "err", err)
		http.Error(w, "upstream unreachable: "+err.Error(), http.StatusBadGateway)
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		_ = up.Close()
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	client, br, err := hj.Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = client.Close()
		_ = up.Close()
		return
	}
	var brReader *bufio.Reader
	if br != nil {
		brReader = br.Reader
	}
	p.startTunnelRelay(client, drainBuffered(brReader, client), up, target, hs)
}

// onlyReader / onlyWriter 屏蔽 *net.TCPConn 的 WriterTo / ReaderFrom 实现，
// 避免 io.CopyBuffer 绕过传入的 bufPool 缓冲区并在 genericCopy 中额外分配 32KB。
type onlyReader struct{ io.Reader }
type onlyWriter struct{ io.Writer }

func closeWrite(c net.Conn) error {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Close()
}

func (p *Proxy) startTunnelRelay(client net.Conn, clientReader io.Reader, up net.Conn, target string, hs *hostCounters) {
	cc := &countingConn{Conn: up, in: &p.c.bytesIn, out: &p.c.bytesOut}
	if hs == nil {
		hs = p.hosts.get(target)
	}
	if hs != nil {
		cc.hostIn, cc.hostOut = &hs.bytesIn, &hs.bytesOut
		hs.tunnels.Add(1)
	}
	var outConn net.Conn = cc
	if opts, ok := p.fragmentOptionsFor(stripPort(target)); ok {
		outConn = &fragmentConn{Conn: cc, opts: opts}
	}
	p.c.tunnels.Add(1)
	p.c.active.Add(1)
	go func() {
		defer p.c.active.Add(-1)
		p.relayTunnel(client, clientReader, outConn)
	}()
}

// relayTunnel 双向转发已建立的隧道连接：复用 bufPool，一侧正常 EOF 时先半关闭写端，
// 避免截断对端仍在传输的响应数据。
func (p *Proxy) relayTunnel(client net.Conn, clientReader io.Reader, up net.Conn) {
	defer client.Close()
	defer up.Close()
	done := make(chan struct{}, 2)
	go func() {
		buf := p.bufPool.Get()
		defer p.bufPool.Put(buf)
		_, err := io.CopyBuffer(onlyWriter{up}, onlyReader{clientReader}, buf)
		if err != nil || closeWrite(up) != nil {
			_ = up.Close()
		}
		done <- struct{}{}
	}()
	go func() {
		buf := p.bufPool.Get()
		defer p.bufPool.Put(buf)
		_, err := io.CopyBuffer(onlyWriter{client}, onlyReader{up}, buf)
		if err != nil || closeWrite(client) != nil {
			_ = client.Close()
		}
		done <- struct{}{}
	}()
	<-done
	<-done
}

func dialRace(ctx context.Context, ips []net.IP, fn func(context.Context, net.IP) (net.Conn, error)) (net.Conn, net.IP, error) {
	if len(ips) == 0 {
		return nil, nil, fmt.Errorf("无候选 IP")
	}
	if len(ips) == 1 {
		c, err := fn(ctx, ips[0])
		if err != nil {
			return nil, nil, err
		}
		return c, ips[0], nil
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type res struct {
		conn net.Conn
		ip   net.IP
		err  error
	}
	ch := make(chan res, len(ips))
	for _, ip := range ips {
		go func(ip net.IP) {
			c, err := fn(rctx, ip)
			ch <- res{c, ip, err}
		}(ip)
	}
	var firstErr error
	for idx := 0; idx < len(ips); idx++ {
		r := <-ch
		if r.err == nil {
			cancel()
			if remaining := len(ips) - idx - 1; remaining > 0 {
				go func(n int) {
					for k := 0; k < n; k++ {
						if rr := <-ch; rr.conn != nil {
							_ = rr.conn.Close()
						}
					}
				}(remaining)
			}
			return r.conn, r.ip, nil
		}
		if firstErr == nil {
			firstErr = r.err
		}
	}
	return nil, nil, firstErr
}

func (p *Proxy) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	rs := p.ruleSet.Load()
	if err == nil && rs != nil && rs.Match(host) {
		ips := p.whitelistIPs(ctx, host)
		if len(ips) > 0 {
			conn, _, derr := dialRace(ctx, ips, func(cctx context.Context, ip net.IP) (net.Conn, error) {
				dctx, cancel := context.WithTimeout(cctx, 8*time.Second)
				defer cancel()
				return p.dialer.DialContext(dctx, network, net.JoinHostPort(ip.String(), port))
			})
			if derr == nil {
				return conn, nil
			}
			p.log.Debug("白名单 IP 直连均失败，回退系统解析", "host", host, "err", derr)
		} else {
			p.log.Debug("干净解析无候选，回退系统解析", "host", host)
		}
	}
	return p.dialer.DialContext(ctx, network, addr)
}

func (p *Proxy) whitelistIPs(ctx context.Context, host string) []net.IP {
	if p.lookupAll != nil {
		cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		ips := p.lookupAll(cctx, host)
		cancel()
		if len(ips) > 0 {
			return ips
		}
	}
	ips, lerr := p.lookup(ctx, host)
	if lerr != nil || len(ips) == 0 {
		return nil
	}
	return ips
}

// SnapshotSummary 返回不含主机明细的统计快照；供界面/托盘高频刷新使用，
// 避免每个刷新周期都拷贝并排序整张主机统计表。
func (p *Proxy) SnapshotSummary() Snapshot {
	return p.snapshot(false)
}

// Snapshot 返回统计快照。
func (p *Proxy) Snapshot() Snapshot {
	return p.snapshot(true)
}

func (p *Proxy) snapshot(withHosts bool) Snapshot {
	snap := Snapshot{
		Requests: p.c.requests.Load(),
		Tunnels:  p.c.tunnels.Load(),
		Active:   p.c.active.Load(),
		BytesIn:  p.c.bytesIn.Load(),
		BytesOut: p.c.bytesOut.Load(),
	}
	if withHosts {
		snap.Hosts = p.hosts.top(topHostsInSnapshot)
	}
	return snap
}

type countingConn struct {
	net.Conn
	in, out         *atomic.Int64
	hostIn, hostOut *atomic.Int64
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	addBytes(n, c.in, c.hostIn)
	return n, err
}

func (c *countingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	addBytes(n, c.out, c.hostOut)
	return n, err
}

func (c *countingConn) CloseWrite() error {
	if cw, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return cw.CloseWrite()
	}
	return c.Conn.Close()
}

// addBytes 把一次读写量同时计入总流量与按主机流量（host 可为 nil）。
func addBytes(n int, total, host *atomic.Int64) {
	if n <= 0 {
		return
	}
	total.Add(int64(n))
	if host != nil {
		host.Add(int64(n))
	}
}

func (p *Proxy) Warm(ctx context.Context, hosts []string, workers int) {
	if workers <= 0 {
		workers = 4
	}
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for _, h := range hosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return
		}
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			defer func() { <-sem }()
			p.warmOne(ctx, h)
		}(h)
	}
	wg.Wait()
}

func (p *Proxy) warmOne(ctx context.Context, host string) {
	if ctx.Err() != nil {
		return // 预热期间服务已经在退出：不发任何请求
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if p.mitmMatch(host) {
		if _, ok := p.goodIP(host); ok {
			return // 已有优选，无需重复
		}
		candidates := p.mitmCandidates(ctx, host)
		if len(candidates) == 0 {
			p.log.Debug("预热：反代域名无干净候选", "host", host)
			return
		}
		port := p.warmPort
		if port == "" {
			port = "443"
		}
		conn, ip, err := dialRace(ctx, candidates, func(cctx context.Context, ip net.IP) (net.Conn, error) {
			return p.dialOneNoSNI(cctx, "tcp", port, ip)
		})
		if err != nil {
			p.log.Debug("预热：反代候选全部失败", "host", host, "candidates", len(candidates), "err", err)
			return
		}
		_ = conn.Close()
		p.rememberGood(host, ip)
		p.log.Info("预热完成（无 SNI 反代优选）", "host", host, "ip", ip)
		return
	}
	if ips := p.whitelistIPs(ctx, host); len(ips) > 0 {
		p.log.Debug("预热完成（干净解析）", "host", host, "ips", len(ips))
	} else {
		p.log.Debug("预热：无干净解析结果", "host", host)
	}
}
