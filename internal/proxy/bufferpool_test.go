package proxy

import "testing"

func TestBufferPoolReusesAndRejectsForeignBuffers(t *testing.T) {
	pool := newProxyBufferPool()
	b := pool.Get()
	if len(b) != proxyBufferSize {
		t.Fatalf("缓冲区长度应为 %d，实际 %d", proxyBufferSize, len(b))
	}
	b[0] = 0x7f
	pool.Put(b)

	again := pool.Get()
	if len(again) != proxyBufferSize || &again[0] != &b[0] {
		t.Fatal("放回后应拿到同一块缓冲区")
	}

	pool.Put(make([]byte, 16)) // 太小的缓冲区不应放回
	select {
	case <-pool.ch:
		t.Fatal("过小的缓冲区不应进入池中")
	default:
	}
}

func TestBufferPoolStaysBounded(t *testing.T) {
	pool := newProxyBufferPool()
	for i := 0; i < proxyBufferKeep+50; i++ {
		pool.Put(make([]byte, proxyBufferSize))
	}
	if n := len(pool.ch); n != proxyBufferKeep {
		t.Fatalf("池容量应有上限 %d，实际 %d", proxyBufferKeep, n)
	}
}
