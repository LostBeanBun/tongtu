package proxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
	"tongtu/internal/mitm"
)

// LookupAllFunc 并查干净解析结果（无 SNI 拨号的候选 IP 来源）。
type LookupAllFunc func(ctx context.Context, host string) []net.IP

type goodEntry struct {
	ip  net.IP
	exp time.Time
}

// SetLookupAll 注入并查解析（隧道路径的多端点候选来源）。可选。
func (p *Proxy) SetLookupAll(f LookupAllFunc) {
	if f != nil {
		p.lookupAll = f
	}
}

// SetLookupAllUncached 注入无缓存并查解析（优选 IP 探测的候选来源）。可选。
func (p *Proxy) SetLookupAllUncached(f LookupAllFunc) {
	if f != nil {
		p.lookupAllUncached = f
	}
}

// EnableMITM 装配无 SNI 反代：ca 为本地根证书，match 判断 host 是否需要反代。
// 可在 New 之后随时调用；重复调用会整体替换名单与证书（托盘运行时开关用）。
func (p *Proxy) EnableMITM(ca *mitm.CA, match func(host string) bool) {
	if p.bufPool == nil {
		p.bufPool = newProxyBufferPool()
	}
	mtr := forwardTransport(8 * time.Second)
	mtr.DialTLSContext = p.dialTLSNoSNI
	mrp := p.reverseProxy(mtr, mitmRewrite, "无 SNI 反代失败", slog.LevelWarn)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := stripPort(r.Host)
		if !match(host) {
			http.Error(w, "host not allowed", http.StatusMisdirectedRequest)
			return
		}
		if r.URL.Host != "" && !strings.EqualFold(stripPort(r.URL.Host), host) {
			http.Error(w, "host mismatch", http.StatusMisdirectedRequest)
			return
		}
		mrp.ServeHTTP(w, r)
	})
	p.mitmMu.Lock()
	oldMtr := p.mtr
	p.mitmCa, p.matchMITM = ca, match
	p.mtr, p.mrp, p.mitmHandler = mtr, mrp, handler
	p.mitmMu.Unlock()
	if oldMtr != nil {
		oldMtr.CloseIdleConnections()
	}
	p.goodMu.Lock()
	p.good = make(map[string]goodEntry)
	p.goodMu.Unlock()
	p.mitmActive.Store(true)
}

// DisableMITM 热停用无 SNI 反代：之后的 CONNECT 不再本地解密（走普通隧道）。
// 已建立的在途连接不受影响，同时回收旧反代传输层的空闲上游连接。
func (p *Proxy) DisableMITM() {
	p.mitmActive.Store(false)
	p.mitmMu.RLock()
	mtr := p.mtr
	p.mitmMu.RUnlock()
	if mtr != nil {
		mtr.CloseIdleConnections()
	}
}

// MITMEnabled 报告无 SNI 反代当前是否启用。
func (p *Proxy) MITMEnabled() bool { return p.mitmActive.Load() }

func (p *Proxy) mitmMatch(host string) bool {
	if !p.mitmActive.Load() {
		return false
	}
	p.mitmMu.RLock()
	match := p.matchMITM
	p.mitmMu.RUnlock()
	return match != nil && match(host)
}

func (p *Proxy) mitmComponents() (*mitm.CA, func(string) bool) {
	p.mitmMu.RLock()
	defer p.mitmMu.RUnlock()
	return p.mitmCa, p.matchMITM
}

func (p *Proxy) mitmHandlerSnapshot() http.Handler {
	p.mitmMu.RLock()
	defer p.mitmMu.RUnlock()
	return p.mitmHandler
}

func (p *Proxy) handleMITMConnect(w http.ResponseWriter, r *http.Request, target string, hs *hostCounters) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	client, br, err := hj.Hijack()
	if err != nil {
		return
	}
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = client.Close()
		return
	}
	_, port, _ := net.SplitHostPort(target)
	if port == "" {
		port = "443"
	}
	if hs == nil {
		hs = p.hosts.get(stripPort(target))
	}
	p.c.tunnels.Add(1)
	if hs != nil {
		hs.tunnels.Add(1)
	}
	p.c.active.Add(1)
	go func() {
		defer p.c.active.Add(-1)
		p.serveMITMOrPassthrough(client, br, target, port, hs)
	}()
}

