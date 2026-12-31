package control

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"tongtu/internal/app"
)

func TestProbeControlNoListener(t *testing.T) {
	addr := freeAddr(t)
	if got := ProbeControlState(addr); got != PortFree {
		t.Fatalf("空端口应报告 PortFree，实际 %v", got)
	}
}

func TestProbeControlForeignHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"hello":"world"}`)
	}))
	defer srv.Close()
	addr := hostPort(t, srv.URL)
	if got := ProbeControlState(addr); got != PortForeignHTTP {
		t.Fatalf("别的 HTTP 服务应报告 PortForeignHTTP，实际 %v", got)
	}
}

func TestProbeControlTongtu(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"running":true,"listen":"127.0.0.1:19180","system_proxy":true}`)
	}))
	defer srv.Close()
	addr := hostPort(t, srv.URL)
	if got := ProbeControlState(addr); got != PortTongtu {
		t.Fatalf("通途控制端口应报告 PortTongtu，实际 %v", got)
	}
}

func TestProbeControlNonHTTP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close() // 直接断开，不给 HTTP 响应
		}
	}()
	if got := ProbeControlState(ln.Addr().String()); got != PortUnknown {
		t.Fatalf("非 HTTP 占用应报告 PortUnknown，实际 %v", got)
	}
}

func TestFreeLoopbackAddr(t *testing.T) {
	addr, ok := FreeLoopbackAddr("127.0.0.1:19181")
	if !ok {
		t.Fatal("应能找到空闲端口")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("主机应保持 127.0.0.1: %q (%v)", addr, err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("返回的地址应可立即监听: %v", err)
	}
	_ = ln.Close()
}

func TestFreeLoopbackAddrBadInput(t *testing.T) {
	addr, ok := FreeLoopbackAddr("19181")
	if !ok {
		t.Fatal("应能找到空闲端口")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host != "127.0.0.1" {
		t.Fatalf("非法输入应退化为 127.0.0.1: %q (%v)", addr, err)
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func hostPort(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Host
}

func TestGuardLoopbackBlocksCSRFAndDNSRebinding(t *testing.T) {
	okHandler := guardLoopback(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	cases := []struct {
		name       string
		method     string
		host       string
		remoteAddr string
		headers    map[string]string
		want       int
	}{
		{"正常 GET /status", http.MethodGet, "127.0.0.1:19181", "127.0.0.1:54321", nil, http.StatusOK},
		{"正常 POST 带控制头", http.MethodPost, "127.0.0.1:19181", "127.0.0.1:54321", map[string]string{controlHeader: "1"}, http.StatusOK},
		{"拒绝非回环 RemoteAddr", http.MethodPost, "127.0.0.1:19181", "192.168.1.99:54321", map[string]string{controlHeader: "1"}, http.StatusForbidden},
		{"拒绝 DNS Rebinding 非回环 Host", http.MethodGet, "evil.example:19181", "127.0.0.1:54321", nil, http.StatusForbidden},
		{"拒绝带 Origin 跨站请求", http.MethodPost, "127.0.0.1:19181", "127.0.0.1:54321", map[string]string{"Origin": "https://evil.example", controlHeader: "1"}, http.StatusForbidden},
		{"拒绝跨站 Sec-Fetch-Site", http.MethodGet, "127.0.0.1:19181", "127.0.0.1:54321", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"拒绝无控制头的 POST CSRF", http.MethodPost, "127.0.0.1:19181", "127.0.0.1:54321", nil, http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "http://127.0.0.1:19181/shutdown", nil)
			req.Host = tc.host
			req.RemoteAddr = tc.remoteAddr
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rr := httptest.NewRecorder()
			okHandler.ServeHTTP(rr, req)
			if rr.Code != tc.want {
				t.Fatalf("status = %d, want %d", rr.Code, tc.want)
			}
		})
	}
}

func TestProbeControlForeignHTTP404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	addr := hostPort(t, srv.URL)
	if got := ProbeControlState(addr); got != PortForeignHTTP {
		t.Fatalf("返回 404 的第三方 HTTP 服务应报告 PortForeignHTTP，实际 %v", got)
	}
}

func TestFreeLoopbackAddrNonLoopbackFallback(t *testing.T) {
	for _, input := range []string{"0.0.0.0:19181", "192.168.1.10:19181", "[::]:19181"} {
		addr, ok := FreeLoopbackAddr(input)
		if !ok {
			t.Fatalf("FreeLoopbackAddr(%q) 应返回可用回环地址", input)
		}
		host, _, err := net.SplitHostPort(addr)
		if err != nil || host != "127.0.0.1" {
			t.Fatalf("FreeLoopbackAddr(%q) = %q, want host 127.0.0.1", input, addr)
		}
	}
}

func TestParseBool(t *testing.T) {
	cases := []struct {
		in   string
		val  bool
		want bool
	}{
		{"1", true, true},
		{"TRUE", true, true},
		{" on ", true, true},
		{"yes", true, true},
		{"0", false, true},
		{"false", false, true},
		{"off", false, true},
		{"no", false, true},
		{"", false, false},
		{"maybe", false, false},
	}
	for _, tc := range cases {
		v, ok := parseBool(tc.in)
		if v != tc.val || ok != tc.want {
			t.Fatalf("parseBool(%q) = (%v, %v), want (%v, %v)", tc.in, v, ok, tc.val, tc.want)
		}
	}
}

type stubBasicAPI struct {
	mu       sync.Mutex
	status   app.Status
	setErr   error
	lastMode bool
}

func (a *stubBasicAPI) Status() app.Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

func (a *stubBasicAPI) SetMode(sys bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.setErr != nil {
		return a.setErr
	}
	a.lastMode = sys
	a.status.SystemProxy = sys
	return nil
}

type stubFullAPI struct {
	stubBasicAPI
	pauseErr  error
	resumeErr error
	lastPause time.Duration
	resumed   bool
	pacScript string
}

func (a *stubFullAPI) PauseFor(d time.Duration) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pauseErr != nil {
		return a.pauseErr
	}
	a.lastPause = d
	a.status.Paused = true
	return nil
}

func (a *stubFullAPI) Resume() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.resumeErr != nil {
		return a.resumeErr
	}
	a.resumed = true
	a.status.Paused = false
	return nil
}

