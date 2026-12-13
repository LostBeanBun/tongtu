package proxy

import (
	"testing"
)

func TestHostKeyNormalizes(t *testing.T) {
	cases := map[string]string{
		"Example.COM:443":            "example.com",
		"example.com":                "example.com",
		"example.com.":               "example.com",
		"[::1]:443":                  "::1",
		"":                           "",
		"  SteamCommunity.com:443  ": "steamcommunity.com",
	}
	for in, want := range cases {
		if got := hostKey(in); got != want {
			t.Errorf("hostKey(%q) = %q，期望 %q", in, got, want)
		}
	}
}

func TestHostTableTopSortsAndLimits(t *testing.T) {
	tab := newHostTable(10)
	tab.get("a.example:443").bytesIn.Add(100)
	tab.get("b.example:443").bytesOut.Add(500)
	tab.get("c.example:443").requests.Add(10)
	top := tab.top(2)
	if len(top) != 2 {
		t.Fatalf("应只返回 2 条，实际 %d: %+v", len(top), top)
	}
	if top[0].Host != "b.example" {
		t.Fatalf("流量最大的主机应排第一: %+v", top)
	}
	if top[1].Host != "a.example" {
		t.Fatalf("流量第二大的主机应排第二: %+v", top)
	}
	if all := tab.top(0); len(all) != 3 {
		t.Fatalf("n<=0 应返回全部，实际 %d", len(all))
	}
}

func TestHostTableEvictsWhenFull(t *testing.T) {
	tab := newHostTable(2)
	a := tab.get("a.example:443")
	a.bytesIn.Add(100)
	b := tab.get("b.example:443")
	b.bytesIn.Add(200)
	c := tab.get("c.example:443")
	c.bytesIn.Add(300)

	top := tab.top(0)
	if len(top) != 2 {
		t.Fatalf("表满后应淘汰旧条目，实际 %d 条: %+v", len(top), top)
	}
	seen := map[string]bool{}
	for _, h := range top {
		seen[h.Host] = true
	}
	if seen["a.example"] {
		t.Fatalf("流量最小的 a.example 应被淘汰: %+v", top)
	}
	if !seen["b.example"] || !seen["c.example"] {
		t.Fatalf("b/c 应保留: %+v", top)
	}
}

func TestHostTableGetSameCounter(t *testing.T) {
	tab := newHostTable(10)
	first := tab.get("example.com:443")
	first.requests.Add(1)
	second := tab.get("example.com:8443")
	if first != second {
		t.Fatal("同一主机的不同端口应复用同一个计数器")
	}
	if top := tab.top(1); len(top) != 1 || top[0].Requests != 1 || top[0].Host != "example.com" {
		t.Fatalf("按主机聚合结果异常: %+v", top)
	}
}
