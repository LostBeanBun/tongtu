package resolver

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestResetConcurrentWithLookupNoRace(t *testing.T) {
	srv, _ := fakeDoH(t, "140.82.113.3")
	r := New(Config{
		Endpoints: []string{srv.URL},
		Timeout:   2 * time.Second,
		CacheMin:  time.Second,
		CacheMax:  10 * time.Second,
	}, nil)
	var wg sync.WaitGroup
	ctx := context.Background()
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				if id%2 == 0 {
					_, _ = r.Lookup(ctx, "github.com")
				} else {
					_ = r.LookupAllUncached(ctx, "github.com")
				}
			}
		}(i)
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for j := 0; j < 20; j++ {
			r.Reset()
		}
	}()
	wg.Wait()
}

func TestParseHostsRejectsPrivateIPs(t *testing.T) {
	text := `
10.0.0.5         github.com
192.168.1.1      github.com
172.16.0.1       github.com
127.0.0.1        github.com
140.82.113.3     github.com
`
	entries := map[string][]net.IP{}
	n := parseHosts(text, entries)
	if n != 1 {
		t.Fatalf("应仅保留 1 条公网记录，实际 %d: %v", n, entries)
	}
	if len(entries["github.com"]) != 1 || entries["github.com"][0].String() != "140.82.113.3" {
		t.Fatalf("私网地址应被过滤: %v", entries["github.com"])
	}
}

func TestLookupAllUncachedCanceledDoesNotCacheStaticPartial(t *testing.T) {
	block := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(block)
		slow.Close()
	})
	r := New(Config{
		Endpoints:   []string{slow.URL},
		Timeout:     2 * time.Second,
		CacheMin:    time.Minute,
		CacheMax:    10 * time.Minute,
		StaticHosts: map[string][]string{"github.com": {"140.82.112.3"}},
	}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_ = r.LookupAllUncached(ctx, "github.com")
	if ips, ok := r.fromCache("github.com"); ok {
		t.Fatalf("取消的查询不应把残缺静态结果写入缓存: %v", ips)
	}
}