func (a *stubFullAPI) PACScript() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.pacScript
}

func TestServerStartValidationAndIdleShutdown(t *testing.T) {
	api := &stubBasicAPI{status: app.Status{Running: true, Listen: "127.0.0.1:19180"}}
	srv := New("0.0.0.0:19181", api, nil)
	if err := srv.Start(); err == nil {
		t.Fatal("非回环地址应被 Start 拒绝")
	}
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatalf("未启动服务 Shutdown 不应报错: %v", err)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := New(ln.Addr().String(), api, nil)
	if err := busy.Start(); err == nil {
		t.Fatal("端口被占用时 Start 应返回错误")
	}
}

func TestServerEndpointsEndToEnd(t *testing.T) {
	api := &stubFullAPI{
		stubBasicAPI: stubBasicAPI{
			status: app.Status{Running: true, Listen: "127.0.0.1:19180", SystemProxy: false},
		},
		pacScript: "function FindProxyForURL(url, host) { return 'DIRECT'; }",
	}
	srv := New("127.0.0.1:0", api, nil)
	srv.OnReload = func() (bool, error) { return true, nil }
	if err := srv.Start(); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	addr := srv.Addr()
	ctx := context.Background()

	if got := ProbeControlState(addr); got != PortTongtu {
		t.Fatalf("真实控制服务应被识别为 PortTongtu，实际 %v", got)
	}

	// GET /status
	body, err := Call(ctx, addr, "/status", http.MethodGet)
	if err != nil {
		t.Fatalf("GET /status 失败: %v", err)
	}
	var st app.Status
	if err := json.Unmarshal(body, &st); err != nil || !st.Running || st.Listen != "127.0.0.1:19180" {
		t.Fatalf("status 响应异常: %s (%v)", string(body), err)
	}

	// 方法不允许 -> 405
	if _, err := Call(ctx, addr, "/status", http.MethodPost); err == nil || !strings.Contains(err.Error(), "HTTP 405") {
		t.Fatalf("POST /status 应返回 405，实际 %v", err)
	}

	// POST /mode 正常与异常
	if _, err := Call(ctx, addr, "/mode?sysproxy=true", http.MethodPost); err != nil {
		t.Fatalf("POST /mode 失败: %v", err)
	}
	if !api.Status().SystemProxy {
		t.Fatal("SetMode(true) 未生效")
	}
	if _, err := Call(ctx, addr, "/mode?sysproxy=invalid", http.MethodPost); err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("非法 sysproxy 应返回 400，实际 %v", err)
	}
	api.mu.Lock()
	api.setErr = errors.New("sysproxy conflict")
	api.mu.Unlock()
	if _, err := Call(ctx, addr, "/mode?sysproxy=false", http.MethodPost); err == nil || !strings.Contains(err.Error(), "HTTP 409") {
		t.Fatalf("SetMode 失败应返回 409，实际 %v", err)
	}
	api.mu.Lock()
	api.setErr = nil
	api.mu.Unlock()

	// POST /pause 正常与异常
	if _, err := Call(ctx, addr, "/pause?duration=15m", http.MethodPost); err != nil {
		t.Fatalf("POST /pause 失败: %v", err)
	}
	api.mu.Lock()
	gotPause := api.lastPause
	api.mu.Unlock()
	if gotPause != 15*time.Minute {
		t.Fatalf("PauseFor duration = %v, want 15m", gotPause)
	}
	if _, err := Call(ctx, addr, "/pause?duration=-5m", http.MethodPost); err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("负数 duration 应返回 400，实际 %v", err)
	}
	api.mu.Lock()
	api.pauseErr = errors.New("pause boom")
	api.mu.Unlock()
	if _, err := Call(ctx, addr, "/pause", http.MethodPost); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("PauseFor 失败应返回 500，实际 %v", err)
	}

	// POST /resume 正常与异常
	if _, err := Call(ctx, addr, "/resume", http.MethodPost); err != nil {
		t.Fatalf("POST /resume 失败: %v", err)
	}
	api.mu.Lock()
	api.resumeErr = errors.New("resume boom")
	api.mu.Unlock()
	if _, err := Call(ctx, addr, "/resume", http.MethodPost); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("Resume 失败应返回 500，实际 %v", err)
	}

	// POST /reload 正常与异常
	body, err = Call(ctx, addr, "/reload", http.MethodPost)
	if err != nil || !strings.Contains(string(body), `"changed":true`) {
		t.Fatalf("POST /reload 异常: %s (%v)", string(body), err)
	}
	srv.OnReload = func() (bool, error) { return false, errors.New("bad config") }
	if _, err := Call(ctx, addr, "/reload", http.MethodPost); err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("OnReload 失败应返回 400，实际 %v", err)
	}

	// GET /proxy.pac
	body, err = Call(ctx, addr, "/proxy.pac", http.MethodGet)
	if err != nil || !strings.Contains(string(body), "FindProxyForURL") {
		t.Fatalf("GET /proxy.pac 异常: %s (%v)", string(body), err)
	}
}

