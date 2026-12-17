// Package control 提供仅回环的本地控制 API：状态查询、模式切换与优雅停止。
package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"
	"tongtu/internal/app"
)

const controlHeader = "X-Tongtu-Control"

var controlClient = &http.Client{
	Timeout: 5 * time.Second,
	Transport: &http.Transport{
		Proxy: nil, // 直连回环控制端口，避免被 HTTP_PROXY 环境变量导回代理形成自环
	},
}

// API 是控制端点背后的能力接口（由 app.App 实现）。
type API interface {
	Status() app.Status
	SetMode(sys bool) error
}

// Server 是回环 HTTP 控制服务。
type Server struct {
	addr       string
	api        API
	log        *slog.Logger
	ln         net.Listener
	srv        *http.Server
	OnShutdown func()
}

// New 创建控制服务（未监听）。
func New(addr string, api API, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{addr: addr, api: api, log: log}
}

// Start 绑定控制端口。绑定失败通常意味着已有实例在运行。
func (s *Server) Start() error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("控制端口 %s 不可用（可能已有实例在运行）: %w", s.addr, err)
	}
	s.ln = ln
	mux := http.NewServeMux()
	mux.HandleFunc("/status", allowMethod(http.MethodGet, s.handleStatus))
	mux.HandleFunc("/mode", allowMethod(http.MethodPost, s.handleMode))
	mux.HandleFunc("/shutdown", allowMethod(http.MethodPost, s.handleShutdown))
	s.srv = &http.Server{Handler: guardLoopback(mux), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := s.srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			s.log.Error("控制服务退出", "err", err)
		}
	}()
	return nil
}

// Shutdown 关闭控制服务。
func (s *Server) Shutdown(ctx context.Context) error {
	if s.srv == nil {
		return nil
	}
	srvCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if err := s.srv.Shutdown(srvCtx); err != nil {
		_ = s.srv.Close()
		if err != context.DeadlineExceeded {
			return err
		}
	}
	return nil
}

// guardLoopback 防御浏览器 CSRF 与 DNS Rebinding：
//   - 拒绝非回环 Host（防 DNS Rebinding 读取 /status）
//   - 拒绝携带 Origin 或跨站 Sec-Fetch-Site 的浏览器请求
//   - 对写操作（非 GET/HEAD）要求自定义头 X-Tongtu-Control（浏览器跨站简单请求无法携带）
func guardLoopback(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.Header.Get("Origin") != "" {
			http.Error(w, "cross-origin request forbidden", http.StatusForbidden)
			return
		}
		if sfs := strings.ToLower(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site"))); sfs != "" && sfs != "none" && sfs != "same-origin" {
			http.Error(w, "cross-site request forbidden", http.StatusForbidden)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get(controlHeader) != "1" {
				http.Error(w, "missing control header", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func isLoopbackHost(hostport string) bool {
	if hostport == "" {
		return false
	}
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(strings.TrimSpace(host)), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// allowMethod 只放行指定 HTTP 方法，其余返回 405。
func allowMethod(method string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != method {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h(w, r)
	}
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.api.Status())
}

func (s *Server) handleMode(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	sys, ok := parseBool(q.Get("sysproxy"))
	if !ok {
		http.Error(w, "参数需要 sysproxy 布尔值", http.StatusBadRequest)
		return
	}
	if err := s.api.SetMode(sys); err != nil {
		writeJSON(w, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"ok": true, "status": s.api.Status()})
}

func (s *Server) handleShutdown(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"ok": true})
	if s.OnShutdown != nil {
		go s.OnShutdown()
	}
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func parseBool(s string) (bool, bool) {
	switch s {
	case "1", "true", "on", "yes":
		return true, true
	case "0", "false", "off", "no":
		return false, true
	}
	return false, false
}

// Running 探测 addr 上是否有进程在监听（用于代理端口的存活检查）。
func Running(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 500*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// PortState 是控制端口探测的结论（ProbeControlState）。
type PortState int

const (
	PortFree PortState = iota
	PortTongtu
	PortForeignHTTP
	PortUnknown
)

// ProbeControlState 探测控制端口上的占用情况，供单实例检测与
// 「端口被别的程序占用」的分流使用。
func ProbeControlState(addr string) PortState {
	if !Running(addr) {
		return PortFree
	}
	ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
	defer cancel()
	body, err := Call(ctx, addr, "/status", http.MethodGet)
	if err != nil {
		return PortUnknown
	}
	var probe struct {
		Listen  string `json:"listen"`
		Running bool   `json:"running"`
	}
	if err := json.Unmarshal(body, &probe); err != nil || (!probe.Running && probe.Listen == "") {
		return PortForeignHTTP // 是个 HTTP 服务，但形状不对：别的程序
	}
	return PortTongtu
}

// FreeLoopbackAddr 在 addr 所在的回环主机上找一个空闲端口，返回 "host:port"。
func FreeLoopbackAddr(addr string) (string, bool) {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		host = "127.0.0.1"
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return "", false
	}
	defer ln.Close()
	return ln.Addr().String(), true
}

// Call 发起一次控制请求并返回响应体。
func Call(ctx context.Context, addr, path, method string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://"+addr+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set(controlHeader, "1")
	resp, err := controlClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(body))
	}
	return body, nil
}
