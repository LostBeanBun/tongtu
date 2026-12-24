package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"tongtu/internal/mitm"
	"tongtu/internal/rules"
)

func discardLog() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func mustRules(t *testing.T) *rules.Set {
	t.Helper()
	rs, err := rules.Load([]string{"steam"})
	must(t, err)
	return rs
}

func failLookup(t *testing.T, note string) LookupFunc {
	return func(ctx context.Context, host string) ([]net.IP, error) {
		t.Errorf("%s: 不应触发白名单解析（host=%s）", note, host)
		return nil, fmt.Errorf("不应解析")
	}
}

func localLookup(t *testing.T, want string) (LookupFunc, *int) {
	var calls int
	return func(ctx context.Context, host string) ([]net.IP, error) {
		calls++
		if host != want {
			t.Errorf("解析主机错误: got %q want %q", host, want)
		}
		return []net.IP{net.IPv4(127, 0, 0, 1)}, nil
	}, &calls
}

func TestPlainHTTPForward(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello-http")
	}))
	defer upstream.Close()
	p := NewWithLookup(mustRules(t), failLookup(t, "HTTP 转发"), discardLog())
	px := httptest.NewServer(p)
	defer px.Close()
	pxURL, _ := url.Parse(px.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pxURL)}}
	resp, err := client.Get(upstream.URL + "/x")
	must(t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello-http" {
		t.Fatalf("响应内容错误: %q", body)
	}
	if snap := p.Snapshot(); snap.Requests != 1 {
		t.Fatalf("请求数统计错误: %d", snap.Requests)
	}
}

func TestPlainHTTPCountsBodyBytes(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "got-%s", body)
	}))
	defer upstream.Close()
	p := NewWithLookup(mustRules(t), failLookup(t, "HTTP 转发流量统计"), discardLog())
	px := httptest.NewServer(p)
	defer px.Close()
	pxURL, _ := url.Parse(px.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pxURL)}}
	resp, err := client.Post(upstream.URL+"/x", "text/plain", strings.NewReader("ping"))
	must(t, err)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "got-ping" {
		t.Fatalf("响应内容错误: %q", body)
	}
	snap := p.Snapshot()
	if snap.BytesOut < 4 {
		t.Fatalf("普通 HTTP 请求体未计入上传流量: %+v", snap)
	}
	if snap.BytesIn < int64(len(body)) {
		t.Fatalf("普通 HTTP 响应体未计入下载流量: %+v", snap)
	}
	host := findHost(t, snap, "127.0.0.1")
	if host.Requests < 1 || host.BytesOut < 4 || host.BytesIn < int64(len(body)) {
		t.Fatalf("按主机统计异常: %+v", host)
	}
}

func findHost(t *testing.T, snap Snapshot, want string) HostStat {
	t.Helper()
	for _, h := range snap.Hosts {
		if h.Host == want {
			return h
		}
	}
	t.Fatalf("主机统计里找不到 %q: %+v", want, snap.Hosts)
	return HostStat{}
}

func startTLSUpstream(t *testing.T) (port string) {
	t.Helper()
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello-tls")
	}))
	t.Cleanup(up.Close)
	u, err := url.Parse(up.URL)
	must(t, err)
	return u.Port()
}

