package proxy

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"tongtu/internal/mitm"
	"tongtu/internal/rules"
)

type recordWritesConn struct {
	net.Conn
	mu     sync.Mutex
	writes [][]byte
}

func (c *recordWritesConn) Write(p []byte) (int, error) {
	cp := append([]byte(nil), p...)
	c.mu.Lock()
	c.writes = append(c.writes, cp)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func TestFragmentConnSplitsTLSClientHelloAndHandshakes(t *testing.T) {
	ca, err := mitm.LoadOrCreate(t.TempDir())
	must(t, err)
	leaf, err := ca.Leaf("store.steampowered.com")
	must(t, err)
	roots := x509.NewCertPool()
	check(t, roots.AppendCertsFromPEM(ca.PEM()), "CA PEM 无效")

	cSide, sSide := net.Pipe()
	defer cSide.Close()
	defer sSide.Close()

	rec := &recordWritesConn{Conn: cSide}
	frag := &fragmentConn{Conn: rec, opts: FragmentOptions{Size: 16}}

	srvErr := make(chan error, 1)
	go func() {
		ts := tls.Server(sSide, &tls.Config{
			Certificates: []tls.Certificate{*leaf},
			MinVersion:   tls.VersionTLS12,
		})
		defer ts.Close()
		if err := ts.Handshake(); err != nil {
			srvErr <- err
			return
		}
		buf := make([]byte, 4)
		if _, err := io.ReadFull(ts, buf); err != nil {
			srvErr <- err
			return
		}
		_, err := ts.Write([]byte("pong"))
		srvErr <- err
	}()

	tc := tls.Client(frag, &tls.Config{
		ServerName: "store.steampowered.com",
		RootCAs:    roots,
		MinVersion: tls.VersionTLS12,
	})
	must(t, tc.Handshake())
	_, err = tc.Write([]byte("ping"))
	must(t, err)
	resp := make([]byte, 4)
	_, err = io.ReadFull(tc, resp)
	must(t, err)
	check(t, string(resp) == "pong", "TLS 分片隧道回包异常: %q", resp)
	must(t, <-srvErr)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	handshakeWrites := 0
	for _, w := range rec.writes {
		if len(w) >= 5 && w[0] == 0x16 && w[1] == 0x03 {
			recLen := int(binary.BigEndian.Uint16(w[3:5]))
			if recLen <= 16 {
				handshakeWrites++
			}
		}
	}
	check(t, handshakeWrites >= 3, "ClientHello 应被拆成至少 3 个小 TLS 记录，实际 %d（总写次数 %d）", handshakeWrites, len(rec.writes))
}

func TestFragmentConnPassesThroughNonTLS(t *testing.T) {
	cSide, sSide := net.Pipe()
	defer cSide.Close()
	defer sSide.Close()

	rec := &recordWritesConn{Conn: cSide}
	frag := &fragmentConn{Conn: rec, opts: FragmentOptions{Size: 8}}

	payload := []byte("SSH-2.0-OpenSSH_9.9\r\n")
	done := make(chan []byte, 1)
	go func() {
		buf := make([]byte, len(payload))
		_, _ = io.ReadFull(sSide, buf)
		done <- buf
	}()
	n, err := frag.Write(payload)
	must(t, err)
	check(t, n == len(payload), "写入长度不符")
	got := <-done
	check(t, bytes.Equal(got, payload), "非 TLS 数据被篡改: %q", got)
	rec.mu.Lock()
	check(t, len(rec.writes) == 1, "非 TLS 首包不应被拆分，实际写入 %d 次", len(rec.writes))
	rec.mu.Unlock()
}

func TestSOCKS5AndHTTPMixedPort(t *testing.T) {
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer echoLn.Close()
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(c)
		}
	}()
	echoPort := echoLn.Addr().(*net.TCPAddr).Port

	var resolvedHost string
	p := NewWithLookup(mustRules(t), func(ctx context.Context, host string) ([]net.IP, error) {
		resolvedHost = host
		return []net.IP{net.IPv4(127, 0, 0, 1)}, nil
	}, discardLog())
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	mixed := p.WrapListener(rawLn)
	srv := &http.Server{Handler: p}
	go func() { _ = srv.Serve(mixed) }()
	defer srv.Close()

	proxyAddr := rawLn.Addr().String()

	// 1. SOCKS5 域名请求（命中白名单，经干净解析）
	conn, err := net.DialTimeout("tcp", proxyAddr, 3*time.Second)
	must(t, err)
	defer conn.Close()
	_, err = conn.Write([]byte{0x05, 0x01, 0x00})
	must(t, err)
	var meth [2]byte
	_, err = io.ReadFull(conn, meth[:])
	must(t, err)
	check(t, meth == [2]byte{0x05, 0x00}, "SOCKS5 认证协商响应错误: %x", meth)

	dom := "steamcommunity.com"
	req := make([]byte, 0, 7+len(dom))
	req = append(req, 0x05, 0x01, 0x00, 0x03, byte(len(dom)))
	req = append(req, dom...)
	req = binary.BigEndian.AppendUint16(req, uint16(echoPort))
	_, err = conn.Write(req)
	must(t, err)
	var rep [10]byte
	_, err = io.ReadFull(conn, rep[:])
	must(t, err)
	check(t, rep[0] == 0x05 && rep[1] == 0x00, "SOCKS5 CONNECT 失败: %x", rep)
	check(t, resolvedHost == "steamcommunity.com", "SOCKS5 白名单域名未走干净解析: %q", resolvedHost)

	_, err = conn.Write([]byte("hello-socks5"))
	must(t, err)
	buf := make([]byte, len("hello-socks5"))
	_, err = io.ReadFull(conn, buf)
	must(t, err)
	check(t, string(buf) == "hello-socks5", "SOCKS5 回显错误: %q", buf)

	// 2. 同一端口上的 HTTP GET /proxy.pac
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://" + proxyAddr + "/proxy.pac")
	must(t, err)
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	must(t, err)
	check(t, resp.StatusCode == http.StatusOK, "PAC 状态码 = %d", resp.StatusCode)
	check(t, strings.Contains(string(body), "FindProxyForURL") && strings.Contains(string(body), proxyAddr), "PAC 内容异常:\n%s", body)
}

