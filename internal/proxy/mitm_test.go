package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"tongtu/internal/mitm"
)

func newMITMTestProxy(t *testing.T, hosts ...string) (*Proxy, *mitm.CA) {
	t.Helper()
	ca, err := mitm.LoadOrCreate(t.TempDir())
	must(t, err)
	p := NewWithLookup(mustRules(t), failLookup(t, "MITM 测试不应触发白名单解析"), discardLog())
	p.allowLoopback = true
	p.skipUpstreamVerify = true
	p.SetLookupAll(func(context.Context, string) []net.IP {
		return []net.IP{net.IPv4(127, 0, 0, 1)}
	})
	allowed := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		allowed[h] = true
	}
	p.EnableMITM(ca, func(h string) bool { return allowed[h] })
	return p, ca
}

func connectMITMConn(t *testing.T, proxyAddr, target string, cfg *tls.Config) *tls.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		t.Fatalf("写 CONNECT: %v", err)
	}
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
	tc := tls.Client(conn, cfg)
	must(t, tc.Handshake())
	t.Cleanup(func() { _ = tc.Close() })
	return tc
}

func mitmHandshakeErr(t *testing.T, proxyAddr, target string, cfg *tls.Config) error {
	t.Helper()
	conn, err := net.Dial("tcp", proxyAddr)
	must(t, err)
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target); err != nil {
		t.Fatalf("写 CONNECT: %v", err)
	}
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
	return tls.Client(conn, cfg).Handshake()
}

func readMITMResponse(t *testing.T, tc *tls.Conn, request string) *http.Response {
	t.Helper()
	if _, err := io.WriteString(tc, request); err != nil {
		t.Fatalf("写 HTTP 请求: %v", err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(tc), nil)
	must(t, err)
	return resp
}

func TestMITMHandlerRejectsUnlistedHost(t *testing.T) {
	p, _ := newMITMTestProxy(t, "steamcommunity.com")
	h := p.mitmHandlerSnapshot()
	check(t, h != nil, "MITM 处理器未装配")
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "https://evil.example/probe", nil)
	req.Host = "evil.example"
	h.ServeHTTP(rr, req)
	check(t, rr.Code == http.StatusMisdirectedRequest && strings.Contains(rr.Body.String(), "host not allowed"), "未授权 Host 响应异常: %d %q", rr.Code, rr.Body.String())
}

func TestMITMTLSConfigSelectsLeafBySNI(t *testing.T) {
	p, ca := newMITMTestProxy(t, "steamcommunity.com")
	cfg := p.tlsServerConfig()
	check(t, cfg.MinVersion == tls.VersionTLS12 && slices.Equal(cfg.NextProtos, []string{"http/1.1"}), "TLS 配置异常: %#x %v", cfg.MinVersion, cfg.NextProtos)
	got, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: "SteamCommunity.COM."})
	must(t, err)
	want, err := ca.Leaf("steamcommunity.com")
	must(t, err)
	check(t, len(got.Certificate) > 0 && bytes.Equal(got.Certificate[0], want.Certificate[0]), "应按归一化后的 SNI 命中同一张叶证书")
	for _, name := range []string{"evil.example", ""} {
		_, err := cfg.GetCertificate(&tls.ClientHelloInfo{ServerName: name})
		check(t, err != nil, "SNI %q 应被拒绝", name)
	}
}

func TestMITMRejectsMissingOrUnknownSNI(t *testing.T) {
	p, _ := newMITMTestProxy(t, "steamcommunity.com")
	px := httptest.NewServer(p)
	defer px.Close()
	for _, cfg := range []*tls.Config{{InsecureSkipVerify: true}, {ServerName: "evil.example", InsecureSkipVerify: true}} {
		check(t, mitmHandshakeErr(t, px.Listener.Addr().String(), "steamcommunity.com:443", cfg) != nil, "握手应被拒绝")
	}
}

func TestMITMOnlyAllowlistedHostsAreDecrypted(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello-tls")
	}))
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)
	p, _ := newMITMTestProxy(t, "steamcommunity.com")
	px := httptest.NewServer(p)
	defer px.Close()
	target := net.JoinHostPort("127.0.0.1", u.Port())
	raw, body, err := connectPeerCert(t, px.Listener.Addr().String(), target)
	must(t, err)
	if body != "hello-tls" {
		t.Fatalf("响应内容错误: %q", body)
	}
	check(t, bytes.Equal(raw, up.Certificate().Raw), "名单外域名应直传上游证书（保持端到端隧道）")
}

