package selfcheck

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"tongtu/internal/rules"
	"unicode/utf8"
)

func TestVerdictWord(t *testing.T) {
	cases := map[Verdict]string{VerdictOK: "可用", VerdictDirectOnly: "仅直连", VerdictFail: "不通"}
	for v, want := range cases {
		if got := v.Word(); got != want {
			t.Errorf("Verdict(%d).Word() = %q，期望 %q", v, got, want)
		}
	}
}

func TestSummaryCounts(t *testing.T) {
	rows := []Row{
		{Host: "a", Verdict: VerdictOK, ProxyTested: true},
		{Host: "b", Verdict: VerdictOK, ProxyTested: true},
		{Host: "c", Verdict: VerdictDirectOnly, ProxyTested: true},
		{Host: "d", Verdict: VerdictFail, ProxyTested: true},
	}
	got := Summary(rows)
	for _, want := range []string{"4 个域名", "2 可用", "1 仅直连", "1 不通"} {
		if !strings.Contains(got, want) {
			t.Errorf("Summary() = %q，缺少 %q", got, want)
		}
	}
}

func TestSummaryNotesProxyDown(t *testing.T) {
	rows := []Row{
		{Host: "a", Verdict: VerdictOK, DNSOK: true},
		{Host: "b", Verdict: VerdictOK, DNSOK: true},
	}
	got := Summary(rows)
	if !strings.Contains(got, "本地代理未运行") {
		t.Errorf("本地代理没跑时摘要要说清楚，实际 %q", got)
	}
	if strings.Contains(got, "仅直连") || strings.Contains(got, "不通") {
		t.Errorf("没有这两类结果时不该出现它们的计数，实际 %q", got)
	}
}

func TestSummaryNotesResolveFailure(t *testing.T) {
	rows := []Row{
		{Host: "nope1.example", Verdict: VerdictFail, DNSOK: false},
		{Host: "nope2.example", Verdict: VerdictFail, DNSOK: false},
	}
	got := Summary(rows)
	if !strings.Contains(got, "解析失败") {
		t.Errorf("解析全失败时摘要要说明是解析问题，实际 %q", got)
	}
	if strings.Contains(got, "本地代理未运行") {
		t.Errorf("解析失败不该归咎于本地代理，实际 %q", got)
	}
}

func TestSummaryEmpty(t *testing.T) {
	if got := Summary(nil); !strings.Contains(got, "没有") {
		t.Errorf("空结果要有明确说法，实际 %q", got)
	}
}

func TestRowDescribe(t *testing.T) {
	r := Row{
		Host: "steamcommunity.com", IP: "104.89.103.51 +1", DNSMs: 42, DNSOK: true,
		TCP: "38ms", TCPOK: true,
		Direct: "失败: 超时", Proxy: "HTTP 200", ProxyOK: true, ProxyTested: true,
		MITM: "✓", Verdict: VerdictOK,
	}
	got := r.Describe()
	for _, want := range []string{"解析 104.89.103.51 +1（42ms）", "TCP 38ms", "直连 失败: 超时", "经代理 HTTP 200", "反代 ✓"} {
		if !strings.Contains(got, want) {
			t.Errorf("Describe() = %q，缺少 %q", got, want)
		}
	}
}

func TestRowDescribeDNSFailure(t *testing.T) {
	r := Row{Host: "raw.githubusercontent.com", Direct: "未测（解析失败）", Verdict: VerdictFail}
	got := r.Describe()
	if !strings.Contains(got, "解析失败") {
		t.Errorf("解析失败要说清楚，实际 %q", got)
	}
	if strings.Contains(got, "TCP") {
		t.Errorf("没解析出 IP 时不该假装测过 TCP，实际 %q", got)
	}
	if strings.Contains(got, "反代") {
		t.Errorf("反代状态为「未启用」时不必出现在描述里，实际 %q", got)
	}
}

func TestMitmMark(t *testing.T) {
	m := rules.NewMatcher([]string{"*.steamcommunity.com", "github.com"})
	if got := mitmMark(false, m, "github.com"); got != "未启用" {
		t.Errorf("未启用反代时应显示未启用，实际 %q", got)
	}
	if got := mitmMark(true, m, "store.steamcommunity.com"); got != "✓" {
		t.Errorf("命中通配应显示 ✓，实际 %q", got)
	}
	if got := mitmMark(true, m, "store.steampowered.com"); got != "–" {
		t.Errorf("未命中应显示 –，实际 %q", got)
	}
}

func TestRunStopsOnCancelledContext(t *testing.T) {
	p := &Prober{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if rows := p.Run(ctx, DefaultHosts); len(rows) != 0 {
		t.Errorf("ctx 已取消时不该继续体检，实际 %d 行", len(rows))
	}
}

func TestRunProbesKeepsOrderAndBoundsWorkers(t *testing.T) {
	hosts := []string{"a", "b", "c", "d", "e", "f"}
	var active, peak atomic.Int32
	probe := func(_ context.Context, host string) Row {
		n := active.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond)
		active.Add(-1)
		return Row{Host: host, Verdict: VerdictOK}
	}
	rows := runProbes(context.Background(), hosts, 3, probe)
	if len(rows) != len(hosts) {
		t.Fatalf("返回 %d 行，期望 %d 行", len(rows), len(hosts))
	}
	for i, r := range rows {
		if r.Host != hosts[i] {
			t.Errorf("第 %d 行是 %q，期望 %q（顺序必须与输入一致）", i, r.Host, hosts[i])
		}
	}
	if got := peak.Load(); got > 3 {
		t.Errorf("并发数达到 %d，超过上限 3", got)
	} else if got < 2 {
		t.Errorf("并发数只有 %d，应该确实并行执行", got)
	}
}

func TestRunProbesStopsSchedulingAfterCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var started atomic.Int32
	probe := func(_ context.Context, host string) Row {
		if started.Add(1) == 1 {
			cancel()
		}
		return Row{Host: host, Verdict: VerdictOK}
	}
	rows := runProbes(ctx, []string{"a", "b", "c", "d"}, 1, probe)
	if len(rows) != 1 {
		t.Fatalf("取消后应只返回已完成的行，实际 %d 行: %+v", len(rows), rows)
	}
}

func TestRunProbesEmpty(t *testing.T) {
	if rows := runProbes(context.Background(), nil, 4, func(context.Context, string) Row {
		t.Fatal("空输入不应调用 probe")
		return Row{}
	}); rows != nil {
		t.Errorf("空输入应返回 nil，实际 %+v", rows)
	}
}

func TestShortErrPreservesValidUTF8(t *testing.T) {
	long := errors.New(strings.Repeat("中文错误信息", 20))
	got := shortErr(long)
	if !utf8.ValidString(got) {
		t.Fatalf("shortErr 截断破坏了 UTF-8 编码: %q", got)
	}
	if len([]rune(got)) != 49 { // 48 runes + '…'
		t.Fatalf("期望 49 个字符（含省略号），实际 %d: %q", len([]rune(got)), got)
	}
}
