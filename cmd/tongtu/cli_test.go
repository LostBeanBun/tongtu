package main

import (
	"bytes"
	"errors"
	"github.com/spf13/cobra"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"tongtu/internal/app"
	"tongtu/internal/autostart"
	"tongtu/internal/config"
)

type errorWriter struct{}

func (errorWriter) Write([]byte) (int, error) { return 0, errors.New("句柄无效") }

func TestLogFanoutSkipsFailedWriter(t *testing.T) {
	var window, file bytes.Buffer
	f := logFanout{errorWriter{}, &window, &file}
	n, err := f.Write([]byte("hello"))
	if err != nil || n != 5 {
		t.Fatalf("Write = (%d, %v)，期望 (5, nil)：单个目的地失败不应影响整体", n, err)
	}
	if window.String() != "hello" || file.String() != "hello" {
		t.Errorf("前一个目的地写失败不应连累后面的：window=%q file=%q", window.String(), file.String())
	}
}

func TestMousetrapDisabled(t *testing.T) {
	if cobra.MousetrapHelpText != "" {
		t.Fatalf("必须关闭 cobra mousetrap，当前值 = %q", cobra.MousetrapHelpText)
	}
}

func TestNoArgsDefaultsToStart(t *testing.T) {
	check(t, !(rootCmd.RunE == nil), "根命令应设置 RunE（无参数即 start）")
	check(t, !(startCmd.RunE == nil), "start 子命令应有 RunE")
	check(t, !(rootCmd.Args == nil), "根命令应校验参数（Args 不为 nil）")
}

func TestStartFlags(t *testing.T) {
	for _, name := range []string{"no-tray", "no-sysproxy", "no-mitm", "hidden"} {
		f := rootCmd.PersistentFlags().Lookup(name)
		if f == nil {
			t.Errorf("缺少启动开关 --%s", name)
			continue
		}
		if startCmd.Flags().Lookup(name) == nil && startCmd.InheritedFlags().Lookup(name) == nil {
			t.Errorf("start 子命令继承不到 --%s", name)
		}
	}
}

func TestStatusWord(t *testing.T) {
	cases := []struct {
		name string
		st   app.Status
		want string
	}{
		{"停止", app.Status{}, "已停止"},
		{"运行", app.Status{Running: true, UptimeSec: 90}, "运行中 (1 分 30 秒)"},
		{"暂停", app.Status{Running: true, Paused: true, UptimeSec: 3660}, "已暂停 (1 时 1 分，可恢复"},
	}
	for _, c := range cases {
		got := statusWord(&c.st)
		if !strings.HasPrefix(got, c.want) {
			t.Errorf("%s：状态词 %q，期望以 %q 开头", c.name, got, c.want)
		}
	}
	if got := statusWord(&app.Status{Running: true, Paused: true}); !strings.Contains(got, "可恢复") {
		t.Errorf("暂停时应说明怎么恢复：%q", got)
	}
}

func TestVersionMatchesVERSIONFile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "VERSION"))
	if err != nil {
		t.Skipf("读不到 VERSION 文件（%v），跳过（只在本仓库内有效）", err)
	}
	want := strings.TrimSpace(string(raw))
	check(t, !(want == ""), "VERSION 文件是空的")
	if want != Version {
		t.Errorf("版本号漂移：VERSION=%q，root.go 默认值=%q（改版本请用 .\\bump.ps1）", want, Version)
	}
}

func TestVersionIsSemver(t *testing.T) {
	if !regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(Version) {
		t.Errorf("版本号必须是 x.y.z 形式（当前 %q）", Version)
	}
}

func TestRotatingLogRotatesOnLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tongtu.log")
	w, err := newRotatingLog(path, 100, 2)
	must(t, err)
	defer w.Close()
	chunk := strings.Repeat("a", 60)
	for i := 0; i < 4; i++ {
		if _, err := w.Write([]byte(chunk + "\n")); err != nil {
			t.Fatalf("第 %d 次写入失败: %v", i, err)
		}
	}
	cur := readFileString(t, path)
	if len(cur) > 100 {
		t.Errorf("当前日志文件不该超过上限：%d 字节", len(cur))
	}
	if !strings.Contains(cur, chunk) {
		t.Errorf("最后一次写入应在当前文件里，实际 %q", cur)
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Errorf("轮转后应存在 .1 备份: %v", err)
	}
	for _, n := range []int{2, 3, 4} {
		if _, err := os.Stat(backupName(path, n)); err == nil {
			if n > 2 {
				t.Errorf("%d 份超出保留上限，不该存在 %s", n, backupName(path, n))
			}
		}
	}
}

func TestRotatingLogReopensFullFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tongtu.log")
	must(t, os.WriteFile(path, []byte(strings.Repeat("x", 200)), 0o644))
	w, err := newRotatingLog(path, 100, 1)
	must(t, err)
	defer w.Close()
	if _, err := w.Write([]byte("新的一行\n")); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if got := readFileString(t, path); got != "新的一行\n" {
		t.Errorf("写满的旧文件应被挪走，实际内容 %q", got)
	}
	if _, err := os.Stat(path + ".1"); err != nil {
		t.Errorf("旧内容应保留为 .1: %v", err)
	}
}

func TestRotatingLogKeepsWritingWithoutBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tongtu.log")
	w, err := newRotatingLog(path, 10, 0)
	must(t, err)
	defer w.Close()
	for i := 0; i < 5; i++ {
		if _, err := w.Write([]byte("0123456789\n")); err != nil {
			t.Fatalf("写入失败: %v", err)
		}
	}
	if got := readFileString(t, path); !strings.Contains(got, "0123456789") {
		t.Errorf("轮转后仍要能写入，实际 %q", got)
	}
	if _, err := os.Stat(path + ".1"); err == nil {
		t.Error("keep=0 时不该产生备份文件")
	}
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	must(t, err)
	return string(b)
}

type fakeRunOnce struct {
	cur     string
	writes  int
	clears  int
	failSet bool
}

func (f *fakeRunOnce) install(t *testing.T) {
	t.Helper()
	oldGet, oldSet, oldClear := runOnceGet, runOnceSet, runOnceClear
	ra := runOnceArmed.Load()
	runOnceGet = func() (string, error) { return f.cur, nil }
	runOnceSet = func(v string) error {
		if f.failSet {
			return errors.New("注册表写入被拒绝")
		}
		f.cur = v
		f.writes++
		return nil
	}
	runOnceClear = func() error {
		f.cur = ""
		f.clears++
		return nil
	}
	t.Cleanup(func() {
		runOnceGet, runOnceSet, runOnceClear = oldGet, oldSet, oldClear
		runOnceArmed.Store(ra)
	})
}

func TestArmRunOnceIdempotent(t *testing.T) {
	f := &fakeRunOnce{}
	f.install(t)
	self, err := os.Executable()
	if err != nil {
		t.Skipf("拿不到自身可执行文件: %v", err)
	}
	want := autostart.RecoverCommand(self)
	armRunOnce(nil)
	if f.cur != want {
		t.Fatalf("登记后 = %q，期望 %q", f.cur, want)
	}
	if f.writes != 1 {
		t.Fatalf("首次登记应写入 1 次，实际 %d", f.writes)
	}
	if !runOnceArmed.Load() {
		t.Error("登记成功后应标记为已武装")
	}
	armRunOnce(nil)
	if f.writes != 1 {
		t.Errorf("值没变时不应重复写入，实际写入 %d 次", f.writes)
	}
	f.cur = ""
	armRunOnce(nil)
	if f.cur != want || f.writes != 2 {
		t.Errorf("被系统清掉后应补写，cur=%q 写入=%d", f.cur, f.writes)
	}
}