func TestMITMUpstreamVerificationRejectsUntrustedAndAcceptsTrusted(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "trusted-ok")
	}))
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)

	ca, err := mitm.LoadOrCreate(t.TempDir())
	must(t, err)
	p := NewWithLookup(mustRules(t), failLookup(t, "MITM 不走白名单解析"), discardLog())
	p.allowLoopback = true
	// 默认 skipUpstreamVerify = false，验证自签上游会被拒绝
	p.SetLookupAll(func(context.Context, string) []net.IP { return []net.IP{net.IPv4(127, 0, 0, 1)} })
	p.EnableMITM(ca, func(h string) bool { return h == "steamcommunity.com" })

	px := httptest.NewServer(p)
	defer px.Close()

	tc := connectMITMConn(t, px.Listener.Addr().String(),
		net.JoinHostPort("steamcommunity.com", u.Port()),
		&tls.Config{ServerName: "steamcommunity.com", InsecureSkipVerify: true})
	resp := readMITMResponse(t, tc, "GET / HTTP/1.1\r\nHost: steamcommunity.com\r\nConnection: close\r\n\r\n")
	resp.Body.Close()
	check(t, resp.StatusCode == http.StatusBadGateway, "自签不可信上游应返回 502，实际 %d", resp.StatusCode)

	// 注入上游根证书后应验证通过
	pool := x509.NewCertPool()
	pool.AddCert(up.Certificate())
	p.upstreamRoots = pool
	tc2 := connectMITMConn(t, px.Listener.Addr().String(),
		net.JoinHostPort("steamcommunity.com", u.Port()),
		&tls.Config{ServerName: "steamcommunity.com", InsecureSkipVerify: true})
	resp2 := readMITMResponse(t, tc2, "GET / HTTP/1.1\r\nHost: steamcommunity.com\r\nConnection: close\r\n\r\n")
	defer resp2.Body.Close()
	body, _ := io.ReadAll(resp2.Body)
	check(t, resp2.StatusCode == http.StatusOK && string(body) == "trusted-ok", "可信根池应放行: %d %q", resp2.StatusCode, body)
}

