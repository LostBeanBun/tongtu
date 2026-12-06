package proxy

import (
	"context"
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
	Requests int64 `json:"requests"`
	Tunnels  int64 `json:"tunnels"` // 累计 CONNECT 隧道数
	Active   int64 `json:"active"`  // 当前活跃隧道数
	BytesIn  int64 `json:"bytes_in"`
	BytesOut int64 `json:"bytes_out"`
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
	ruleSet           atomic.Pointer[rules.Set]
	lookup            LookupFunc
	log               *slog.Logger
	dialer            *net.Dialer
	tr                *http.Transport
	rp                *httputil.ReverseProxy
	c                 counters
	mitmMu            sync.RWMutex
	mitmActive        atomic.Bool
	mitmCa            *mitm.CA
	matchMITM         func(host string) bool
	lookupAll         LookupAllFunc
	lookupAllUncached LookupAllFunc
	mtr               *http.Transport
	mrp               *httputil.ReverseProxy
	mitmHandler       http.Handler
	goodMu            sync.Mutex
	good              map[string]goodEntry
	allowLoopback     bool
	warmPort          string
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
		good: make(map[string]goodEntry),
	}
	p.ruleSet.Store(rs)
	p.tr = &http.Transport{
		DialContext:           p.dialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          256,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		DisableCompression:    true, // 纯透传，不改写 body
	}
	p.rp = &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			if pr.Out.URL.Scheme == "" {
				pr.Out.URL.Scheme = "http"
			}
			pr.Out.Host = pr.Out.URL.Host
			pr.Out.Header.Del("Proxy-Connection")
		},
		Transport:      p.tr,
		ModifyResponse: stripAltSvc,
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			p.log.Debug("HTTP 转发失败", "host", r.Host, "err", err)
			http.Error(w, "bad gateway: "+err.Error(), http.StatusBadGateway)
		},
	}
	return p
}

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

// ServeHTTP 实现 http.Handler。
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.c.requests.Add(1)
	if r.Method == http.MethodConnect {
		p.handleConnect(w, r)
		return
	}
	if !r.URL.IsAbs() {
		if r.Host == "" {
			http.Error(w, "tongtu proxy: 请求必须使用绝对 URI", http.StatusBadRequest)
			return
		}
		r.URL.Scheme = "http"
		r.URL.Host = r.Host
	}
	p.rp.ServeHTTP(w, r)
}

func (p *Proxy) handleConnect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	if target == "" {
		http.Error(w, "missing CONNECT target", http.StatusBadRequest)
		return
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(target, "443")
	}
	if p.mitmMatch(stripPort(target)) {
		p.handleMITMConnect(w, r, target)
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
	client, _, err := hj.Hijack()
	if err != nil {
		_ = up.Close()
		return
	}
	if _, err := client.Write([]byte("HTTP/1.1 200 Connection Established\r\n\r\n")); err != nil {
		_ = client.Close()
		_ = up.Close()
		return
	}
	up = &countingConn{Conn: up, in: &p.c.bytesIn, out: &p.c.bytesOut}
	p.c.tunnels.Add(1)
	p.c.active.Add(1)
	go func() {
		defer p.c.active.Add(-1)
		defer client.Close()
		defer up.Close()
		done := make(chan struct{}, 2)
		go func() {
			_, _ = io.Copy(up, client)
			_ = up.Close()
			done <- struct{}{}
		}()
		go func() {
			_, _ = io.Copy(client, up)
			_ = client.Close()
			done <- struct{}{}
		}()
		<-done // 一侧结束即关闭另一侧，使其拷贝随之退出
		<-done
	}()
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
			remaining := len(ips) - idx - 1
			go func(n int) {
				for k := 0; k < n; k++ {
					if rr := <-ch; rr.conn != nil {
						_ = rr.conn.Close()
					}
				}
			}(remaining)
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

// Snapshot 返回统计快照。
func (p *Proxy) Snapshot() Snapshot {
	return Snapshot{
		Requests: p.c.requests.Load(),
		Tunnels:  p.c.tunnels.Load(),
		Active:   p.c.active.Load(),
		BytesIn:  p.c.bytesIn.Load(),
		BytesOut: p.c.bytesOut.Load(),
	}
}

type countingConn struct {
	net.Conn
	in, out *atomic.Int64
}

func (c *countingConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.in.Add(int64(n))
	}
	return n, err
}

func (c *countingConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if n > 0 {
		c.out.Add(int64(n))
	}
	return n, err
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
			return
		}
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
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