func TestMITMClientVerifiesLocalCA(t *testing.T) {
	var gotSNI atomic.Value
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, "verified:%s", r.Host)
	}))
	up.TLS = &tls.Config{GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
		gotSNI.Store(chi.ServerName)
		return nil, nil
	}}
	up.StartTLS()
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)
	p, ca := newMITMTestProxy(t, "steamcommunity.com")
	px := httptest.NewServer(p)
	defer px.Close()
	roots := x509.NewCertPool()
	check(t, roots.AppendCertsFromPEM(ca.PEM()), "本地 CA 证书应能加入信任根")
	tc := connectMITMConn(t, px.Listener.Addr().String(),
		net.JoinHostPort("steamcommunity.com", u.Port()),
		&tls.Config{ServerName: "steamcommunity.com", RootCAs: roots})
	if chains := tc.ConnectionState().VerifiedChains; len(chains) == 0 {
		t.Fatal("客户端应验证到由本地 CA 签发的证书链")
	}
	resp := readMITMResponse(t, tc, "GET /verify HTTP/1.1\r\nHost: steamcommunity.com\r\nConnection: close\r\n\r\n")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "verified:steamcommunity.com" {
		t.Fatalf("经反代的响应不符: %d %q", resp.StatusCode, body)
	}
	if gotSNI.Load() != nil && gotSNI.Load() != "" {
		t.Fatalf("出站握手不应携带 SNI，实际 %v", gotSNI.Load())
	}
}

func TestMITMClientRejectsUntrustedCA(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "unused")
	}))
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)
	p, _ := newMITMTestProxy(t, "steamcommunity.com")
	px := httptest.NewServer(p)
	defer px.Close()
	err = mitmHandshakeErr(t, px.Listener.Addr().String(),
		net.JoinHostPort("steamcommunity.com", u.Port()),
		&tls.Config{ServerName: "steamcommunity.com"})
	check(t, !(err == nil), "未信任本地 CA 时握手不应成功（否则证书链校验形同虚设）")
}

func TestMITMRoutesByHostHeaderNotSNI(t *testing.T) {
	var gotHost, gotURI, gotSNI atomic.Value
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHost.Store(r.Host)
		gotURI.Store(r.URL.RequestURI())
		fmt.Fprint(w, "routed")
	}))
	up.TLS = &tls.Config{GetConfigForClient: func(chi *tls.ClientHelloInfo) (*tls.Config, error) {
		gotSNI.Store(chi.ServerName)
		return nil, nil
	}}
	up.StartTLS()
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)
	p, _ := newMITMTestProxy(t, "steamcommunity.com", "raw.githubusercontent.com")
	px := httptest.NewServer(p)
	defer px.Close()
	tc := connectMITMConn(t, px.Listener.Addr().String(),
		net.JoinHostPort("steamcommunity.com", u.Port()),
		&tls.Config{ServerName: "steamcommunity.com", InsecureSkipVerify: true})
	resp := readMITMResponse(t, tc, "GET /route?x=1 HTTP/1.1\r\nHost: raw.githubusercontent.com\r\nConnection: close\r\n\r\n")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "routed" {
		t.Fatalf("响应内容错误: %q", body)
	}
	if gotHost.Load() != "raw.githubusercontent.com" {
		t.Fatalf("上游应按 Host 头路由，实际 Host=%v", gotHost.Load())
	}
	if gotURI.Load() != "/route?x=1" {
		t.Fatalf("请求路径/查询串应保持原样，实际 %v", gotURI.Load())
	}
	if gotSNI.Load() != "" {
		t.Fatalf("出站握手不应携带 SNI，实际 %v", gotSNI.Load())
	}
}

func TestMITMForwardsRequestTransparently(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Fprintf(w, "host=%s uri=%s xff=%q fwd=%q pc=%q body=%q",
			r.Host, r.URL.RequestURI(), r.Header.Get("X-Forwarded-For"),
			r.Header.Get("Forwarded"), r.Header.Get("Proxy-Connection"), body)
	}))
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)
	p, _ := newMITMTestProxy(t, "steamcommunity.com")
	px := httptest.NewServer(p)
	defer px.Close()
	tc := connectMITMConn(t, px.Listener.Addr().String(),
		net.JoinHostPort("steamcommunity.com", u.Port()),
		&tls.Config{ServerName: "steamcommunity.com", InsecureSkipVerify: true})
	resp := readMITMResponse(t, tc,
		"POST /probe?a=1&b=2 HTTP/1.1\r\n"+
			"Host: steamcommunity.com\r\n"+
			"Content-Type: text/plain\r\n"+
			"Content-Length: 4\r\n"+
			"X-Forwarded-For: 203.0.113.9\r\n"+
			"Forwarded: for=203.0.113.9\r\n"+
			"Proxy-Connection: keep-alive\r\n"+
			"Connection: close\r\n\r\nping")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	want := `host=steamcommunity.com uri=/probe?a=1&b=2 xff="" fwd="" pc="" body="ping"`
	if string(body) != want {
		t.Fatalf("转发结果不符:\n got %s\nwant %s", body, want)
	}
}

