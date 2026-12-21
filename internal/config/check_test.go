package config

import (
	"strings"
	"testing"
)

func TestCheckAcceptsDefault(t *testing.T) {
	if got := Default().Check([]string{"github", "steam"}); len(got) != 0 {
		t.Fatalf("默认配置不应报告问题: %v", got)
	}
}

func TestCheckAcceptsLoopbackControlSpellings(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:19181", "localhost:19181", "[::1]:19181"} {
		cfg := Default()
		cfg.Control = addr
		if got := cfg.Check([]string{"steam", "github"}); len(got) != 0 {
			t.Errorf("control %q 应被接受，实际问题: %v", addr, got)
		}
	}
}

func TestListenWarning(t *testing.T) {
	for _, addr := range []string{"127.0.0.1:19180", "localhost:19180", "[::1]:19180"} {
		cfg := Default()
		cfg.Listen = addr
		if w := cfg.ListenWarning(); w != "" {
			t.Errorf("回环地址 %q 不应告警，实际: %s", addr, w)
		}
	}
	for _, addr := range []string{"0.0.0.0:19180", ":19180", "192.168.1.10:19180", "[::]:19180"} {
		cfg := Default()
		cfg.Listen = addr
		w := cfg.ListenWarning()
		if !strings.Contains(w, "暴露到本机之外") {
			t.Errorf("非回环地址 %q 应告警，实际: %q", addr, w)
		}
		if got := cfg.Check([]string{"steam", "github"}); len(got) != 0 {
			t.Errorf("非回环 listen 只是提醒、不应让检查失败: %v", got)
		}
	}
}

func TestCheckReportsProblems(t *testing.T) {
	cfg := Default()
	cfg.Listen = "127.0.0.1"
	cfg.Control = "0.0.0.0:19181"
	cfg.Services = []string{"steam", "steam", "nope"}
	cfg.DNS.Endpoints = []string{"ftp://doh.example", "https://doh.example/resolve?x=1", "not a url"}
	cfg.DNS.TimeoutSec = 0
	cfg.DNS.CacheMinSec = 0
	cfg.DNS.CacheMaxSec = -1
	cfg.DNS.StaticHosts = map[string][]string{
		"bad.example": {"not-an-ip"},
		"ok.example":  {"1.2.3.4"},
	}
	cfg.MITM.Domains = []string{"https://bad.example"}
	cfg.Log.Level = "verbose"

	got := strings.Join(cfg.Check([]string{"steam", "github"}), "\n")
	for _, want := range []string{
		"listen",
		"control 必须监听回环地址（当前 0.0.0.0）",
		`"steam" 重复`,
		`"nope" 不是内置服务组`,
		`"ftp://doh.example" 的协议应为 https`,
		"不能带查询串或片段",
		"不是完整的 URL",
		"dns.timeout_sec",
		"dns.cache_min_sec",
		"dns.cache_max_sec",
		`log.level "verbose" 无效`,
		"static_hosts[bad.example]",
		"mitm.domains",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("检查结果里缺少 %q，实际:\n%s", want, got)
		}
	}
	if strings.Contains(got, "static_hosts[ok.example]") {
		t.Errorf("合法静态 IP 不应报错:\n%s", got)
	}
}

func TestCheckReportsEmptyEndpointsAndZeroFragmentSize(t *testing.T) {
	cfg := Default()
	cfg.DNS.Endpoints = nil
	cfg.Fragment.Size = 0
	got := strings.Join(cfg.Check([]string{"steam", "github"}), "\n")
	for _, want := range []string{"dns.endpoints 不能为空", "fragment.size 应在 1-512 之间"} {
		if !strings.Contains(got, want) {
			t.Errorf("检查结果缺少 %q，实际:\n%s", want, got)
		}
	}
}
