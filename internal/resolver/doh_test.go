package resolver

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func fakeDoH(t *testing.T, data string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		name := r.URL.Query().Get("name")
		if name == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Status": 0,
			"Answer": []map[string]any{{"name": name, "type": 1, "TTL": 120, "data": data}},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func newTestResolver(endpoints ...string) *Resolver {
	return New(Config{
		Endpoints: endpoints,
		Timeout:   2 * time.Second,
		CacheMin:  time.Second,
		CacheMax:  time.Minute,
	}, nil)
}

func TestLookupSuccessAndCache(t *testing.T) {
	good, hits := fakeDoH(t, "1.2.3.4")
	r := newTestResolver(good.URL)
	ips, err := r.Lookup(context.Background(), "steamcommunity.com")
	must(t, err)
	if len(ips) != 1 || ips[0].String() != "1.2.3.4" {
		t.Fatalf("意外结果: %v", ips)
	}
	if _, err := r.Lookup(context.Background(), "steamcommunity.com"); err != nil {
		t.Fatalf("二次 Lookup: %v", err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("期望 1 次上游请求，实际 %d 次（缓存未生效）", n)
	}
}

func TestFailoverToSecondEndpoint(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	t.Cleanup(bad.Close)
	good, _ := fakeDoH(t, "5.6.7.8")
	r := newTestResolver(bad.URL, good.URL)
	ips, err := r.Lookup(context.Background(), "github.com")
	must(t, err)
	if len(ips) != 1 || ips[0].String() != "5.6.7.8" {
		t.Fatalf("意外结果: %v", ips)
	}
	order := r.snapshotOrder()
	if order[0] != good.URL {
		t.Fatalf("失败端点未降权: %v", order)
	}
}

func TestLookupPublicFiltersPrivate(t *testing.T) {
	srv, _ := fakeDoH(t, "192.168.1.10")
	r := newTestResolver(srv.URL)
	if _, err := r.LookupPublic(context.Background(), "steamcommunity.com"); err == nil {
		t.Fatal("私网地址应被 LookupPublic 拒绝")
	}
	if _, err := r.Lookup(context.Background(), "steamcommunity.com"); err != nil {
		t.Fatalf("Lookup: %v", err)
	}
}

func TestPublicV4DropsIPv6AndPrivate(t *testing.T) {
	ips := []net.IP{
		net.ParseIP("140.82.112.3"),        // 公网 v4：保留
		net.ParseIP("::ffff:140.82.113.3"), // 4-in-6：压成 v4 保留
		net.ParseIP("2606:50c0:8002::154"), // 纯 v6：滤掉
		net.ParseIP("192.168.1.10"),        // 私网：滤掉
		net.ParseIP("127.0.0.1"),           // 回环：滤掉
		net.ParseIP("::1"),                 // v6 回环：滤掉
		net.ParseIP("0.0.0.0"),             // 未指定：滤掉
	}
	got := publicV4(ips)
	if len(got) != 2 {
		t.Fatalf("期望保留 2 个公网 IPv4，实际 %d: %v", len(got), got)
	}
	if got[0].String() != "140.82.112.3" || got[1].String() != "140.82.113.3" {
		t.Fatalf("保留结果不对: %v", got)
	}
	for _, ip := range got {
		if ip.To4() == nil {
			t.Fatalf("不应保留 IPv6: %v", ip)
		}
	}
	if out := publicV4([]net.IP{net.ParseIP("2606:50c0:8002::154")}); len(out) != 0 {
		t.Fatalf("全 v6 输入应返回空: %v", out)
	}
}

func TestResolveSet(t *testing.T) {
	srv, _ := fakeDoH(t, "9.9.9.9")
	r := newTestResolver(srv.URL)
	got := r.ResolveSet(context.Background(), []string{"a.example.com", "b.example.com"}, 4)
	if len(got) != 2 {
		t.Fatalf("期望解析 2 个主机，实际 %d", len(got))
	}
	for h, ips := range got {
		if len(ips) == 0 || ips[0].String() != "9.9.9.9" {
			t.Errorf("%s 解析异常: %v", h, ips)
		}
	}
}

func TestHealthReporting(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	t.Cleanup(bad.Close)
	good, _ := fakeDoH(t, "3.3.3.3")
	r := newTestResolver(bad.URL, good.URL)
	if _, err := r.Lookup(context.Background(), "github.com"); err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	h := r.Health()
	if len(h) != 2 {
		t.Fatalf("期望2个端点，实际 %d", len(h))
	}
	var badOK, goodOK bool
	for _, item := range h {
		if item.Endpoint == bad.URL {
			badOK = item.OK
			if item.LastError == "" {
				t.Error("坏端点应有错误信息")
			}
		}
		if item.Endpoint == good.URL {
			goodOK = item.OK
		}
	}
	if badOK {
		t.Error("坏端点不应标记为健康")
	}
	if !goodOK {
		t.Error("好端点应标记为健康")
	}
}

func TestResetClearsCacheAndRestoresOrder(t *testing.T) {
	var badHits, goodHits atomic.Int64
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		badHits.Add(1)
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	t.Cleanup(bad.Close)
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		goodHits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Status": 0,
			"Answer": []map[string]any{{
				"name": r.URL.Query().Get("name"), "type": 1, "TTL": 120, "data": "5.6.7.8",
			}},
		})
	}))
	t.Cleanup(good.Close)
	r := newTestResolver(bad.URL, good.URL)
	ctx := context.Background()
	if _, err := r.Lookup(ctx, "github.com"); err != nil {
		t.Fatalf("Lookup: %v", err)
	}
	if got := badHits.Load(); got != 1 {
		t.Fatalf("首次查询应访问坏端点 1 次，实际 %d", got)
	}
	if order := r.snapshotOrder(); order[0] != good.URL {
		t.Fatalf("失败端点应被降权到队尾: %v", order)
	}
	if _, err := r.Lookup(ctx, "github.com"); err != nil {
		t.Fatalf("二次 Lookup: %v", err)
	}
	if got := goodHits.Load(); got != 1 {
		t.Fatalf("缓存命中时不应再次请求，实际 %d 次", got)
	}
	r.Reset()
	if order := r.snapshotOrder(); order[0] != bad.URL || order[1] != good.URL {
		t.Fatalf("Reset 后端点顺序应恢复为配置顺序: %v", order)
	}
	for _, h := range r.Health() {
		if h.LastError != "" {
			t.Fatalf("Reset 后不应保留端点故障标记: %+v", h)
		}
	}
	if _, ok := r.fromCache("github.com"); ok {
		t.Fatal("Reset 后 DNS 缓存应为空")
	}
	if _, err := r.Lookup(ctx, "github.com"); err != nil {
		t.Fatalf("Reset 后 Lookup: %v", err)
	}
	if got := badHits.Load(); got != 2 {
		t.Fatalf("Reset 后应重新探测坏端点（实际 %d 次）", got)
	}
	if got := goodHits.Load(); got != 2 {
		t.Fatalf("Reset 后应重新请求好端点（实际 %d 次）", got)
	}
}