// serveMITMOrPassthrough 窥探 CONNECT 隧道首 2 字节：
// 若为 TLS ClientHello（0x16 0x03），进入无 SNI 本地解密；否则（如 github.com:22 SSH 等非 TLS 协议）
// 平滑回落为普通透传隧道，避免误拦截非 HTTPS 流量。
func (p *Proxy) serveMITMOrPassthrough(client net.Conn, br *bufio.ReadWriter, target, defaultPort string, hs *hostCounters) {
	var r *bufio.Reader
	if br != nil && br.Reader != nil {
		r = br.Reader
	} else {
		r = bufio.NewReader(client)
	}
	_ = client.SetReadDeadline(time.Now().Add(15 * time.Second))
	hdr, err := r.Peek(2)
	_ = client.SetReadDeadline(time.Time{})
	if err != nil {
		p.log.Debug("MITM 首包探测失败", "target", target, "err", err)
		_ = client.Close()
		return
	}
	if len(hdr) == 2 && !(hdr[0] == 0x16 && hdr[1] == 0x03) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		up, derr := p.dialContext(ctx, "tcp", target)
		cancel()
		if derr != nil {
			p.log.Debug("非 TLS 流量回落透传拨号失败", "target", target, "err", derr)
			_ = client.Close()
			return
		}
		cc := &countingConn{Conn: up, in: &p.c.bytesIn, out: &p.c.bytesOut}
		if hs != nil {
			cc.hostIn, cc.hostOut = &hs.bytesIn, &hs.bytesOut
		}
		p.relayTunnel(client, drainBuffered(r, client), cc)
		return
	}
	p.serveMITMStream(client, r, defaultPort, hs)
}

func (p *Proxy) serveMITMStream(client net.Conn, br *bufio.Reader, defaultPort string, hs *hostCounters) {
	defer client.Close()
	reader := drainBuffered(br, client)
	// 客户端连接上的方向与隧道相反：Read 是上传（bytesOut），Write 是下载（bytesIn）。
	// 统一成「bytes_in = 下载、bytes_out = 上传」，与 CONNECT 隧道和界面 ↓/↑ 保持一致。
	counted := &countingConn{Conn: &bufConn{Conn: client, r: reader}, in: &p.c.bytesOut, out: &p.c.bytesIn}
	if hs != nil {
		counted.hostIn, counted.hostOut = &hs.bytesOut, &hs.bytesIn
	}
	tlsConn := tls.Server(counted, p.tlsServerConfig())
	_ = client.SetDeadline(time.Now().Add(15 * time.Second))
	if err := tlsConn.Handshake(); err != nil {
		p.log.Debug("MITM 客户端握手失败", "err", err)
		return
	}
	_ = client.SetDeadline(time.Time{})
	h := p.mitmHandlerSnapshot()
	if h == nil {
		p.log.Debug("无 SNI 反代未装配，放弃本地解密连接")
		return
	}
	p.serveOneConn(tlsConn, p.withDefaultPort(h, defaultPort))
}

func (p *Proxy) withDefaultPort(next http.Handler, port string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "" {
			if r.URL.Host == "" || strings.EqualFold(stripPort(r.URL.Host), stripPort(r.Host)) {
				target := r.Host
				if port != "" {
					if _, _, err := net.SplitHostPort(target); err != nil {
						target = net.JoinHostPort(target, port)
					}
				}
				r.URL.Host = target
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (p *Proxy) tlsServerConfig() *tls.Config {
	ca, match := p.mitmComponents()
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"http/1.1"},
		GetCertificate: func(chi *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := strings.ToLower(strings.TrimSuffix(chi.ServerName, "."))
			if name == "" {
				return nil, errors.New("缺少 SNI，无法选择证书")
			}
			if ca == nil || match == nil {
				return nil, errors.New("无 SNI 反代未启用")
			}
			if !match(name) {
				return nil, fmt.Errorf("域名 %s 不在反代名单", name)
			}
			return ca.Leaf(name)
		},
	}
}

func (p *Proxy) serveOneConn(conn net.Conn, handler http.Handler) {
	l := &singleConnListener{conn: conn, addr: conn.LocalAddr(), done: make(chan struct{})}
	_ = (&http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 30 * time.Second,
		IdleTimeout:       90 * time.Second,
	}).Serve(l)
}

func (p *Proxy) dialTLSNoSNI(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		host, port = addr, "443"
	}
	dialOne := func(cctx context.Context, ip net.IP) (net.Conn, error) {
		return p.dialOneNoSNI(cctx, network, port, ip)
	}
	if ip, ok := p.goodIP(host); ok {
		if c, err := dialOne(ctx, ip); err == nil {
			return c, nil
		}
		p.forgetGood(host)
	}
	candidates := p.mitmCandidates(ctx, host)
	if len(candidates) == 0 {
		return nil, fmt.Errorf("%s 无干净候选 IP（DoH 全部失败）", host)
	}
	c, winIP, err := dialRace(ctx, candidates, dialOne)
	if err != nil {
		return nil, fmt.Errorf("无 SNI 拨号全部失败（%d 个候选）: %w", len(candidates), err)
	}
	p.rememberGood(host, winIP)
	p.log.Debug("无 SNI 拨号成功", "host", host, "ip", winIP)
	return c, nil
}

func (p *Proxy) dialOneNoSNI(cctx context.Context, network, port string, ip net.IP) (net.Conn, error) {
	raw, derr := p.dialer.DialContext(cctx, network, net.JoinHostPort(ip.String(), port))
	if derr != nil {
		return nil, derr
	}
	tlsCfg := &tls.Config{
		ServerName:         "",
		InsecureSkipVerify: true, // 无 SNI 时无法按主机名匹配 SAN，但仍须在 VerifyConnection 中校验受信任证书链与有效期
		NextProtos:         []string{"http/1.1"},
		MinVersion:         tls.VersionTLS12,
	}
	if !p.skipUpstreamVerify {
		tlsCfg.VerifyConnection = p.verifyNoSNIUpstream
	}
	tc := tls.Client(raw, tlsCfg)
	hctx, cancel := context.WithTimeout(cctx, 8*time.Second)
	defer cancel()
	if herr := tc.HandshakeContext(hctx); herr != nil {
		_ = raw.Close()
		return nil, herr
	}
	return tc, nil
}