func TestDisarmRunOnceIdempotent(t *testing.T) {
	f := &fakeRunOnce{}
	f.install(t)
	disarmRunOnce(nil)
	if f.clears != 0 {
		t.Errorf("没有登记时不应调用清除，实际 %d 次", f.clears)
	}
	armRunOnce(nil)
	disarmRunOnce(nil)
	if f.cur != "" || f.clears != 1 {
		t.Errorf("撤销后 cur=%q 清除=%d，期望空且 1 次", f.cur, f.clears)
	}
	if runOnceArmed.Load() {
		t.Error("撤销后不应再标记为已武装")
	}
	disarmRunOnce(nil)
	if f.clears != 1 {
		t.Errorf("重复撤销不应再写注册表，实际 %d 次", f.clears)
	}
}

func TestArmRunOnceFailureIsHarmless(t *testing.T) {
	f := &fakeRunOnce{failSet: true}
	f.install(t)
	armRunOnce(nil)
	if runOnceArmed.Load() {
		t.Error("写入失败时不应标记为已武装（否则日志会谎报已登记）")
	}
}

func TestRecoverCommandHidden(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{recoverSubcommand})
	must(t, err)
	if cmd != recoverCmd {
		t.Fatalf("找到的是 %q，不是 __recover", cmd.Name())
	}
	if !cmd.Hidden {
		t.Error("__recover 必须是隐藏命令（只该由系统登录时调用）")
	}
	check(t, !(cmd.Args == nil), "__recover 应校验参数")
	if err := cmd.Args(cmd, []string{"start"}); err == nil {
		t.Error("__recover 不应接受多余参数")
	}
	if got := autostart.RecoverCommand(`C:\tongtu.exe`); !strings.HasSuffix(got, " "+recoverSubcommand) {
		t.Errorf("RunOnce 命令行 = %q，应以子命令 %s 结尾", got, recoverSubcommand)
	}
}

func TestProbeTargetsPrefersRunningInstance(t *testing.T) {
	cfg := config.Default()
	cfg.Listen = "127.0.0.1:19180" // 配置意图
	cfg.MITM.Enabled = false       // 配置里没开反代
	cfg.Custom.MITMDomains = []string{"my.site.com"}
	st := &app.Status{Listen: "127.0.0.1:29180", MITM: true}
	listen, mitmOn, patterns := probeTargets(cfg, st)
	if listen != "127.0.0.1:29180" {
		t.Errorf("应使用实例回报的实际监听地址，实际 %q（cfg.Listen 只是意图）", listen)
	}
	if !mitmOn {
		t.Error("反代开关应以实例运行态为准（cfg.MITM.Enabled 只是配置意图）")
	}
	if !slices.Contains(patterns, "my.site.com") {
		t.Errorf("域名表应含自定义 mitm_domains，实际 %v", patterns)
	}
	if !slices.Contains(patterns, cfg.MITM.Domains[0]) {
		t.Errorf("域名表应含内置 mitm.domains，实际 %v", patterns)
	}
}

func TestProbeTargetsFallbackToConfig(t *testing.T) {
	cfg := config.Default()
	cfg.Listen = "127.0.0.1:19180"
	cfg.MITM.Enabled = true
	for name, st := range map[string]*app.Status{
		"无实例":    nil,
		"空状态响应":  {},
		"监听地址为空": {MITM: false},
	} {
		listen, mitmOn, _ := probeTargets(cfg, st)
		if listen != cfg.Listen {
			t.Errorf("%s: 应退回 cfg.Listen，实际 %q", name, listen)
		}
		if mitmOn != cfg.MITM.Enabled {
			t.Errorf("%s: 应退回 cfg.MITM.Enabled，实际 %v", name, mitmOn)
		}
	}
}

func TestRunningStatusNilWhenNotTongtu(t *testing.T) {
	cfg := config.Default()
	cfg.Control = "127.0.0.1:1"
	if st := runningStatus(cfg); st != nil {
		t.Errorf("没人监听时应返回 nil，实际 %+v", st)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("我是别的程序"))
	}))
	defer srv.Close()
	cfg.Control = strings.TrimPrefix(srv.URL, "http://")
	if st := runningStatus(cfg); st != nil {
		t.Errorf("非通途 HTTP 服务占用时应返回 nil，实际 %+v", st)
	}
}
