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

const (
	maxTLSRecordLen  = 16384           // RFC 5246/8446 TLSPlaintext 最大明文载荷长度
	maxFragmentSleep = 2 * time.Second // 单次 ClientHello 分片累计休眠上限，防极端参数挂死转发协程
)

// fragmentConn 包装上游连接，仅对首次写入的 TLS ClientHello 记录执行记录级分片；
// 支持跨多次 Write 拼装大号 ClientHello（如开启 ML-KEM 后量子密钥交换 >1460B），
// 首包处理完成后所有后续写入零拷贝直通。
type fragmentConn struct {
	net.Conn
	opts FragmentOptions
	done bool
	buf  []byte
}

func (c *fragmentConn) Write(b []byte) (int, error) {
	if c.done {
		return c.Conn.Write(b)
	}
	if len(b) == 0 {
		return 0, nil
	}
	data := b
	if len(c.buf) > 0 {
		c.buf = append(c.buf, b...)
		data = c.buf
	}
	// 首字节不是 TLS Handshake（0x16）或版本字节不合法：立即放行并结束分片状态。
	if !couldBeTLSClientHello(data) {
		c.done = true
		c.buf = nil
		if _, err := c.Conn.Write(data); err != nil {
			return 0, err
		}
		return len(b), nil
	}
	// 尚未凑齐 6 字节（5B 记录头 + 1B HandshakeType），继续缓冲。
	if len(data) < 6 {
		if len(c.buf) == 0 {
			c.buf = append([]byte(nil), b...)
		}
		return len(b), nil
	}
	recLen := int(binary.BigEndian.Uint16(data[3:5]))
	if recLen <= c.opts.Size || recLen > maxTLSRecordLen {
		c.done = true
		c.buf = nil
		if _, err := c.Conn.Write(data); err != nil {
			return 0, err
		}
		return len(b), nil
	}
	// 大号 ClientHello 被拆成多次 Write 时继续攒齐完整记录后再拆分。
	if len(data) < 5+recLen {
		if len(c.buf) == 0 {
			c.buf = make([]byte, len(b), 5+recLen)
			copy(c.buf, b)
		}
		return len(b), nil
	}
	c.done = true
	c.buf = nil
	if err := c.writeFragmented(data, recLen); err != nil {
		return 0, err
	}
	return len(b), nil
}

func (c *fragmentConn) writeFragmented(data []byte, recLen int) error {
	if tc, ok := unwrapTCPConn(c.Conn); ok {
		_ = tc.SetNoDelay(true)
	}
	verMajor, verMinor := data[1], data[2]
	payload := data[5 : 5+recLen]
	rest := data[5+recLen:]

	// 将单个 ClientHello TLSPlaintext 记录按 opts.Size 拆成多个合法 TLS Handshake 记录写出。
	var hdr [5]byte
	hdr[0] = 0x16 // Handshake
	hdr[1] = verMajor
	hdr[2] = verMinor
	chunkBuf := make([]byte, 5+c.opts.Size)
	var slept time.Duration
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
			return err
		}
		if c.opts.Interval > 0 && end < len(payload) && slept < maxFragmentSleep {
			d := c.opts.Interval
			if remain := maxFragmentSleep - slept; d > remain {
				d = remain
			}
			time.Sleep(d)
			slept += d
		}
	}
	if len(rest) > 0 {
		if _, err := c.Conn.Write(rest); err != nil {
			return err
		}
	}
	return nil
}

func (c *fragmentConn) CloseWrite() error {
	if !c.done && len(c.buf) > 0 {
		pending := c.buf
		c.done = true
		c.buf = nil
		_, _ = c.Conn.Write(pending)
	}
	return closeWrite(c.Conn)
}

func couldBeTLSClientHello(b []byte) bool {
	if len(b) >= 1 && b[0] != 0x16 {
		return false
	}
	if len(b) >= 2 && b[1] != 0x03 {
		return false
	}
	if len(b) >= 3 && b[2] > 0x04 {
		return false
	}
	if len(b) >= 6 && b[5] != 0x01 {
		return false
	}
	return true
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