func connectByHandshake(t *testing.T, proxyAddr, target string) (string, error) {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("读取 CONNECT 响应失败: %w", err)
	}
	if !strings.Contains(status, "200") {
		rest, _ := io.ReadAll(br)
		return "", fmt.Errorf("CONNECT 被拒绝: %s%s", status, rest)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return "", err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	host, _, _ := net.SplitHostPort(target)
	tlsConn := tls.Client(conn, &tls.Config{ServerName: host, InsecureSkipVerify: true})
	if err := tlsConn.Handshake(); err != nil {
		return "", fmt.Errorf("TLS 握手失败: %w", err)
	}
	if _, err := io.WriteString(tlsConn, "GET /probe HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n\r\n"); err != nil {
		return "", err
	}
	resp, err := http.ReadResponse(bufio.NewReader(tlsConn), &http.Request{Method: http.MethodGet})
	if err != nil {
		return "", fmt.Errorf("读取响应失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func TestConnectWhitelistUsesInjectedLookup(t *testing.T) {
	port := startTLSUpstream(t)
	lookup, calls := localLookup(t, "steamcommunity.com")
	p := NewWithLookup(mustRules(t), lookup, discardLog())
	px := httptest.NewServer(p)
	defer px.Close()
	target := net.JoinHostPort("steamcommunity.com", port)
	body, err := connectByHandshake(t, px.Listener.Addr().String(), target)
	must(t, err)
	if body != "hello-tls" {
		t.Fatalf("响应内容错误: %q", body)
	}
	if *calls != 1 {
		t.Fatalf("期望调用解析 1 次，实际 %d 次", *calls)
	}
	snap := p.Snapshot()
	if snap.Tunnels != 1 || snap.BytesIn == 0 || snap.BytesOut == 0 {
		t.Fatalf("隧道统计异常: %+v", snap)
	}
	host := findHost(t, snap, "steamcommunity.com")
	if host.Tunnels != 1 || host.BytesIn == 0 || host.BytesOut == 0 {
		t.Fatalf("按主机统计异常: %+v", host)
	}
}

func TestConnectDirectSkipsLookup(t *testing.T) {
	port := startTLSUpstream(t)
	p := NewWithLookup(mustRules(t), failLookup(t, "非白名单 CONNECT"), discardLog())
	px := httptest.NewServer(p)
	defer px.Close()
	target := net.JoinHostPort("127.0.0.1", port)
	body, err := connectByHandshake(t, px.Listener.Addr().String(), target)
	must(t, err)
	if body != "hello-tls" {
		t.Fatalf("响应内容错误: %q", body)
	}
}

func TestNormalizeCandidateKeepsIPv6(t *testing.T) {
	v4 := normalizeCandidate(net.ParseIP("140.82.112.3"))
	if v4.To4() == nil || v4.String() != "140.82.112.3" {
		t.Fatalf("IPv4 应原样保留: %v", v4)
	}
	mapped := normalizeCandidate(net.ParseIP("::ffff:140.82.113.3"))
	if mapped.To4() == nil || mapped.String() != "140.82.113.3" {
		t.Fatalf("4-in-6 应压成 IPv4: %v", mapped)
	}
	v6 := normalizeCandidate(net.ParseIP("2606:50c0:8002::154"))
	if v6 == nil || v6.To4() != nil || v6.String() != "2606:50c0:8002::154" {
		t.Fatalf("IPv6 应保留（不能变成 nil）: %v", v6)
	}
}

func TestMITMStripsSNI(t *testing.T) {
	var gotSNI atomic.Value
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "steamcommunity.com" {
			http.Error(w, "wrong host: "+r.Host, http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, "hello-mitm")
	}))
	up.TLS = &tls.Config{GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
		gotSNI.Store(chi.ServerName)
		return nil, nil
	}}
	up.StartTLS()
	defer up.Close()
	upPort := func() string { u, _ := url.Parse(up.URL); return u.Port() }()
	ca, err := mitm.LoadOrCreate(t.TempDir())
	must(t, err)
	p := NewWithLookup(mustRules(t), failLookup(t, "MITM 路径不应触发白名单解析"), discardLog())
	p.allowLoopback = true
	p.skipUpstreamVerify = true
	p.SetLookupAll(func(ctx context.Context, host string) []net.IP {
		return []net.IP{net.IPv4(127, 0, 0, 1)}
	})
	p.EnableMITM(ca, func(h string) bool { return h == "steamcommunity.com" })
	px := httptest.NewServer(p)
	defer px.Close()
	target := net.JoinHostPort("steamcommunity.com", upPort)
	body, err := connectByHandshake(t, px.Listener.Addr().String(), target)
	must(t, err)
	if body != "hello-mitm" {
		t.Fatalf("响应内容错误: %q", body)
	}
	if sni, _ := gotSNI.Load().(string); sni != "" {
		t.Fatalf("出站握手不应携带 SNI，实际为 %q", sni)
	}
	if snap := p.Snapshot(); snap.Tunnels != 1 {
		t.Fatalf("MITM 连接应计入隧道: %+v", snap)
	}
}