func TestMITMByteCountsFollowUploadDownloadDirection(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		fmt.Fprint(w, "ok")
	}))
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)
	p, _ := newMITMTestProxy(t, "steamcommunity.com")
	px := httptest.NewServer(p)
	defer px.Close()
	tc := connectMITMConn(t, px.Listener.Addr().String(),
		net.JoinHostPort("steamcommunity.com", u.Port()),
		&tls.Config{ServerName: "steamcommunity.com", InsecureSkipVerify: true})

	payload := strings.Repeat("u", 4096)
	req := fmt.Sprintf("POST /upload HTTP/1.1\r\nHost: steamcommunity.com\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s",
		len(payload), payload)
	resp := readMITMResponse(t, tc, req)
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "ok" {
		t.Fatalf("响应内容错误: %q", body)
	}

	snap := p.Snapshot()
	if snap.BytesOut < int64(len(payload)) {
		t.Fatalf("上传字节应计入 bytes_out，实际 %+v（上传体 %d 字节）", snap, len(payload))
	}
	if snap.BytesOut <= snap.BytesIn {
		t.Fatalf("4KB 上传应明显大于小响应下载：in=%d out=%d", snap.BytesIn, snap.BytesOut)
	}
	host := findHost(t, snap, "steamcommunity.com")
	if host.BytesOut < int64(len(payload)) || host.BytesOut <= host.BytesIn {
		t.Fatalf("反代按主机统计的方向不对: %+v", host)
	}
}

func TestMITMUpstreamFailureReturnsBadGateway(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	must(t, ln.Close())
	p, _ := newMITMTestProxy(t, "steamcommunity.com")
	px := httptest.NewServer(p)
	defer px.Close()
	tc := connectMITMConn(t, px.Listener.Addr().String(),
		net.JoinHostPort("steamcommunity.com", fmt.Sprint(port)),
		&tls.Config{ServerName: "steamcommunity.com", InsecureSkipVerify: true})
	resp := readMITMResponse(t, tc, "GET /probe HTTP/1.1\r\nHost: steamcommunity.com\r\nConnection: close\r\n\r\n")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("上游不可达应返回 502，实际 %d", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "bad gateway") {
		t.Fatalf("502 响应体应包含错误说明，实际 %q", body)
	}
}

func TestMITMIPv6LoopbackCandidate(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("本机没有 IPv6 回环: %v", err)
	}
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello-ipv6")
	}))
	up.Listener = ln
	up.StartTLS()
	defer up.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	ca, err := mitm.LoadOrCreate(t.TempDir())
	must(t, err)
	p := NewWithLookup(mustRules(t), failLookup(t, "IPv6 反代测试不应触发白名单解析"), discardLog())
	p.allowLoopback = true
	p.skipUpstreamVerify = true
	p.SetLookupAll(func(context.Context, string) []net.IP {
		return []net.IP{net.ParseIP("::1")}
	})
	p.EnableMITM(ca, func(h string) bool { return h == "steamcommunity.com" })
	px := httptest.NewServer(p)
	defer px.Close()
	body, err := connectByHandshake(t, px.Listener.Addr().String(),
		net.JoinHostPort("steamcommunity.com", fmt.Sprint(port)))
	must(t, err)
	if body != "hello-ipv6" {
		t.Fatalf("响应内容错误: %q", body)
	}
	ip, ok := p.goodIP("steamcommunity.com")
	if !ok || !ip.Equal(net.ParseIP("::1")) {
		t.Fatalf("优选缓存应记录 IPv6 候选，实际 %v（命中=%v）", ip, ok)
	}
}

func TestMITMCandidatesFiltersAndDeduplicates(t *testing.T) {
	p := NewWithLookup(mustRules(t), failLookup(t, "候选测试不应触发白名单解析"), discardLog())
	p.SetLookupAll(func(context.Context, string) []net.IP {
		return []net.IP{net.IPv4(127, 0, 0, 1), net.IPv4(10, 0, 0, 1), net.ParseIP("::ffff:140.82.113.3"), net.ParseIP("140.82.113.3"), nil, net.IPv4zero, net.ParseIP("2606:50c0:8002::154")}
	})
	check(t, slices.Equal(ipStrings(p.mitmCandidates(context.Background(), "example.com")), []string{"140.82.113.3", "2606:50c0:8002::154"}), "默认候选过滤错误")
	p.allowLoopback = true
	check(t, slices.Equal(ipStrings(p.mitmCandidates(context.Background(), "example.com")), []string{"127.0.0.1", "10.0.0.1", "140.82.113.3", "2606:50c0:8002::154"}), "允许回环时候选错误")
}

func ipStrings(ips []net.IP) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

