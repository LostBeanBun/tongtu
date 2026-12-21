package proxy

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	socks5Version = 0x05
	socks5NoAuth  = 0x00
	socks5CmdConn = 0x01
	socks5AtypV4  = 0x01
	socks5AtypDom = 0x03
	socks5AtypV6  = 0x04

	socks5RepSuccess         = 0x00
	socks5RepGeneralFailure  = 0x01
	socks5RepNotAllowed      = 0x02
	socks5RepHostUnreachable = 0x04
	socks5RepCmdUnsupported  = 0x07
	socks5RepAtypUnsupported = 0x08
)

// WrapListener 将原始 TCP 监听器包装为单端口混合监听器：
// 首字节为 0x05 的连接自动按 SOCKS5（RFC 1928 No-Auth + CONNECT）处理，
// 其余连接（HTTP / HTTPS CONNECT）透传给 http.Server，零额外端口占用。
func (p *Proxy) WrapListener(ln net.Listener) net.Listener {
	ml := &mixedListener{
		Listener: ln,
		proxy:    p,
		httpCh:   make(chan net.Conn, 64),
		errCh:    make(chan error, 1),
		closed:   make(chan struct{}),
	}
	go ml.acceptLoop()
	return ml
}

type mixedListener struct {
	net.Listener
	proxy     *Proxy
	httpCh    chan net.Conn
	errCh     chan error
	closeOnce sync.Once
	closed    chan struct{}
}

func (l *mixedListener) acceptLoop() {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			select {
			case l.errCh <- err:
			default:
			}
			l.closeSignal()
			return
		}
		go l.dispatch(conn)
	}
}

func (l *mixedListener) dispatch(conn net.Conn) {
	var first [1]byte
	_ = conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	_, err := io.ReadFull(conn, first[:])
	_ = conn.SetReadDeadline(time.Time{})
	if err != nil {
		_ = conn.Close()
		return
	}
	wrapped := &firstByteConn{Conn: conn, first: first[0]}
	if first[0] == socks5Version {
		l.proxy.handleSOCKS5(wrapped, l.Listener.Addr())
		return
	}
	select {
	case l.httpCh <- wrapped:
	case <-l.closed:
		_ = conn.Close()
	}
}

func (l *mixedListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.httpCh:
		return c, nil
	case err := <-l.errCh:
		return nil, err
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *mixedListener) closeSignal() {
	l.closeOnce.Do(func() { close(l.closed) })
}

func (l *mixedListener) Close() error {
	l.closeSignal()
	err := l.Listener.Close()
	for {
		select {
		case c := <-l.httpCh:
			_ = c.Close()
		default:
			return err
		}
	}
}

// firstByteConn 只在栈上保存嗅探过的首字节，首字节读出后直接透传底层 net.Conn，
// 避免每条 HTTP/HTTPS/MITM 连接常驻一个 4KB bufio.Reader。
type firstByteConn struct {
	net.Conn
	first byte
	read  bool
}

func (c *firstByteConn) Read(p []byte) (int, error) {
	if !c.read {
		if len(p) == 0 {
			return 0, nil
		}
		p[0] = c.first
		c.read = true
		return 1, nil
	}
	return c.Conn.Read(p)
}

func (c *firstByteConn) CloseWrite() error { return closeWrite(c.Conn) }

// drainBuffered 若 bufio.Reader 仍有已读入但未消费的字节，拷出少量残余字节与底层 conn 拼接，
// 读完后立刻释放 bufio.Reader 缓冲，不再把它永久留在数据通路里。
func drainBuffered(br *bufio.Reader, conn net.Conn) io.Reader {
	if br == nil {
		return conn
	}
	n := br.Buffered()
	if n <= 0 {
		return conn
	}
	peeked, err := br.Peek(n)
	if err != nil || len(peeked) == 0 {
		return conn
	}
	buf := make([]byte, len(peeked))
	copy(buf, peeked)
	return io.MultiReader(bytes.NewReader(buf), conn)
}

func (p *Proxy) handleSOCKS5(client net.Conn, localAddr net.Addr) {
	br := bufio.NewReaderSize(client, 512)
	_ = client.SetDeadline(time.Now().Add(15 * time.Second))
	target, err := socks5Handshake(client, br)
	if err != nil {
		p.log.Debug("SOCKS5 握手失败", "remote", client.RemoteAddr(), "err", err)
		_ = client.Close()
		return
	}
	_ = client.SetDeadline(time.Time{})

	p.c.requests.Add(1)
	hs := p.hosts.get(target)
	if hs != nil {
		hs.requests.Add(1)
	}

	ctx := context.WithValue(context.Background(), http.LocalAddrContextKey, localAddr)
	if isSelfTarget(ctx, target, "443") || isRemoteLoopbackTarget(client.RemoteAddr().String(), target) {
		_ = writeSOCKS5Reply(client, socks5RepNotAllowed, nil)
		_ = client.Close()
		return
	}

	dialCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	up, err := p.dialContext(dialCtx, "tcp", target)
	cancel()
	if err != nil {
		p.log.Debug("SOCKS5 上游拨号失败", "target", target, "err", err)
		_ = writeSOCKS5Reply(client, socks5RepHostUnreachable, nil)
		_ = client.Close()
		return
	}
	if err := writeSOCKS5Reply(client, socks5RepSuccess, up.LocalAddr()); err != nil {
		_ = up.Close()
		_ = client.Close()
		return
	}

	p.startTunnelRelay(client, drainBuffered(br, client), up, target, hs)
}

