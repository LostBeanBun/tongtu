package proxy

// proxyBufferPool 复用 ReverseProxy 的拷贝缓冲区。
//
// httputil.ReverseProxy 在未配置 BufferPool 时，每个响应都会新分配一块 32KB 缓冲区
// （微基准里占了代理路径总分配量的一半左右）。浏览器的并发连接多，复用后能明显降低
// 分配压力与 GC 频率。
//
// 用带缓冲的 channel 而不是 sync.Pool：channel 的元素类型固定，取出 / 放回 []byte
// 不会产生装箱分配；池满时直接丢弃，内存占用有明确上限。
type proxyBufferPool struct {
	ch chan []byte
}

const (
	proxyBufferSize = 32 << 10
	proxyBufferKeep = 128 // 最多缓存 128 块（约 4MB），足以覆盖常见并发
)

func newProxyBufferPool() *proxyBufferPool {
	return &proxyBufferPool{ch: make(chan []byte, proxyBufferKeep)}
}

func (p *proxyBufferPool) Get() []byte {
	select {
	case b := <-p.ch:
		return b
	default:
		return make([]byte, proxyBufferSize)
	}
}

func (p *proxyBufferPool) Put(b []byte) {
	if cap(b) < proxyBufferSize {
		return // 不是本池发出的缓冲区，交给 GC
	}
	select {
	case p.ch <- b[:proxyBufferSize]:
	default: // 池满：丢弃，避免堆积
	}
}