func TestMITMFallsBackForNonTLS(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		buf := make([]byte, 16)
		n, _ := c.Read(buf)
		_, _ = c.Write(append([]byte("ECHO:"), buf[:n]...))
	}()
	port := ln.Addr().(*net.TCPAddr).Port

	ca, err := mitm.LoadOrCreate(t.TempDir())
	must(t, err)
	rs, err := rules.Load([]string{"steam", "github"})
	must(t, err)
	p := NewWithLookup(rs, func(ctx context.Context, host string) ([]net.IP, error) {
		return []net.IP{net.IPv4(127, 0, 0, 1)}, nil
	}, discardLog())
	p.EnableMITM(ca, func(h string) bool { return h == "github.com" })
	px := httptest.NewServer(p)
	defer px.Close()

	conn, err := net.Dial("tcp", px.Listener.Addr().String())
	must(t, err)
	defer conn.Close()
	target := fmt.Sprintf("github.com:%d", port)
	_, err = fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	must(t, err)
	br := bufio.NewReader(conn)
	status, err := br.ReadString('\n')
	must(t, err)
	check(t, strings.Contains(status, "200"), "CONNECT 应成功: %s", status)
	for {
		line, err := br.ReadString('\n')
		must(t, err)
		if line == "\r\n" || line == "\n" {
			break
		}
	}
	_, err = io.WriteString(conn, "SSH-2.0-test")
	must(t, err)
	out := make([]byte, len("ECHO:SSH-2.0-test"))
	_, err = io.ReadFull(br, out)
	must(t, err)
	check(t, string(out) == "ECHO:SSH-2.0-test", "非 TLS 流量回落透传失败: %q", out)
}

func TestRemoteLoopbackTargetBlocked(t *testing.T) {
	rs, err := rules.Load([]string{"steam"})
	must(t, err)
	p := NewWithLookup(rs, failLookup(t, "不应拨号"), discardLog())
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:19181/status", nil)
	req.RemoteAddr = "192.168.1.50:43210"
	rr := httptest.NewRecorder()
	p.ServeHTTP(rr, req)
	check(t, rr.Code == http.StatusForbidden, "非回环客户端访问回环目标应返回 403，实际 %d", rr.Code)

	req2 := httptest.NewRequest(http.MethodConnect, "http://localhost:19181", nil)
	req2.Host = "localhost:19181"
	req2.RemoteAddr = "192.168.1.50:43211"
	rr2 := httptest.NewRecorder()
	p.ServeHTTP(rr2, req2)
	check(t, rr2.Code == http.StatusForbidden, "非回环客户端 CONNECT 回环目标应返回 403，实际 %d", rr2.Code)
}

