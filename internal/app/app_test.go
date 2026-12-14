package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"tongtu/internal/config"
	"tongtu/internal/resolver"
	"tongtu/internal/rules"
	"tongtu/internal/selfcheck"
	"tongtu/internal/sysproxy"
)

func TestAppLifecycle(t *testing.T) {
	rs, err := rules.Load([]string{"steam", "github"})
	must(t, err)
	cfg := config.Default()
	cfg.Listen = "127.0.0.1:0"
	a := New(Options{Config: cfg, Rules: rs, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	check(t, !a.Status().Running, "创建后不应为运行中")
	must(t, a.Start())
	st := a.Status()
	check(t, st.Running && st.Listen != "" && st.Listen != cfg.Listen && !st.SystemProxy, "启动状态异常: %+v", st)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	must(t, a.Shutdown(ctx))
	check(t, !a.Status().Running, "停止后不应为运行中")
	must(t, a.Shutdown(ctx))
}

func TestStartWarnsOnNonLoopbackListen(t *testing.T) {
	rs, err := rules.Load([]string{"steam"})
	must(t, err)
	var buf lockedBuffer
	cfg := config.Default()
	cfg.Listen = "0.0.0.0:0"
	cfg.SystemProxy, cfg.MITM.Enabled = false, false
	a := New(Options{Config: cfg, Rules: rs, Log: slog.New(slog.NewTextHandler(&buf, nil))})
	must(t, a.Start())
	t.Cleanup(func() { shutdownTestApp(t, a) })
	if !strings.Contains(buf.String(), "暴露到本机之外") {
		t.Errorf("非回环监听应输出安全提醒，实际日志: %s", buf.String())
	}
}

// lockedBuffer 让测试能在服务运行期间安全读取日志（健康检查等后台协程也会写）。
type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestStartTwiceFails(t *testing.T) {
	a, _ := newTestApp(t, nil, false, true)
	check(t, a.Start() != nil, "重复启动应报错")
}

func TestRuntimeTogglesPersist(t *testing.T) {
	a, cfgPath := newTestApp(t, nil, true, true)
	check(t, a.ConfigPath() == cfgPath, "ConfigPath 应为 %q，实际 %q", cfgPath, a.ConfigPath())
	must(t, a.SetServices([]string{"steam"}))
	check(t, len(a.Status().Services) == 1 && a.Status().Services[0] == "steam", "服务组未更新")
	check(t, a.SetServices(nil) != nil, "空服务列表应被拒绝")
	must(t, a.SetMITM(false))
	must(t, a.SetMode(false))
	saved, err := config.Load(cfgPath)
	must(t, err)
	check(t, len(saved.Services) == 1 && saved.Services[0] == "steam" && !saved.SystemProxy && !saved.MITM.Enabled, "持久化状态异常: %+v", saved)
}

func TestOneShotFlagsNotPersisted(t *testing.T) {
	rs, err := rules.Load([]string{"steam"})
	must(t, err)
	cfg := config.Default()
	cfg.SystemProxy, cfg.Listen = true, "127.0.0.1:0"
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	a := New(Options{Config: cfg, Rules: rs, ConfigPath: cfgPath, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	must(t, a.Start())
	t.Cleanup(func() { shutdownTestApp(t, a) })
	must(t, a.SetServices([]string{"steam"}))
	saved, err := config.Load(cfgPath)
	must(t, err)
	check(t, saved.SystemProxy, "一次性标志被误写入配置")
}

func TestSaveConfigPreservesDiskEdits(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	start := config.Default()
	start.Listen, start.SystemProxy = "127.0.0.1:0", true
	must(t, config.Save(cfgPath, start))
	rs, err := rules.Load([]string{"steam"})
	must(t, err)
	cfg := config.Default()
	cfg.Listen, cfg.SystemProxy = "127.0.0.1:0", true
	a := New(Options{Config: cfg, Rules: rs, ConfigPath: cfgPath, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	must(t, a.Start())
	t.Cleanup(func() { shutdownTestApp(t, a) })
	edited, err := config.Load(cfgPath)
	must(t, err)
	edited.Listen = "127.0.0.1:29999"
	edited.DNS.Endpoints = []string{"https://user-edited.example/resolve"}
	must(t, config.Save(cfgPath, edited))
	must(t, a.SetServices([]string{"github"}))
	saved, err := config.Load(cfgPath)
	must(t, err)
	check(t, saved.Listen == "127.0.0.1:29999", "监听地址被回滚: %q", saved.Listen)
	check(t, len(saved.DNS.Endpoints) == 1 && saved.DNS.Endpoints[0] == "https://user-edited.example/resolve", "DNS 端点被回滚")
	check(t, len(saved.Services) == 1 && saved.Services[0] == "github" && saved.SystemProxy, "服务组或代理意图异常")
}

func TestCustomPatternsInjected(t *testing.T) {
	cfg := config.Default()
	cfg.Custom = config.CustomConfig{Domains: []string{"my.site.com", "*.example.com"}}
	a, _ := newTestApp(t, cfg, false, true)
	check(t, a.rs.Match("my.site.com") && a.rs.Match("a.example.com"), "自定义域名未并入匹配集合")
}

func TestReloadRules(t *testing.T) {
	a, _ := newTestApp(t, nil, true, true)
	next := config.Default()
	next.SystemProxy, next.MITM.Enabled = false, false
	next.Services = []string{"github"}
	next.Custom = config.CustomConfig{
		Domains:     []string{"my.site.com"},
		MITMDomains: []string{"blocked.site.com"},
	}
	must(t, next.Validate())
	changed, err := a.ReloadRules(next)
	must(t, err)
	check(t, changed, "换了服务组与自定义域名，应报告已变化")
	st := a.Status()
	if len(st.Services) != 1 || st.Services[0] != "github" {
		t.Fatalf("服务组未更新: %v", st.Services)
	}
	check(t, a.rs.Match("blocked.site.com"), "自定义反代域名未并入匹配集合")
	if got := a.cfg.MITMPatterns(); len(got) != len(next.MITMPatterns()) {
		t.Fatalf("反代名单未同步: %v vs %v", got, next.MITMPatterns())
	}
	changed, err = a.ReloadRules(next)
	must(t, err)
	check(t, !changed, "内容没变时不应报告已变化")
	bad := config.Default()
	bad.Services = []string{"nope"}
	if _, err := a.ReloadRules(bad); err == nil {
		t.Fatal("未知服务组应报错")
	}
	if st := a.Status(); len(st.Services) != 1 || st.Services[0] != "github" {
		t.Fatalf("失败的重新加载不该改动现有规则: %v", st.Services)
	}
}

func TestPauseStateBookkeeping(t *testing.T) {
	var empty *pauseState
	check(t, !(empty.active()), "空记录不应算暂停中")
	if !(&pauseState{sys: true}).active() {
		t.Fatal("有一项被暂停就算暂停中")
	}
	a := &App{paused: &pauseState{sys: true, mitm: true}}
	a.unpauseLocked(true, false)
	if !a.paused.active() || a.paused.sys {
		t.Fatalf("应只清掉系统代理这一项: %+v", a.paused)
	}
	a.unpauseLocked(false, true)
	if a.paused != nil {
		t.Fatalf("全部恢复后应清空暂停记录: %+v", a.paused)
	}
}

func TestStopAllWhenNothingOn(t *testing.T) {
	a, _ := newTestApp(t, nil, false, true)
	must(t, a.StopAll())
	check(t, !(a.Paused()), "没有任何接管时不该进入暂停态")
	must(t, a.Resume())
	a.mu.Lock()
	a.paused = &pauseState{mitm: true}
	a.mu.Unlock()
	check(t, a.Status().Paused, "Status 未报告暂停状态")
}

func TestCustomSiteLifecycle(t *testing.T) {
	a, path := newTestApp(t, nil, true, true)
	check(t, len(a.CustomSites()) == 0, "初始不该有自定义站点")
	p, err := a.AddCustomSite("  https://My.Site.com/some/path?q=1  ")
	must(t, err)
	check(t, p == "my.site.com", "应规范化为 my.site.com，实际 %q", p)
	sites := a.CustomSites()
	check(t, len(sites) == 1 && sites[0].Pattern == "my.site.com" && !sites[0].MITM && a.rs.Match("my.site.com"), "添加后状态异常: %+v", sites)
	_, e1 := a.AddCustomSite("my.site.com")
	_, e2 := a.AddCustomSite("my.*.site.com")
	check(t, e1 != nil && e2 != nil, "重复或非法通配应报错")
	must(t, a.SetCustomSiteMITM("my.site.com", true))
	sites = a.CustomSites()
	check(t, len(sites) == 1 && sites[0].MITM, "打开反代后列表不对: %+v", sites)
	cfg, err := config.Load(path)
	must(t, err)
	check(t, containsString(cfg.Custom.Domains, "my.site.com") && containsString(cfg.Custom.MITMDomains, "my.site.com") && rules.MatchPatterns("my.site.com", cfg.MITMPatterns()), "配置未写回: %+v", cfg.Custom)
	must(t, a.SetCustomSiteMITM("my.site.com", false))
	cfg, _ = config.Load(path)
	check(t, containsString(cfg.Custom.Domains, "my.site.com") && !containsString(cfg.Custom.MITMDomains, "my.site.com"), "关闭反代后的配置不对: %+v", cfg.Custom)
	must(t, a.RemoveCustomSite("my.site.com"))
	check(t, len(a.CustomSites()) == 0 && !a.rs.Match("my.site.com"), "删除后应为空")
	cfg, _ = config.Load(path)
	check(t, !containsString(cfg.Custom.Domains, "my.site.com") && !containsString(cfg.Custom.MITMDomains, "my.site.com"), "删除未写回配置: %+v", cfg.Custom)
	check(t, a.RemoveCustomSite("my.site.com") != nil, "删除不存在的站点应报错")
}

func TestCustomSitesMergesMITMOnly(t *testing.T) {
	got := customSitesOf(config.CustomConfig{Domains: []string{"a.com", "b.com"}, MITMDomains: []string{"b.com", "c.com"}})
	want := []CustomSite{{Pattern: "a.com"}, {Pattern: "b.com", MITM: true}, {Pattern: "c.com", MITM: true}}
	check(t, len(got) == len(want), "合并后应有 %d 项，实际 %+v", len(want), got)
	for i := range want {
		check(t, got[i] == want[i], "第 %d 项应为 %+v，实际 %+v", i, want[i], got[i])
	}
}

func stubPauseExpire(t *testing.T) func() int32 {
	t.Helper()
	var n int32
	restore := setPauseHooks(func(*App) error {
		atomic.AddInt32(&n, 1)
		return nil
	}, autoResumeRetryDuration())
	t.Cleanup(restore)
	return func() int32 { return atomic.LoadInt32(&n) }
}

func autoResumeRetryDuration() time.Duration {
	_, d := currentHooks()
	return d
}

func markPaused(a *App) {
	a.mu.Lock()
	a.paused = &pauseState{mitm: true}
	a.mu.Unlock()
}

func TestPauseForAutoResumes(t *testing.T) {
	a, _ := newTestApp(t, nil, false, true)
	fired := stubPauseExpire(t)
	markPaused(a)
	must(t, a.PauseFor(40*time.Millisecond))
	st := a.Status()
	check(t, st.Paused, "设定定时暂停后应处于暂停态")
	check(t, !(st.PauseUntil == 0), "状态里应有到期时间")
	if _, ok := a.PauseDeadline(); !ok {
		t.Fatal("PauseDeadline 应报告定时暂停的到期时间")
	}
	waitFor(t, 3*time.Second, func() bool { return fired() == 1 })
}

func TestManualResumeCancelsPauseTimer(t *testing.T) {
	a, _ := newTestApp(t, nil, false, true)
	fired := stubPauseExpire(t)
	markPaused(a)
	must(t, a.PauseFor(60*time.Millisecond))
	a.mu.Lock()
	a.paused = nil
	a.mu.Unlock()
	must(t, a.Resume())
	if _, ok := a.PauseDeadline(); ok {
		t.Fatal("手动恢复后不该再有到期时间")
	}
	time.Sleep(200 * time.Millisecond)
	if n := fired(); n != 0 {
		t.Fatalf("手动恢复后旧定时器仍触发了 %d 次", n)
	}
}

func TestPauseForRepanArmsNewTimer(t *testing.T) {
	a, _ := newTestApp(t, nil, false, true)
	fired := stubPauseExpire(t)
	markPaused(a)
	must(t, a.PauseFor(40*time.Millisecond))
	must(t, a.PauseFor(250*time.Millisecond))
	time.Sleep(120 * time.Millisecond)
	if n := fired(); n != 0 {
		t.Fatalf("第一次的短定时器不该再触发（触发 %d 次）", n)
	}
	waitFor(t, 3*time.Second, func() bool { return fired() == 1 })
	time.Sleep(150 * time.Millisecond)
	if n := fired(); n != 1 {
		t.Fatalf("定时恢复应只发生一次，实际 %d 次", n)
	}
}

func TestPauseForZeroKeepsManualPause(t *testing.T) {
	a, _ := newTestApp(t, nil, false, true)
	fired := stubPauseExpire(t)
	must(t, a.PauseFor(0))
	if _, ok := a.PauseDeadline(); ok {
		t.Fatal("没有指定时长时不该有到期时间")
	}
	check(t, !(a.Status().Paused), "没有任何接管项时暂停是空操作，不该进入暂停态")
	time.Sleep(80 * time.Millisecond)
	if n := fired(); n != 0 {
		t.Fatalf("不该有定时器触发，实际 %d 次", n)
	}
}

func TestAutoResumeRetriesAfterFailure(t *testing.T) {
	a, _ := newTestApp(t, nil, false, true)
	var calls int32
	restore := setPauseHooks(func(*App) error {
		if atomic.AddInt32(&calls, 1) == 1 {
			return errors.New("模拟恢复失败（例如本地 CA 读不出）")
		}
		return nil
	}, 300*time.Millisecond)
	t.Cleanup(restore)
	markPaused(a)
	must(t, a.PauseFor(30*time.Millisecond))
	waitFor(t, 3*time.Second, func() bool { return atomic.LoadInt32(&calls) >= 1 })
	waitFor(t, 3*time.Second, func() bool {
		_, ok := a.PauseDeadline()
		return a.Status().Paused && ok
	})
	waitFor(t, 3*time.Second, func() bool { return atomic.LoadInt32(&calls) >= 2 })
	time.Sleep(500 * time.Millisecond)
	if n := atomic.LoadInt32(&calls); n != 2 {
		t.Fatalf("恢复成功后不应继续重试，实际调用 %d 次", n)
	}
}

func waitFor(t *testing.T, timeout time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("等待条件超时")
}

func TestProbeCanceledContextReturnsRow(t *testing.T) {
	a := &App{cfg: config.Default()}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	row := a.Probe(ctx, "github.com")
	if row.Host != "github.com" {
		t.Errorf("Host = %q，期望 github.com", row.Host)
	}
	if row.Verdict != selfcheck.VerdictFail {
		t.Errorf("取消后应返回「不通」，实际 %v", row.Verdict)
	}
}

type fakeSys struct {
	held         bool
	disableErr   error
	enableErr    error
	disableCalls int
	live         *sysproxy.Values
	liveErr      error
}

func (f *fakeSys) install(t *testing.T) {
	t.Helper()
	oldHeld, oldEnable, oldDisable, oldRetarget, oldLive := sysHeld, sysEnable, sysDisable, sysRetarget, sysLive
	sysHeld = func(string) (bool, error) { return f.held, nil }
	sysLive = func() (*sysproxy.Values, error) { return f.live, f.liveErr }
	sysEnable = func(string) (*sysproxy.Values, error) {
		if f.enableErr != nil {
			return nil, f.enableErr
		}
		f.held = true
		return &sysproxy.Values{}, nil
	}
	sysDisable = func(*sysproxy.Values, string) (sysproxy.Outcome, error) {
		f.disableCalls++
		if f.disableErr != nil {
			return sysproxy.NotHeld, f.disableErr
		}
		f.held = false
		return sysproxy.Restored, nil
	}
	sysRetarget = func(string) (bool, error) { return false, nil }
	t.Cleanup(func() {
		sysHeld, sysEnable, sysDisable, sysRetarget, sysLive = oldHeld, oldEnable, oldDisable, oldRetarget, oldLive
	})
}

func markHeldForTest(a *App) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sysOn = true
	a.sysSaved = &sysproxy.Values{}
}

func TestSetModeDisableFailureKeepsHeld(t *testing.T) {
	fake := &fakeSys{held: true, disableErr: errors.New("写注册表失败")}
	fake.install(t)
	a, _ := newTestApp(t, nil, true, true)
	markHeldForTest(a)
	if err := a.SetMode(false); err == nil {
		t.Fatal("还原失败必须把错误返回给调用方，不能静默报成功")
	}
	if fake.disableCalls != 1 {
		t.Fatalf("应恰好调用一次 Disable，实际 %d 次", fake.disableCalls)
	}
	st := a.Status()
	check(t, st.SystemProxy, "还原失败时注册表仍指向通途，Status 不能报「已关闭」（界面会撒谎）")
	if st.ProxyNote != "" {
		t.Errorf("仍持有不该带「被接管」之类的原因备注: %q", st.ProxyNote)
	}
	a.mu.Lock()
	savedKept := a.sysSaved != nil
	a.mu.Unlock()
	check(t, savedKept, "还原失败时原值不能清空：清了就再也还原不回去（下一次 Enable 会把自己的地址当原值）")
}

func TestStopAllDisableFailureKeepsHeld(t *testing.T) {
	fake := &fakeSys{held: true, disableErr: errors.New("写注册表失败")}
	fake.install(t)
	a, _ := newTestApp(t, nil, true, true)
	markHeldForTest(a)
	if err := a.StopAll(); err == nil {
		t.Fatal("还原失败必须返回错误")
	}
	check(t, a.Status().SystemProxy, "还原失败时仍持有，不能报成已关闭")
	check(t, !a.Paused(), "系统代理没暂停成功，不该记成「已暂停」（否则恢复流程会误判）")
}

func TestStopAllDisableSuccessPauses(t *testing.T) {
	fake := &fakeSys{held: true}
	fake.install(t)
	a, _ := newTestApp(t, nil, true, true)
	markHeldForTest(a)
	must(t, a.StopAll())
	check(t, a.Paused(), "还原成功应进入暂停态")
	check(t, !(a.Status().SystemProxy), "还原成功后不应再报持有")
	a.mu.Lock()
	sysOn := a.sysOn
	a.mu.Unlock()
	check(t, !(sysOn), "还原成功后 sysOn 应清掉")
}

func TestStopAllWhilePausedKeepsRecord(t *testing.T) {
	a, _ := newTestApp(t, nil, true, true)
	a.mu.Lock()
	a.paused = &pauseState{sys: true}
	a.mu.Unlock()
	must(t, a.StopAll())
	check(t, a.Paused(), "暂停中再次 StopAll 把暂停记录抹掉了（状态词会从「已暂停」跳回「运行中」）")
	check(t, a.Status().Paused, "Status 应继续报告暂停状态")
}

func TestSetModeRecordsWantProxy(t *testing.T) {
	fake := &fakeSys{} // 接管成功
	fake.install(t)
	a, _ := newTestApp(t, nil, true, true)
	check(t, !(a.Status().WantSystemProxy), "启动时没接管（等价 --no-sysproxy），初始意图应为 false")
	must(t, a.SetMode(true))
	st := a.Status()
	check(t, st.WantSystemProxy, "托盘点了开之后意图应为 true")
	check(t, st.SystemProxy, "假实现接管成功后应报实际持有")
	must(t, a.SetMode(false))
	check(t, !(a.Status().WantSystemProxy), "点了关之后意图应为 false（否则状态条永远「部分生效」）")
}

func TestSetModeWantRecordedOnFailure(t *testing.T) {
	fake := &fakeSys{enableErr: errors.New("写注册表失败")}
	fake.install(t)
	a, _ := newTestApp(t, nil, true, true)
	if err := a.SetMode(true); err == nil {
		t.Fatal("接管失败必须把错误返回给调用方")
	}
	st := a.Status()
	check(t, st.WantSystemProxy, "接管失败也要记录「要开」的意图")
	check(t, !(st.SystemProxy), "接管失败时不能报实际持有")
}

func TestProxyLossNote(t *testing.T) {
	enabled := uint(1)
	disabled := uint(0)
	other := "127.0.0.1:7890"
	cases := []struct {
		name string
		v    *sysproxy.Values
		err  error
		want string
	}{
		{name: "读取失败", err: errors.New("打开注册表失败"), want: "状态读取失败"},
		{name: "代理开着但地址不是我们", v: &sysproxy.Values{ProxyEnable: &enabled, ProxyServer: &other}, want: "已被其他程序接管"},
		{name: "代理被关掉", v: &sysproxy.Values{ProxyEnable: &disabled}, want: "已被关闭"},
		{name: "代理值整个不存在", v: &sysproxy.Values{}, want: "已被关闭"},
		{name: "nil 值", v: nil, want: "已被关闭"},
	}
	for _, c := range cases {
		if got := proxyLossNote(c.v, c.err); got != c.want {
			t.Errorf("%s: 应报 %q，实际 %q", c.name, c.want, got)
		}
	}
}

func TestStatusProxyNoteAttribution(t *testing.T) {
	enabled := uint(1)
	disabled := uint(0)
	other := "127.0.0.1:7890"
	cases := []struct {
		name  string
		live  *sysproxy.Values
		liveE error
		want  string
	}{
		{name: "被别的程序顶掉", live: &sysproxy.Values{ProxyEnable: &enabled, ProxyServer: &other}, want: "已被其他程序接管"},
		{name: "代理被关掉", live: &sysproxy.Values{ProxyEnable: &disabled}, want: "已被关闭"},
		{name: "读取失败", liveE: errors.New("打开注册表失败"), want: "状态读取失败"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := &fakeSys{held: false, live: c.live, liveErr: c.liveE}
			fake.install(t)
			a, _ := newTestApp(t, nil, true, true)
			markHeldForTest(a) // sysOn=true：接管过
			st := a.Status()
			check(t, !(st.SystemProxy), "没持有住时不能报实际生效")
			if st.ProxyNote != c.want {
				t.Errorf("ProxyNote 应为 %q，实际 %q", c.want, st.ProxyNote)
			}
		})
	}
}

func TestHealthSystemProxyNoteAttribution(t *testing.T) {
	enabled := uint(1)
	disabled := uint(0)
	other := "127.0.0.1:7890"
	cases := []struct {
		name string
		live *sysproxy.Values
		want string
	}{
		{name: "被别的程序顶掉", live: &sysproxy.Values{ProxyEnable: &enabled, ProxyServer: &other}, want: "系统代理已被其他程序接管"},
		{name: "代理被关掉", live: &sysproxy.Values{ProxyEnable: &disabled}, want: "系统代理已被关闭"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := &fakeSys{held: false, live: c.live}
			fake.install(t)
			a, _ := newTestApp(t, nil, true, true)
			markHeldForTest(a)
			a.mu.Lock()
			issues := a.healthIssuesLocked()
			a.mu.Unlock()
			for _, iss := range issues {
				if iss.kind == issueSystemProxy {
					if iss.reason != c.want {
						t.Errorf("降级原因应为 %q，实际 %q", c.want, iss.reason)
					}
					return
				}
			}
			t.Fatalf("应报出 issueSystemProxy，实际 %+v", issues)
		})
	}
}

func TestHealthStoppedAndPaused(t *testing.T) {
	a, _ := newTestApp(t, nil, false, false)
	if h := a.CheckHealth(); h.State != HealthStopped {
		t.Fatalf("未启动时健康度应为 stopped，实际 %q", h.State)
	}
	must(t, a.Start())
	if h := a.CheckHealth(); h.State != HealthOK {
		t.Fatalf("启动后健康度应为 ok，实际 %q（%s）", h.State, h.Reason)
	}
	a.mu.Lock()
	a.paused = &pauseState{mitm: true}
	a.mu.Unlock()
	if h := a.CheckHealth(); h.State != HealthPaused {
		t.Fatalf("暂停时健康度应为 paused，实际 %q", h.State)
	}
}

func TestCheckHealthRestartsDeadProxy(t *testing.T) {
	a, _ := newTestApp(t, nil, false, false)
	must(t, a.Start())
	a.mu.Lock()
	srv := a.srv
	a.mu.Unlock()
	check(t, !(srv == nil), "启动后应有代理服务")
	before := a.Status().Health.HealCount
	must(t, srv.Close())
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !addrAlive(a.ProxyAddr()) || a.Status().Health.HealCount > before {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	h := a.CheckHealth()
	if h.HealCount <= before {
		t.Fatalf("健康检查应执行一次自愈: %+v", h)
	}
	if h.State != HealthOK {
		t.Fatalf("自愈后健康度应为 ok，实际 %q（%s）", h.State, h.Reason)
	}
	check(t, addrAlive(a.ProxyAddr()), "自愈后本地代理应重新可连")
	check(t, a.Status().Running, "自愈后服务仍应处于运行中")
}

func TestRecoverNetworkClearsCachesAndDebounces(t *testing.T) {
	var hits atomic.Int64
	doh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"Status": 0, "Answer": []map[string]any{{"name": r.URL.Query().Get("name"), "type": 1, "TTL": 120, "data": "1.2.3.4"}}})
	}))
	t.Cleanup(doh.Close)
	cfg := config.Default()
	cfg.DNS.Endpoints = []string{doh.URL}
	a, _ := newTestApp(t, cfg, false, true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := a.res.Lookup(ctx, "example.com")
	must(t, err)
	_, err = a.res.Lookup(ctx, "example.com")
	must(t, err)
	check(t, hits.Load() == 1, "缓存命中时应只有 1 次 DoH 请求，实际 %d", hits.Load())
	must(t, a.RecoverNetwork("测试换网"))
	check(t, a.Status().Health.RecoverCount == 1, "应记录 1 次网络恢复")
	_, err = a.res.Lookup(ctx, "example.com")
	must(t, err)
	check(t, hits.Load() == 2, "恢复后应重新查询 DoH，实际 %d 次", hits.Load())
	must(t, a.RecoverNetwork("重复事件"))
	check(t, a.Status().Health.RecoverCount == 1, "防抖窗口内不应重复恢复")
	a.mu.Lock()
	a.lastRecover = time.Time{}
	a.mu.Unlock()
	must(t, a.RecoverNetwork("下一轮换网"))
	check(t, a.Status().Health.RecoverCount == 2, "下一轮应再次恢复")
}