// verifyNoSNIUpstream 校验无 SNI 出站握手收到的上游证书链是否由受信任的根 CA 签发且在有效期内，
// 防止路径中间人或被污染的 remote_hosts 用自签/伪造证书劫持 HTTPS 会话。
func (p *Proxy) verifyNoSNIUpstream(cs tls.ConnectionState) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("上游未提供 TLS 证书")
	}
	intermediates := x509.NewCertPool()
	for _, cert := range cs.PeerCertificates[1:] {
		intermediates.AddCert(cert)
	}
	opts := x509.VerifyOptions{
		Roots:         p.upstreamRoots, // nil 表示使用系统根证书库
		Intermediates: intermediates,
		CurrentTime:   time.Now(),
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if _, err := cs.PeerCertificates[0].Verify(opts); err != nil {
		return fmt.Errorf("上游证书链不可信: %w", err)
	}
	return nil
}

func (p *Proxy) mitmCandidates(ctx context.Context, host string) []net.IP {
	var out []net.IP
	seen := make(map[string]bool)
	var ips []net.IP
	lookup := p.lookupAllUncached
	if lookup == nil {
		lookup = p.lookupAll
	}
	if lookup != nil {
		cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
		ips = lookup(cctx, host)
		cancel()
	}
	for _, ip := range ips {
		if ip == nil || ip.IsUnspecified() {
			continue
		}
		if !p.allowLoopback && (ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast()) {
			continue
		}
		key := ip.String()
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, normalizeCandidate(ip))
	}
	return out
}

func normalizeCandidate(ip net.IP) net.IP {
	if v4 := ip.To4(); v4 != nil {
		return v4
	}
	return ip
}

const goodTTL = 10 * time.Minute

// maxGoodEntries 限制优选 IP 缓存的主机数。反代域名支持通配，长时间访问大量
// 子域时缓存不能无限增长；满了随机淘汰一条，热点域名通常会被立刻重新预热。
const maxGoodEntries = 1024

func normalizeGoodHost(host string) string {
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
}

func (p *Proxy) goodIP(host string) (net.IP, bool) {
	host = normalizeGoodHost(host)
	p.goodMu.Lock()
	defer p.goodMu.Unlock()
	e, ok := p.good[host]
	if !ok || !e.exp.After(time.Now()) {
		if ok {
			delete(p.good, host)
		}
		return nil, false
	}
	return e.ip, true
}

func (p *Proxy) rememberGood(host string, ip net.IP) {
	host = normalizeGoodHost(host)
	p.goodMu.Lock()
	defer p.goodMu.Unlock()
	if _, exists := p.good[host]; !exists && len(p.good) >= maxGoodEntries {
		for h := range p.good {
			delete(p.good, h)
			break
		}
	}
	p.good[host] = goodEntry{ip: ip, exp: time.Now().Add(goodTTL)}
}

func (p *Proxy) forgetGood(host string) {
	host = normalizeGoodHost(host)
	p.goodMu.Lock()
	defer p.goodMu.Unlock()
	delete(p.good, host)
}

// ResetNetwork 丢弃与旧网络绑定的状态：优选 IP 缓存与空闲连接。
func (p *Proxy) ResetNetwork() {
	p.goodMu.Lock()
	p.good = make(map[string]goodEntry)
	p.goodMu.Unlock()
	p.tr.CloseIdleConnections()
	p.mitmMu.RLock()
	mtr := p.mtr
	p.mitmMu.RUnlock()
	if mtr != nil {
		mtr.CloseIdleConnections()
	}
}

type singleConnListener struct {
	conn net.Conn
	addr net.Addr
	once sync.Once
	done chan struct{}
}

func (l *singleConnListener) Accept() (net.Conn, error) {
	var c net.Conn
	l.once.Do(func() {
		c = &closeSignalConn{Conn: l.conn, done: l.done}
	})
	if c == nil {
		<-l.done
		return nil, errors.New("singleConnListener: 已耗尽")
	}
	return c, nil
}

func (l *singleConnListener) Close() error { return nil }

func (l *singleConnListener) Addr() net.Addr {
	if l.addr != nil {
		return l.addr
	}
	return l.conn.LocalAddr()
}

type closeSignalConn struct {
	net.Conn
	once sync.Once
	done chan struct{}
}

func (c *closeSignalConn) Close() error {
	err := c.Conn.Close()
	c.once.Do(func() { close(c.done) })
	return err
}

type bufConn struct {
	net.Conn
	r io.Reader
}

func (c *bufConn) Read(p []byte) (int, error) { return c.r.Read(p) }

func stripPort(hostport string) string {
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		return h
	}
	return hostport
}