func connectPeerCert(t *testing.T, proxyAddr, target string) ([]byte, string, error) {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	if err != nil {
		return nil, "", err
	}
	defer conn.Close()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	if err != nil {
		return nil, "", fmt.Errorf("读取 CONNECT 响应失败: %w", err)
	}
	if !strings.Contains(status, "200") {
		rest, _ := io.ReadAll(br)
		return nil, "", fmt.Errorf("CONNECT 被拒绝: %s%s", status, rest)
	}
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, "", err
		}
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	host, _, _ := net.SplitHostPort(target)
	tlsConn := tls.Client(conn, &tls.Config{ServerName: host, InsecureSkipVerify: true})
	if err := tlsConn.Handshake(); err != nil {
		return nil, "", fmt.Errorf("TLS 握手失败: %w", err)
	}
	peers := tlsConn.ConnectionState().PeerCertificates
	if len(peers) == 0 {
		return nil, "", fmt.Errorf("未收到对端证书")
	}
	raw := peers[0].Raw
	if _, err := io.WriteString(tlsConn, "GET /probe HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n\r\n"); err != nil {
		return nil, "", err
	}
	resp, err := http.ReadResponse(bufio.NewReader(tlsConn), &http.Request{Method: http.MethodGet})
	if err != nil {
		return nil, "", fmt.Errorf("读取响应失败: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, "", err
	}
	return raw, string(body), nil
}

func TestMITMRuntimeToggle(t *testing.T) {
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello-tls")
	}))
	up.StartTLS()
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)
	upRaw := up.Certificate().Raw
	ca, err := mitm.LoadOrCreate(t.TempDir())
	must(t, err)
	p := NewWithLookup(mustRules(t), failLookup(t, "停用反代后按白名单隧道"), discardLog())
	p.allowLoopback = true
	p.skipUpstreamVerify = true
	p.SetLookupAll(func(context.Context, string) []net.IP { return []net.IP{net.IPv4(127, 0, 0, 1)} })
	p.EnableMITM(ca, func(h string) bool { return h == "steamcommunity.com" })
	check(t, p.MITMEnabled(), "EnableMITM 之后应报告已启用")
	px := httptest.NewServer(p)
	defer px.Close()
	target := net.JoinHostPort("steamcommunity.com", u.Port())
	raw, body, err := connectPeerCert(t, px.Listener.Addr().String(), target)
	must(t, err)
	if body != "hello-tls" {
		t.Fatalf("启用反代时响应错误: %q", body)
	}
	leaf, err := ca.Leaf("steamcommunity.com")
	must(t, err)
	check(t, bytes.Equal(raw, leaf.Certificate[0]), "启用反代时应返回本地 CA 签发的证书")
	p.DisableMITM()
	check(t, !(p.MITMEnabled()), "DisableMITM 之后应报告已停用")
	raw, body, err = connectPeerCert(t, px.Listener.Addr().String(), target)
	must(t, err)
	if body != "hello-tls" {
		t.Fatalf("停用反代后响应错误: %q", body)
	}
	check(t, bytes.Equal(raw, upRaw), "停用反代后应直传上游证书（说明已回退为普通隧道）")
}

func TestPlainHTTPStripsAltSvc(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Alt-Svc", `h3=":443"; ma=86400`)
		fmt.Fprint(w, "ok")
	}))
	defer upstream.Close()
	p := NewWithLookup(mustRules(t), failLookup(t, "HTTP 转发"), discardLog())
	px := httptest.NewServer(p)
	defer px.Close()
	pxURL, _ := url.Parse(px.URL)
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pxURL)}}
	resp, err := client.Get(upstream.URL + "/x")
	must(t, err)
	defer resp.Body.Close()
	if got := resp.Header.Get("Alt-Svc"); got != "" {
		t.Fatalf("Alt-Svc 应被剥离，实际为 %q", got)
	}
}