func TestFragmentConnReassemblesSplitClientHello(t *testing.T) {
	cSide, sSide := net.Pipe()
	defer cSide.Close()
	defer sSide.Close()

	rec := &recordWritesConn{Conn: cSide}
	frag := &fragmentConn{Conn: rec, opts: FragmentOptions{Size: 16}}

	// 构造 1600B 载荷的 TLS ClientHello 记录并分 3 次 Write 写入（模拟大包/后量子分段）
	payload := make([]byte, 1600)
	payload[0] = 0x01 // HandshakeType = ClientHello
	for i := 1; i < len(payload); i++ {
		payload[i] = byte(i)
	}
	raw := make([]byte, 5+len(payload))
	raw[0], raw[1], raw[2] = 0x16, 0x03, 0x01
	binary.BigEndian.PutUint16(raw[3:5], uint16(len(payload)))
	copy(raw[5:], payload)

	readDone := make(chan []byte, 1)
	go func() {
		var reassembled []byte
		var hdr [5]byte
		for len(reassembled) < len(payload) {
			if _, err := io.ReadFull(sSide, hdr[:]); err != nil {
				readDone <- nil
				return
			}
			n := int(binary.BigEndian.Uint16(hdr[3:5]))
			part := make([]byte, n)
			if _, err := io.ReadFull(sSide, part); err != nil {
				readDone <- nil
				return
			}
			reassembled = append(reassembled, part...)
		}
		readDone <- reassembled
	}()

	// 分三段写入：先写 3 字节头，再写 900 字节，再写剩余字节
	for _, chunk := range [][]byte{raw[:3], raw[3:903], raw[903:]} {
		n, err := frag.Write(chunk)
		must(t, err)
		check(t, n == len(chunk), "Write 返回长度异常: %d vs %d", n, len(chunk))
	}
	got := <-readDone
	check(t, bytes.Equal(got, payload), "多包拼装并分片后的 ClientHello 载荷不一致")

	rec.mu.Lock()
	defer rec.mu.Unlock()
	check(t, len(rec.writes) == 100, "1600B 按 16B 分片应产生 100 条 TLS 记录，实际 %d", len(rec.writes))
}

func TestMITMRejectsAbsoluteURIHostMismatch(t *testing.T) {
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "ok")
	}))
	defer up.Close()
	u, err := url.Parse(up.URL)
	must(t, err)

	ca, err := mitm.LoadOrCreate(t.TempDir())
	must(t, err)
	p := NewWithLookup(mustRules(t), failLookup(t, "MITM 不走白名单解析"), discardLog())
	p.allowLoopback = true
	p.skipUpstreamVerify = true
	p.SetLookupAll(func(context.Context, string) []net.IP { return []net.IP{net.IPv4(127, 0, 0, 1)} })
	p.EnableMITM(ca, func(h string) bool { return h == "github.com" })

	px := httptest.NewServer(p)
	defer px.Close()

	tc := connectMITMConn(t, px.Listener.Addr().String(),
		net.JoinHostPort("github.com", u.Port()),
		&tls.Config{ServerName: "github.com", InsecureSkipVerify: true})
	resp := readMITMResponse(t, tc, "GET https://evil.example/secret HTTP/1.1\r\nHost: github.com\r\nConnection: close\r\n\r\n")
	defer resp.Body.Close()
	check(t, resp.StatusCode == http.StatusMisdirectedRequest, "绝对 URI 与 Host 不一致应返回 421，实际 %d", resp.StatusCode)
}

func TestServePACSanitizesHostHeader(t *testing.T) {
	rs, err := rules.Load([]string{"github"})
	must(t, err)
	p := NewWithLookup(rs, failLookup(t, "PAC 不触发解析"), discardLog())

	req := httptest.NewRequest(http.MethodGet, "/proxy.pac", nil)
	req.Host = "127.0.0.1:19180; PROXY evil.example:80"
	ctx := context.WithValue(req.Context(), http.LocalAddrContextKey, &net.TCPAddr{IP: net.IPv4(0, 0, 0, 0), Port: 19180})
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	p.ServeHTTP(rr, req)
	body := rr.Body.String()
	check(t, rr.Code == http.StatusOK, "PAC 应返回 200，实际 %d", rr.Code)
	check(t, !strings.Contains(body, "evil.example"), "恶意 Host 头不应注入 PAC: %s", body)
	check(t, strings.Contains(body, "PROXY 127.0.0.1:19180; DIRECT"), "非法 Host 应回退到本地监听回环地址: %s", body)
}
