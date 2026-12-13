package proxy

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"tongtu/internal/rules"
)

var benchHostPorts = []string{
	"raw.githubusercontent.com:443",
	"steamcommunity.com:443",
	"example.com:8080",
	"[2606:50c0:8000::154]:443",
}

func BenchmarkStripPort(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		stripPort(benchHostPorts[i%len(benchHostPorts)])
	}
}

func BenchmarkHostKey(b *testing.B) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		hostKey(benchHostPorts[i%len(benchHostPorts)])
	}
}

func BenchmarkHostTableGet(b *testing.B) {
	tab := newHostTable(maxTrackedHosts)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		i := 0
		for pb.Next() {
			tab.get(benchHostPorts[i%len(benchHostPorts)])
			i++
		}
	})
}

func BenchmarkPlainHTTPForward(b *testing.B) {
	payload := strings.Repeat("x", 4096)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, payload)
	}))
	defer upstream.Close()
	rs, err := rules.Load([]string{"steam"})
	if err != nil {
		b.Fatal(err)
	}
	p := NewWithLookup(rs, func(context.Context, string) ([]net.IP, error) {
		return nil, errors.New("基准不应触发白名单解析")
	}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	px := httptest.NewServer(p)
	defer px.Close()
	pxURL, _ := url.Parse(px.URL)
	client := &http.Client{Transport: &http.Transport{
		Proxy:               http.ProxyURL(pxURL),
		MaxIdleConnsPerHost: 64,
	}}
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			resp, err := client.Get(upstream.URL + "/x")
			if err != nil {
				b.Error(err)
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
		}
	})
}
