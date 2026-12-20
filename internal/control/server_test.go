package control

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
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