func TestMITMStripsAltSvc(t *testing.T) {
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Alt-Svc", `h3=":443"; ma=86400`)
		fmt.Fprint(w, "hello-mitm")
	}))
	up.StartTLS()
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)
	ca, err := mitm.LoadOrCreate(t.TempDir())
	must(t, err)
	p := NewWithLookup(mustRules(t), failLookup(t, "MITM 路径不应触发白名单解析"), discardLog())
	p.allowLoopback = true
	p.skipUpstreamVerify = true
	p.SetLookupAll(func(context.Context, string) []net.IP { return []net.IP{net.IPv4(127, 0, 0, 1)} })
	p.EnableMITM(ca, func(h string) bool { return h == "steamcommunity.com" })
	px := httptest.NewServer(p)
	defer px.Close()
	resp := connectMITMResponse(t, px.Listener.Addr().String(), net.JoinHostPort("steamcommunity.com", u.Port()))
	defer resp.Body.Close()
	if got := resp.Header.Get("Alt-Svc"); got != "" {
		t.Fatalf("Alt-Svc 应被剥离，实际为 %q", got)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "hello-mitm" {
		t.Fatalf("响应内容错误: %q", body)
	}
}

func connectMITMResponse(t *testing.T, proxyAddr, target string) *http.Response {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	must(t, err)
	if !strings.Contains(status, "200") {
		rest, _ := io.ReadAll(br)
		t.Fatalf("CONNECT 被拒绝: %s%s", status, rest)
	}
	for {
		line, err := br.ReadString('\n')
		must(t, err)
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	host, _, _ := net.SplitHostPort(target)
	tlsConn := tls.Client(conn, &tls.Config{ServerName: host, InsecureSkipVerify: true})
	must(t, tlsConn.Handshake())
	if _, err := io.WriteString(tlsConn, "GET /probe HTTP/1.1\r\nHost: "+host+"\r\nConnection: close\r\n\r\n"); err != nil {
		t.Fatalf("写请求失败: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(tlsConn), &http.Request{Method: http.MethodGet})
	must(t, err)
	return resp
}

func TestProxyRejectsSelfLoop(t *testing.T) {
	p := NewWithLookup(mustRules(t), failLookup(t, "不应走解析"), discardLog())
	px := httptest.NewServer(p)
	defer px.Close()

	// 1. 浏览器直接访问代理端口（非代理表单 GET /）
	resp, err := http.Get(px.URL + "/")
	must(t, err)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("直访代理自身应返回 400，实际 %d", resp.StatusCode)
	}

	// 2. CONNECT 指向代理自身
	conn, err := net.Dial("tcp", px.Listener.Addr().String())
	must(t, err)
	defer conn.Close()
	addr := px.Listener.Addr().String()
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", addr, addr)
	status, err := bufio.NewReader(conn).ReadString('\n')
	must(t, err)
	if !strings.Contains(status, "508") {
		t.Fatalf("CONNECT 代理自身应返回 508，实际 %q", status)
	}
}

func TestCountingTransportPreservesNoBody(t *testing.T) {
	var gotBody io.ReadCloser
	tr := &countingTransport{
		base: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			gotBody = req.Body
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}),
		c: &counters{},
	}
	req, err := http.NewRequest(http.MethodGet, "http://example.com/", http.NoBody)
	must(t, err)
	resp, err := tr.RoundTrip(req)
	must(t, err)
	resp.Body.Close()
	if gotBody != http.NoBody {
		t.Fatalf("http.NoBody 不应被包装成 countingBody（会破坏连接池自动重试）")
	}
}

func TestSnapshotSummaryOmitsHosts(t *testing.T) {
	p := NewWithLookup(mustRules(t), failLookup(t, "unused"), discardLog())
	p.c.requests.Add(3)
	p.c.bytesIn.Add(128)
	p.hosts.get("example.com:443").bytesIn.Add(64)

	summary := p.SnapshotSummary()
	if summary.Requests != 3 || summary.BytesIn != 128 || len(summary.Hosts) != 0 {
		t.Fatalf("轻量快照异常: %+v", summary)
	}
	full := p.Snapshot()
	if len(full.Hosts) != 1 || full.Hosts[0].Host != "example.com" || full.Hosts[0].BytesIn != 64 {
		t.Fatalf("完整快照应保留主机明细: %+v", full.Hosts)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
