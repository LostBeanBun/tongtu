package proxy

import (
	"encoding/binary"
	"net"
	"time"
)

// FragmentOptions 控制 TLS ClientHello 分片参数。
type FragmentOptions struct {
	Size     int           // 单片明文记录最大载荷字节数（默认 16，范围 1-512）
	Interval time.Duration // 分片间微间隔（0 表示连续发送）
}

// EnableFragment 启用 TLS ClientHello 分片：对命中 match 且未走 MITM 的加密隧道，
// 将首包 ClientHello 按 RFC 5246/8446 拆分为多个标准 TLS Handshake 记录分段发送，
// 无需安装根证书即可绕过部分基于首包 SNI 的阻断，且完整保留端到端 TLS 证书校验。
func (p *Proxy) EnableFragment(opts FragmentOptions, match func(host string) bool) {
	if opts.Size <= 0 {
		opts.Size = 16
	} else if opts.Size > 512 {
		opts.Size = 512
	}
	if opts.Interval < 0 {
		opts.Interval = 0
	} else if opts.Interval > 500*time.Millisecond {
		opts.Interval = 500 * time.Millisecond
	}
	p.fragMu.Lock()
	p.fragOpts = opts
	p.matchFrag = match
	p.fragMu.Unlock()
	p.fragActive.Store(true)
}

// DisableFragment 停用 TLS ClientHello 分片。
func (p *Proxy) DisableFragment() {
	p.fragActive.Store(false)
}

// FragmentEnabled 报告 TLS ClientHello 分片当前是否启用。
func (p *Proxy) FragmentEnabled() bool { return p.fragActive.Load() }

func (p *Proxy) fragmentOptionsFor(host string) (FragmentOptions, bool) {
	if !p.fragActive.Load() {
		return FragmentOptions{}, false
	}
	p.fragMu.RLock()
	opts, match := p.fragOpts, p.matchFrag
	p.fragMu.RUnlock()
	if match != nil && !match(host) {
		return FragmentOptions{}, false
	}
	return opts, true
}

// fragmentConn 包装上游连接，仅对首次写入的 TLS ClientHello 记录执行记录级分片；
// 首包处理完成后所有后续写入零拷贝直通。
type fragmentConn struct {
	net.Conn
	opts FragmentOptions
	done bool
}

func (c *fragmentConn) Write(b []byte) (int, error) {
	if c.done {
		return c.Conn.Write(b)
	}
	c.done = true
	if !isTLSClientHelloRecord(b) {
		return c.Conn.Write(b)
	}
	recLen := int(binary.BigEndian.Uint16(b[3:5]))
	if recLen <= c.opts.Size || 5+recLen > len(b) {
		return c.Conn.Write(b)
	}
	if tc, ok := unwrapTCPConn(c.Conn); ok {
		_ = tc.SetNoDelay(true)
	}
	verMajor, verMinor := b[1], b[2]
	payload := b[5 : 5+recLen]
	rest := b[5+recLen:]

	// 将单个 ClientHello TLSPlaintext 记录按 opts.Size 拆成多个合法 TLS Handshake 记录写出。
	var hdr [5]byte
	hdr[0] = 0x16 // Handshake
	hdr[1] = verMajor
	hdr[2] = verMinor
	chunkBuf := make([]byte, 5+c.opts.Size)
	for off := 0; off < len(payload); off += c.opts.Size {
		end := off + c.opts.Size
		if end > len(payload) {
			end = len(payload)
		}
		part := payload[off:end]
		binary.BigEndian.PutUint16(hdr[3:5], uint16(len(part)))
		copy(chunkBuf[:5], hdr[:])
		copy(chunkBuf[5:5+len(part)], part)
		if _, err := c.Conn.Write(chunkBuf[:5+len(part)]); err != nil {
			return 0, err
		}
		if c.opts.Interval > 0 && end < len(payload) {
			time.Sleep(c.opts.Interval)
		}
	}
	if len(rest) > 0 {
		if _, err := c.Conn.Write(rest); err != nil {
			return 0, err
		}
	}
	return len(b), nil
}

func (c *fragmentConn) CloseWrite() error {
	return closeWrite(c.Conn)
}

func isTLSClientHelloRecord(b []byte) bool {
	// TLS Record Header: ContentType=0x16 (Handshake), LegacyVersion=0x03 0x00..0x04,
	// Length (2 bytes), HandshakeType=0x01 (ClientHello).
	return len(b) >= 6 && b[0] == 0x16 && b[1] == 0x03 && b[2] <= 0x04 && b[5] == 0x01
}

func unwrapTCPConn(c net.Conn) (*net.TCPConn, bool) {
	for c != nil {
		if tc, ok := c.(*net.TCPConn); ok {
			return tc, true
		}
		switch w := c.(type) {
		case *countingConn:
			c = w.Conn
		case *fragmentConn:
			c = w.Conn
		default:
			return nil, false
		}
	}
	return nil, false
}