func TestGraceWindowAccountsLateFailures(t *testing.T) {
	good, _ := fakeDoH(t, "1.2.3.4")
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(lookupGraceWindow + 700*time.Millisecond)
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	t.Cleanup(slow.Close)
	r := New(Config{
		Endpoints: []string{slow.URL, good.URL},
		Timeout:   5 * time.Second,
		CacheMin:  time.Second,
		CacheMax:  time.Minute,
	}, nil)
	ips := r.LookupAllUncached(context.Background(), "example.com")
	if len(ips) != 1 || ips[0].String() != "1.2.3.4" {
		t.Fatalf("应拿到健康端点的结果，实际 %v", ips)
	}
	hasSlow := func() bool {
		for _, ep := range r.unionOrder() {
			if ep == slow.URL {
				return true
			}
		}
		return false
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) && hasSlow() {
		time.Sleep(50 * time.Millisecond)
	}
	check(t, !(hasSlow()), "宽限期后到达的失败结果未被记账：慢端点仍在并查名单里，breaker 永不生效")
	start := time.Now()
	ips2 := r.LookupAllUncached(context.Background(), "example.com")
	elapsed := time.Since(start)
	if len(ips2) != 1 || ips2[0].String() != "1.2.3.4" {
		t.Fatalf("第二次并查结果异常: %v", ips2)
	}
	if elapsed >= lookupGraceWindow {
		t.Fatalf("breaker 生效后第二次并查不应再等宽限期，实际耗时 %v", elapsed)
	}
}