func TestRecoverNetworkNoopWhenStopped(t *testing.T) {
	a, _ := newTestApp(t, nil, false, false)
	must(t, a.RecoverNetwork("未启动"))
	check(t, a.Status().Health.RecoverCount == 0, "未启动时不应记录恢复次数")
}

func TestDNSAllFailed(t *testing.T) {
	check(t, !dnsAllFailed(nil), "没有端点时不应算全失败")
	check(t, !dnsAllFailed([]resolver.Health{{Endpoint: "https://dns.example"}}), "从未使用过的端点不应算失败")
	check(t, dnsAllFailed([]resolver.Health{{Endpoint: "a", LastError: "boom"}, {Endpoint: "b", LastError: "boom"}}), "所有端点都有错误时应算全失败")
	check(t, !dnsAllFailed([]resolver.Health{{Endpoint: "a", LastError: "boom"}, {Endpoint: "b"}}), "只要还有一个端点没失败，就不算全失败")
}

func TestFingerprintSnapshots(t *testing.T) {
	base := []ifaceSnapshot{{Name: "Wi-Fi", Flags: net.FlagUp, MTU: 1500, Addrs: []string{"192.168.1.2", "10.0.0.2"}}, {Name: "Ethernet", Flags: net.FlagUp, MTU: 1500, Addrs: []string{"172.16.0.2"}}}
	changed := []ifaceSnapshot{{Name: "Wi-Fi", Flags: net.FlagUp, MTU: 1500, Addrs: []string{"192.168.1.3", "10.0.0.2"}}, {Name: "Ethernet", Flags: net.FlagUp, MTU: 1500, Addrs: []string{"172.16.0.2"}}}
	check(t, fingerprintSnapshots(base) == fingerprintSnapshots([]ifaceSnapshot{base[1], base[0]}), "接口顺序不应影响指纹")
	check(t, fingerprintSnapshots(base) != "" && fingerprintSnapshots(nil) != "", "指纹不应为空")
	check(t, fingerprintSnapshots(base) != fingerprintSnapshots(changed), "地址变化应改变指纹")
}