func socks5Handshake(conn net.Conn, br *bufio.Reader) (string, error) {
	// 1. 认证方法协商：VER(1) + NMETHODS(1) + METHODS(NMETHODS)
	var head [2]byte
	if _, err := io.ReadFull(br, head[:]); err != nil {
		return "", err
	}
	if head[0] != socks5Version {
		return "", fmt.Errorf("不支持的 SOCKS 版本: %d", head[0])
	}
	nMethods := int(head[1])
	if nMethods == 0 {
		return "", errors.New("SOCKS5 缺少认证方法")
	}
	methods := make([]byte, nMethods)
	if _, err := io.ReadFull(br, methods); err != nil {
		return "", err
	}
	hasNoAuth := false
	for _, m := range methods {
		if m == socks5NoAuth {
			hasNoAuth = true
			break
		}
	}
	if !hasNoAuth {
		_, _ = conn.Write([]byte{socks5Version, 0xFF})
		return "", errors.New("客户端不支持无认证 SOCKS5")
	}
	if _, err := conn.Write([]byte{socks5Version, socks5NoAuth}); err != nil {
		return "", err
	}

	// 2. 请求解析：VER(1) + CMD(1) + RSV(1) + ATYP(1) + DST.ADDR + DST.PORT(2)
	var req [4]byte
	if _, err := io.ReadFull(br, req[:]); err != nil {
		return "", err
	}
	if req[0] != socks5Version {
		return "", fmt.Errorf("无效请求版本: %d", req[0])
	}
	if req[1] != socks5CmdConn {
		_ = writeSOCKS5Reply(conn, socks5RepCmdUnsupported, nil)
		return "", fmt.Errorf("仅支持 SOCKS5 CONNECT 命令，收到 %d", req[1])
	}
	var host string
	switch req[3] {
	case socks5AtypV4:
		var ip [4]byte
		if _, err := io.ReadFull(br, ip[:]); err != nil {
			return "", err
		}
		host = net.IP(ip[:]).String()
	case socks5AtypDom:
		lb, err := br.ReadByte()
		if err != nil {
			return "", err
		}
		if lb == 0 {
			_ = writeSOCKS5Reply(conn, socks5RepGeneralFailure, nil)
			return "", errors.New("SOCKS5 空域名")
		}
		dom := make([]byte, int(lb))
		if _, err := io.ReadFull(br, dom); err != nil {
			return "", err
		}
		host = string(dom)
	case socks5AtypV6:
		var ip [16]byte
		if _, err := io.ReadFull(br, ip[:]); err != nil {
			return "", err
		}
		host = net.IP(ip[:]).String()
	default:
		_ = writeSOCKS5Reply(conn, socks5RepAtypUnsupported, nil)
		return "", fmt.Errorf("不支持的 SOCKS5 地址类型: %d", req[3])
	}
	var portBuf [2]byte
	if _, err := io.ReadFull(br, portBuf[:]); err != nil {
		return "", err
	}
	port := binary.BigEndian.Uint16(portBuf[:])
	if port == 0 {
		_ = writeSOCKS5Reply(conn, socks5RepGeneralFailure, nil)
		return "", errors.New("SOCKS5 目标端口为 0")
	}
	return net.JoinHostPort(host, strconv.Itoa(int(port))), nil
}

func writeSOCKS5Reply(w io.Writer, rep byte, bindAddr net.Addr) error {
	ip := net.IPv4zero.To4()
	port := 0
	if ta, ok := bindAddr.(*net.TCPAddr); ok && ta != nil {
		if v4 := ta.IP.To4(); v4 != nil {
			ip = v4
		} else if len(ta.IP) == net.IPv6len {
			var resp [22]byte
			resp[0] = socks5Version
			resp[1] = rep
			resp[2] = 0x00
			resp[3] = socks5AtypV6
			copy(resp[4:20], ta.IP)
			binary.BigEndian.PutUint16(resp[20:22], uint16(ta.Port))
			_, err := w.Write(resp[:])
			return err
		}
		port = ta.Port
	}
	var resp [10]byte
	resp[0] = socks5Version
	resp[1] = rep
	resp[2] = 0x00
	resp[3] = socks5AtypV4
	copy(resp[4:8], ip)
	binary.BigEndian.PutUint16(resp[8:10], uint16(port))
	_, err := w.Write(resp[:])
	return err
}