func TestServerUnsupportedOptionalEndpoints(t *testing.T) {
	api := &stubBasicAPI{status: app.Status{Running: true, Listen: "127.0.0.1:19180"}}
	srv := New("127.0.0.1:0", api, nil)
	if err := srv.Start(); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	ctx := context.Background()
	for _, tc := range []struct {
		path   string
		method string
	}{
		{"/pause", http.MethodPost},
		{"/resume", http.MethodPost},
		{"/reload", http.MethodPost},
		{"/proxy.pac", http.MethodGet},
	} {
		if _, err := Call(ctx, srv.Addr(), tc.path, tc.method); err == nil || !strings.Contains(err.Error(), "HTTP 501") {
			t.Fatalf("%s %s 应返回 501，实际 %v", tc.method, tc.path, err)
		}
	}
}

func TestServerShutdownCallbackRunsOnce(t *testing.T) {
	api := &stubBasicAPI{status: app.Status{Running: true, Listen: "127.0.0.1:19180"}}
	srv := New("127.0.0.1:0", api, nil)
	var calls atomic.Int32
	done := make(chan struct{}, 1)
	srv.OnShutdown = func() {
		calls.Add(1)
		select {
		case done <- struct{}{}:
		default:
		}
	}
	if err := srv.Start(); err != nil {
		t.Fatalf("Start 失败: %v", err)
	}
	defer func() { _ = srv.Shutdown(context.Background()) }()

	var wg sync.WaitGroup
	for range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = Call(context.Background(), srv.Addr(), "/shutdown", http.MethodPost)
		}()
	}
	wg.Wait()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("等待 OnShutdown 回调超时")
	}
	time.Sleep(50 * time.Millisecond)
	if got := calls.Load(); got != 1 {
		t.Fatalf("并发 /shutdown 仅应触发一次 OnShutdown，实际触发 %d 次", got)
	}
}