func TestShouldRecover(t *testing.T) {
	for _, tc := range []struct {
		prev, next string
		want       bool
	}{{"", "abc", true}, {"abc", "def", true}, {"abc", "abc", false}, {"abc", "", false}, {"", "", false}} {
		check(t, shouldRecover(tc.prev, tc.next) == tc.want, "shouldRecover(%q, %q) 期望 %v", tc.prev, tc.next, tc.want)
	}
}

func TestNetworkFingerprintStable(t *testing.T) {
	first := networkFingerprint()
	if first == "" {
		t.Skip("当前环境拿不到网络接口信息")
	}
	check(t, networkFingerprint() == first, "连续两次指纹不一致")
}

func TestDNSFailureStaysDegraded(t *testing.T) {
	cfg := config.Default()
	cfg.DNS.Endpoints = []string{"http://127.0.0.1:1/dns-query"}
	a, _ := newTestApp(t, cfg, false, false)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	a.mu.Lock()
	a.ln = ln
	a.mu.Unlock()
	t.Cleanup(func() { _ = ln.Close() })
	failDoH := func() {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = a.res.Lookup(ctx, "example.com")
		check(t, dnsAllFailed(a.res.Health()), "前置条件：端点应记上 LastError")
	}
	failDoH()
	h1 := a.CheckHealth()
	check(t, h1.State == HealthDegraded && strings.Contains(h1.Reason, "所有 DoH 端点均失败") && h1.HealCount == 1, "首次降级状态异常: %+v", h1)
	failDoH()
	a.mu.Lock()
	a.lastDNSReset = time.Now()
	healBefore := a.health.HealCount
	a.mu.Unlock()
	h2 := a.CheckHealth()
	check(t, h2.State == HealthDegraded && strings.Contains(h2.Reason, "所有 DoH 端点均失败") && h2.HealCount == healBefore, "冷却期内应保持降级且不重复重置: %+v", h2)
	a.mu.Lock()
	a.lastDNSReset = time.Time{}
	a.mu.Unlock()
	h3 := a.CheckHealth()
	check(t, h3.HealCount == healBefore+1 && h3.State == HealthDegraded && strings.Contains(h3.Reason, "所有 DoH 端点均失败"), "冷却结束后应再次重置并保持降级: %+v", h3)
}

func shutdownTestApp(t *testing.T, a *App) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = a.Shutdown(ctx)
}

func newTestApp(t *testing.T, cfg *config.Config, withPath, autoStart bool) (*App, string) {
	t.Helper()
	rs, err := rules.Load([]string{"steam"})
	must(t, err)
	if cfg == nil {
		cfg = config.Default()
	}
	cfg.Listen = "127.0.0.1:0"
	cfg.SystemProxy, cfg.MITM.Enabled = false, false
	var path string
	if withPath {
		path = filepath.Join(t.TempDir(), "config.yaml")
		must(t, config.Save(path, cfg))
	}
	a := New(Options{Config: cfg, Rules: rs, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), ConfigPath: path})
	if autoStart {
		must(t, a.Start())
	}
	t.Cleanup(func() { shutdownTestApp(t, a) })
	return a, path
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