func fakeDoHTyped(t *testing.T, status int, a, aaaa []string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		name := r.URL.Query().Get("name")
		if name == "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var data []string
		var rr int
		switch r.URL.Query().Get("type") {
		case "A":
			data, rr = a, 1
		case "AAAA":
			data, rr = aaaa, 28
		default:
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		answers := make([]map[string]any, 0, len(data))
		for _, d := range data {
			answers = append(answers, map[string]any{"name": name, "type": rr, "TTL": 120, "data": d})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Status": status, "Answer": answers})
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func TestNODATAFallsBackToAAAA(t *testing.T) {
	const v6 = "2606:50c0:8002::154"
	srv, hits := fakeDoHTyped(t, 0, nil, []string{v6})
	r := newTestResolver(srv.URL)
	ctx := context.Background()
	ips, err := r.Lookup(ctx, "v6only.example.com")
	must(t, err)
	if len(ips) != 1 || ips[0].String() != v6 {
		t.Fatalf("应拿到 AAAA 兜底结果，实际 %v", ips)
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("应先查 A 再查 AAAA（2 次上游请求），实际 %d 次", n)
	}
	for _, h := range r.Health() {
		if !h.OK {
			t.Fatalf("端点应保持健康（NODATA 是回答不是故障）: %+v", h)
		}
	}
	if _, err := r.Lookup(ctx, "v6only.example.com"); err != nil {
		t.Fatalf("二次 Lookup: %v", err)
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("缓存命中后不应再请求上游，实际 %d 次", n)
	}
	if _, err := r.LookupPublic(ctx, "v6only.example.com"); err == nil {
		t.Fatal("LookupPublic 应拒绝只有 IPv6 的域名（预热口径只认 IPv4）")
	}
}

func TestNXDOMAINIsAnswerNotFailure(t *testing.T) {
	srv, hits := fakeDoHTyped(t, 3, nil, nil)
	r := newTestResolver(srv.URL)
	if ips := r.LookupAllUncached(context.Background(), "nope.example.com"); ips != nil {
		t.Fatalf("不存在的域名不应返回候选，实际 %v", ips)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("NXDOMAIN 后不应再查 AAAA，期望 1 次请求，实际 %d 次", n)
	}
	for _, h := range r.Health() {
		if !h.OK || h.LastError != "" {
			t.Fatalf("NXDOMAIN 后端点应保持健康: %+v", h)
		}
	}
}

func TestNXDOMAINDoesNotDemoteEndpoint(t *testing.T) {
	nx, _ := fakeDoHTyped(t, 3, nil, nil)
	good, _ := fakeDoH(t, "7.7.7.7")
	r := newTestResolver(nx.URL, good.URL)
	ips, err := r.Lookup(context.Background(), "example.com")
	must(t, err)
	if len(ips) != 1 || ips[0].String() != "7.7.7.7" {
		t.Fatalf("应拿到健康端点的结果，实际 %v", ips)
	}
	order := r.snapshotOrder()
	if order[0] != nx.URL {
		t.Fatalf("NXDOMAIN 端点不应被降权到队尾: %v", order)
	}
	for _, h := range r.Health() {
		if h.Endpoint == nx.URL && (!h.OK || h.LastError != "") {
			t.Fatalf("NXDOMAIN 端点应保持健康: %+v", h)
		}
	}
}

func TestSERVFAILStillMarksEndpointFailure(t *testing.T) {
	bad, _ := fakeDoHTyped(t, 2, nil, nil)
	good, _ := fakeDoH(t, "8.8.4.4")
	r := newTestResolver(bad.URL, good.URL)
	ips, err := r.Lookup(context.Background(), "example.com")
	must(t, err)
	if len(ips) != 1 || ips[0].String() != "8.8.4.4" {
		t.Fatalf("应拿到健康端点的结果，实际 %v", ips)
	}
	order := r.snapshotOrder()
	if order[0] != good.URL {
		t.Fatalf("SERVFAIL 端点应被降权到队尾: %v", order)
	}
	for _, h := range r.Health() {
		if h.Endpoint == bad.URL {
			if h.OK {
				t.Fatalf("SERVFAIL 端点不应标记为健康: %+v", h)
			}
			if !strings.Contains(h.LastError, "rcode 2") {
				t.Fatalf("错误信息应保留 rcode: %+v", h)
			}
		}
	}
}

func TestNoRecordsOnBothTypesIsNotFailure(t *testing.T) {
	srv, hits := fakeDoHTyped(t, 0, nil, nil)
	r := newTestResolver(srv.URL)
	if ips := r.LookupAllUncached(context.Background(), "empty.example.com"); ips != nil {
		t.Fatalf("无记录的域名不应返回候选，实际 %v", ips)
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("应先查 A 再查 AAAA（2 次上游请求），实际 %d 次", n)
	}
	for _, h := range r.Health() {
		if !h.OK {
			t.Fatalf("端点应保持健康: %+v", h)
		}
	}
}

func TestParseHosts(t *testing.T) {
	text := `# GitHub520 Host Start
140.82.112.3                  github.com
140.82.113.4                  github.com
20.205.243.166                gist.github.com   # 注释

not-an-ip                     example.com
1.2.3.4                       # 缺主机名
::1                           ipv6.example.com
`
	entries := map[string][]net.IP{}
	n := parseHosts(text, entries)
	if n != 3 {
		t.Fatalf("条目数 = %d, 期望 3", n)
	}
	if got := entries["github.com"]; len(got) != 2 {
		t.Fatalf("github.com IP 数 = %d, 期望 2", len(got))
	}
	if got := entries["gist.github.com"]; len(got) != 1 || got[0].String() != "20.205.243.166" {
		t.Fatalf("gist.github.com = %v, 期望 [20.205.243.166]", got)
	}
	if _, ok := entries["example.com"]; ok {
		t.Fatal("非法 IP 不应被解析")
	}
	if _, ok := entries["ipv6.example.com"]; ok {
		t.Fatal("IPv6 应被跳过（仅取 A 记录）")
	}
}

func TestParseHostsDedup(t *testing.T) {
	text := "140.82.112.3 github.com\n140.82.112.3 github.com\n"
	entries := map[string][]net.IP{}
	parseHosts(text, entries)
	if got := entries["github.com"]; len(got) != 1 {
		t.Fatalf("去重后 IP 数 = %d, 期望 1", len(got))
	}
}

func TestRemoteHostsInvalidateRefetches(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "140.82.112.3 github.com\n")
	}))
	t.Cleanup(srv.Close)
	rh := newRemoteHosts([]string{srv.URL}, time.Minute, srv.Client(), nil)
	if got := rh.ips("github.com"); len(got) != 0 {
		t.Fatalf("首次调用只应触发后台抓取，实际已返回 %v", got)
	}
	waitRemoteIPs(t, rh, "github.com")
	rh.invalidate()
	if got := rh.ips("github.com"); len(got) != 0 {
		t.Fatalf("invalidate 后应立即丢弃旧数据，实际仍返回 %v", got)
	}
	waitRemoteIPs(t, rh, "github.com")
	if got := hits.Load(); got < 2 {
		t.Fatalf("invalidate 后应重新抓取，实际只请求 %d 次", got)
	}
}