func TestMITMCandidatesPrefersUncachedLookup(t *testing.T) {
	p := NewWithLookup(mustRules(t), failLookup(t, "候选测试不应触发白名单解析"), discardLog())
	p.SetLookupAll(func(context.Context, string) []net.IP { return []net.IP{net.IPv4(192, 0, 2, 1)} })
	p.SetLookupAllUncached(func(context.Context, string) []net.IP { return []net.IP{net.IPv4(198, 51, 100, 1)} })
	check(t, slices.Equal(ipStrings(p.mitmCandidates(context.Background(), "example.com")), []string{"198.51.100.1"}), "应优先使用无缓存解析")
}

func TestMITMCandidatesEmptyWithoutLookup(t *testing.T) {
	p := NewWithLookup(mustRules(t), failLookup(t, "无解析器时不应调用白名单解析"), discardLog())
	check(t, len(p.mitmCandidates(context.Background(), "example.com")) == 0, "无解析器时应返回空候选")
}

func TestGoodIPCacheLifecycle(t *testing.T) {
	p := NewWithLookup(mustRules(t), failLookup(t, "缓存测试不应触发白名单解析"), discardLog())
	ip := net.IPv4(203, 0, 113, 7)
	_, ok := p.goodIP("example.com")
	check(t, !ok, "初始不应命中优选缓存")
	p.rememberGood("example.com", ip)
	got, ok := p.goodIP("example.com")
	check(t, ok && got.Equal(ip), "优选缓存命中错误: got=%v ok=%v", got, ok)
	p.goodMu.Lock()
	p.good["expired.example"] = goodEntry{ip: ip, exp: time.Now().Add(-time.Second)}
	p.goodMu.Unlock()
	_, ok = p.goodIP("expired.example")
	check(t, !ok, "过期条目不应命中")
	p.forgetGood("example.com")
	_, ok = p.goodIP("example.com")
	check(t, !ok, "forgetGood 后不应再命中")
}

func TestGoodCacheBounded(t *testing.T) {
	p := NewWithLookup(mustRules(t), failLookup(t, "缓存测试不应触发白名单解析"), discardLog())
	ip := net.IPv4(203, 0, 113, 11)
	for i := 0; i < maxGoodEntries+8; i++ {
		p.rememberGood(fmt.Sprintf("good-%d.example.com", i), ip)
	}
	p.goodMu.Lock()
	n := len(p.good)
	p.goodMu.Unlock()
	check(t, n == maxGoodEntries, "优选缓存 %d 条，期望上限 %d", n, maxGoodEntries)
	if got, ok := p.goodIP(fmt.Sprintf("good-%d.example.com", maxGoodEntries+7)); !ok || !got.Equal(ip) {
		t.Error("最新写入的优选条目不应被淘汰")
	}
}

func TestEnableMITMClearsGoodCache(t *testing.T) {
	p, _ := newMITMTestProxy(t, "steamcommunity.com")
	p.rememberGood("steamcommunity.com", net.IPv4(203, 0, 113, 8))
	ca, match := p.mitmComponents()
	p.EnableMITM(ca, match)
	_, ok := p.goodIP("steamcommunity.com")
	check(t, !ok, "重新启用反代后优选缓存应为空")
}

func TestResetNetworkClearsGoodCache(t *testing.T) {
	p, _ := newMITMTestProxy(t, "steamcommunity.com")
	p.rememberGood("steamcommunity.com", net.IPv4(203, 0, 113, 9))
	p.rememberGood("raw.githubusercontent.com", net.IPv4(203, 0, 113, 10))
	p.ResetNetwork()
	for _, host := range []string{"steamcommunity.com", "raw.githubusercontent.com"} {
		_, ok := p.goodIP(host)
		check(t, !ok, "ResetNetwork 后 %s 不应再命中优选缓存", host)
	}
	p.ResetNetwork()
}

func TestMITMDisablesHTTP2(t *testing.T) {
	var upstreamProto atomic.Value
	up := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamProto.Store(r.Proto)
		fmt.Fprint(w, "ok")
	}))
	up.EnableHTTP2 = true
	up.StartTLS()
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)
	p, _ := newMITMTestProxy(t, "steamcommunity.com")
	px := httptest.NewServer(p)
	defer px.Close()
	tc := connectMITMConn(t, px.Listener.Addr().String(), net.JoinHostPort("steamcommunity.com", u.Port()),
		&tls.Config{ServerName: "steamcommunity.com", InsecureSkipVerify: true, NextProtos: []string{"h2", "http/1.1"}})
	check(t, tc.ConnectionState().NegotiatedProtocol == "http/1.1", "客户端应协商 HTTP/1.1")
	resp := readMITMResponse(t, tc, "GET /probe HTTP/1.1\r\nHost: steamcommunity.com\r\nConnection: close\r\n\r\n")
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	check(t, string(body) == "ok" && upstreamProto.Load() == "HTTP/1.1", "响应或上游协议异常: %q %v", body, upstreamProto.Load())
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