func TestConcurrentLookupCoalesced(t *testing.T) {
	release := make(chan struct{})
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Status": 0,
			"Answer": []map[string]any{{"name": r.URL.Query().Get("name"), "type": 1, "TTL": 120, "data": "1.2.3.4"}},
		})
	}))
	t.Cleanup(srv.Close)
	r := newTestResolver(srv.URL)

	start := make(chan struct{})
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ips, err := r.Lookup(context.Background(), "github.com")
			if err != nil {
				errs <- err
				return
			}
			if len(ips) != 1 || ips[0].String() != "1.2.3.4" {
				errs <- fmt.Errorf("并发解析结果异常: %v", ips)
			}
		}()
	}
	close(start)
	deadline := time.Now().Add(2 * time.Second)
	for hits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // 让其余 goroutine 加入同一次查询
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("同域名并发解析应合并为 1 次上游请求，实际 %d 次", n)
	}
	if got := r.Stats().Coalesced; got == 0 {
		t.Error("Stats.Coalesced 应记录被合并的并发查询")
	}
}

func TestConcurrentLookupAllCoalesced(t *testing.T) {
	release := make(chan struct{})
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		<-release
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Status": 0,
			"Answer": []map[string]any{{"name": r.URL.Query().Get("name"), "type": 1, "TTL": 120, "data": "5.6.7.8"}},
		})
	}))
	t.Cleanup(srv.Close)
	r := newTestResolver(srv.URL)

	start := make(chan struct{})
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ips := r.LookupAllUncached(context.Background(), "steamcommunity.com")
			if len(ips) != 1 || ips[0].String() != "5.6.7.8" {
				errs <- fmt.Errorf("并发优选结果异常: %v", ips)
			}
		}()
	}
	close(start)
	deadline := time.Now().Add(2 * time.Second)
	for hits.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("同域名并发优选应合并为 1 次探测，实际 %d 次", n)
	}
}

func TestCanceledLookupKeepsEndpointHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	r := newTestResolver(srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	if _, err := r.Lookup(ctx, "github.com"); err == nil {
		t.Fatal("调用方取消后应返回错误")
	}
	for _, h := range r.Health() {
		if h.LastError != "" {
			t.Fatalf("调用方取消不应把端点记成故障: %+v", h)
		}
	}
	if order := r.unionOrder(); len(order) == 0 || order[0] != srv.URL {
		t.Fatalf("取消后端点应仍在可用顺序里: %v", order)
	}
}

func TestLatencyOrderingPrefersFastEndpoint(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"Status": 0,
			"Answer": []map[string]any{{"name": r.URL.Query().Get("name"), "type": 1, "TTL": 120, "data": "4.4.4.4"}},
		})
	}))
	t.Cleanup(slow.Close)
	fast, _ := fakeDoH(t, "8.8.8.8")
	r := newTestResolver(slow.URL, fast.URL)
	if ips := r.LookupAllUncached(context.Background(), "example.com"); len(ips) == 0 {
		t.Fatal("应至少拿到一个端点的结果")
	}
	order := r.unionOrder()
	if len(order) != 2 || order[0] != fast.URL {
		t.Fatalf("测出延迟后应优先更快的端点，实际顺序 %v", order)
	}
	var fastMs int64
	for _, h := range r.Health() {
		if h.Endpoint == fast.URL {
			fastMs = h.LatencyMs
		}
	}
	if fastMs == 0 {
		t.Fatal("健康状态应带出端点的平均延迟")
	}
}

func TestStatsCountCacheAndSystemFallback(t *testing.T) {
	good, _ := fakeDoH(t, "1.2.3.4")
	r := newTestResolver(good.URL)
	ctx := context.Background()
	if _, err := r.Lookup(ctx, "github.com"); err != nil {
		t.Fatalf("首次 Lookup: %v", err)
	}
	if _, err := r.Lookup(ctx, "github.com"); err != nil {
		t.Fatalf("二次 Lookup: %v", err)
	}
	if s := r.Stats(); s.CacheMisses != 1 || s.CacheHits != 1 {
		t.Fatalf("缓存计数异常: %+v", s)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	t.Cleanup(bad.Close)
	r2 := newTestResolver(bad.URL)
	if _, err := r2.Lookup(ctx, "localhost"); err != nil {
		t.Fatalf("DoH 失败时应回退系统解析: %v", err)
	}
	if s := r2.Stats(); s.SystemFallbacks != 1 {
		t.Fatalf("应记录一次系统 DNS 回退，实际 %+v", s)
	}
}

func TestNegativeCacheShortCircuitsConfirmedFailures(t *testing.T) {
	srv, hits := fakeDoHTyped(t, 3, nil, nil) // NXDOMAIN
	r := newTestResolver(srv.URL)
	ctx := context.Background()
	if _, err := r.Lookup(ctx, "no-such-host.invalid"); err == nil {
		t.Fatal("不存在的域名应解析失败")
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("首次解析应访问一次端点，实际 %d", n)
	}
	if _, err := r.Lookup(ctx, "no-such-host.invalid"); err == nil {
		t.Fatal("负缓存命中时应返回同样的失败")
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("负缓存命中后不应再访问端点，实际 %d 次", n)
	}
	if s := r.Stats(); s.NegativeHits != 1 {
		t.Fatalf("应记录一次负缓存命中，实际 %+v", s)
	}
	r.Reset()
	if _, err := r.Lookup(ctx, "no-such-host.invalid"); err == nil {
		t.Fatal("Reset 后仍应返回失败")
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("Reset 后应重新解析（负缓存应被清空），实际 %d 次", n)
	}
}

func TestTransportFailureIsNotNegativelyCached(t *testing.T) {
	var hits atomic.Int64
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	t.Cleanup(bad.Close)
	r := newTestResolver(bad.URL)
	ctx := context.Background()
	if _, err := r.Lookup(ctx, "no-such-host.invalid"); err == nil {
		t.Fatal("端点失败且系统解析失败时应返回错误")
	}
	if _, err := r.Lookup(ctx, "no-such-host.invalid"); err == nil {
		t.Fatal("第二次仍应返回错误")
	}
	if n := hits.Load(); n != 2 {
		t.Fatalf("端点传输失败属于临时故障，不应负缓存（期望重试 2 次，实际 %d 次）", n)
	}
	if s := r.Stats(); s.NegativeHits != 0 {
		t.Fatalf("临时故障不应产生负缓存命中: %+v", s)
	}
}

func TestCacheStaysBounded(t *testing.T) {
	r := newTestResolver("https://doh.invalid/dns-query")
	ip := net.IPv4(1, 2, 3, 4)
	for i := 0; i < maxCacheEntries+500; i++ {
		r.store(fmt.Sprintf("h%d.example", i), []net.IP{ip}, time.Minute)
	}
	r.mu.Lock()
	n := len(r.cache)
	r.mu.Unlock()
	if n > maxCacheEntries {
		t.Fatalf("缓存超过上限：%d > %d", n, maxCacheEntries)
	}
	// 最新写入的条目必须还在（先腾位置再写入）。
	if _, ok := r.fromCache(fmt.Sprintf("h%d.example", maxCacheEntries+499)); !ok {
		t.Fatal("最新写入的条目不应被淘汰")
	}
}

func TestCacheTrimDropsExpiredFirst(t *testing.T) {
	r := newTestResolver("https://doh.invalid/dns-query")
	ip := net.IPv4(1, 2, 3, 4)
	for i := 0; i < maxCacheEntries; i++ {
		r.store(fmt.Sprintf("old%d.example", i), []net.IP{ip}, -time.Second) // 已过期
	}
	for i := 0; i < 100; i++ {
		r.store(fmt.Sprintf("new%d.example", i), []net.IP{ip}, time.Minute)
	}
	r.mu.Lock()
	n := len(r.cache)
	r.mu.Unlock()
	if n > maxCacheEntries {
		t.Fatalf("缓存超过上限：%d", n)
	}
	for i := 0; i < 100; i++ {
		if _, ok := r.fromCache(fmt.Sprintf("new%d.example", i)); !ok {
			t.Fatalf("新条目 new%d.example 被误删", i)
		}
	}
}

func TestNegativeCacheStaysBounded(t *testing.T) {
	r := newTestResolver("https://doh.invalid/dns-query")
	for i := 0; i < maxNegativeEntries+200; i++ {
		r.storeNegative(fmt.Sprintf("bad%d.example", i), fmt.Errorf("boom"))
	}
	r.mu.Lock()
	n := len(r.neg)
	r.mu.Unlock()
	if n > maxNegativeEntries {
		t.Fatalf("负缓存超过上限：%d > %d", n, maxNegativeEntries)
	}
}

func waitRemoteIPs(t *testing.T, rh *remoteHosts, host string) []net.IP {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ips := rh.ips(host); len(ips) > 0 {
			return ips
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待远程 hosts 抓取超时（%s）", host)
	return nil
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, ok bool, msg ...any) {
	t.Helper()
	if !ok {
		t.Fatal(msg...)
	}
}

func TestParseHostsSupportsMultipleAliases(t *testing.T) {
	out := make(map[string][]net.IP)
	n := parseHosts("140.82.112.3 github.com www.github.com # comment\n", out)
	if n != 2 {
		t.Fatalf("期望解析 2 个主机别名，实际 %d: %+v", n, out)
	}
	if len(out["github.com"]) != 1 || len(out["www.github.com"]) != 1 {
		t.Fatalf("多别名 hosts 行解析异常: %+v", out)
	}
}
