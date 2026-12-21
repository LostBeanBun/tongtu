package tray

import (
	"strings"
	"testing"
	"tongtu/internal/app"
	"tongtu/internal/proxy"
)

func TestTooltipText(t *testing.T) {
	running := app.Status{
		Running:     true,
		SystemProxy: true,
		MITM:        true,
		Proxy:       proxy.Snapshot{BytesIn: 1572864, BytesOut: 348160},
	}
	got := tooltipText(running)
	for _, want := range []string{
		"通途",
		"运行中",
		"系统代理✓",
		"反代✓",
		"↓1.5M",
		"↑340K",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("提示里缺少 %q: %s", want, got)
		}
	}
	if strings.Contains(got, "\n") {
		t.Errorf("托盘提示必须是单行（多行会被系统截断）: %q", got)
	}
	stopped := tooltipText(app.Status{})
	if !strings.Contains(stopped, "已停止") {
		t.Errorf("未运行时应写「已停止」: %s", stopped)
	}
	for _, want := range []string{"系统代理✗", "反代✗"} {
		if !strings.Contains(stopped, want) {
			t.Errorf("未运行时 %q 也要如实标出: %s", want, stopped)
		}
	}
}

func TestTooltipTextPaused(t *testing.T) {
	got := tooltipText(app.Status{Running: true, Paused: true})
	if !strings.Contains(got, "已暂停") {
		t.Errorf("暂停中应写「已暂停」: %s", got)
	}
	if strings.Contains(got, "运行中") {
		t.Errorf("暂停中不该同时写「运行中」: %s", got)
	}
}

type fakeAlert struct {
	notified []string
	asked    int
	answer   bool
}

func (f *fakeAlert) Notify(title, msg string) { f.notified = append(f.notified, title+"|"+msg) }
func (f *fakeAlert) Confirm(title, msg string) bool {
	f.asked++
	return f.answer
}

func TestHostAlertDrivesTrayDialogs(t *testing.T) {
	old := getHostAlert()
	t.Cleanup(func() { SetHostAlert(old) })

	f := &fakeAlert{}
	SetHostAlert(f)
	if ok, err := EnsureCert(t.TempDir()); err != nil || ok {
		t.Fatalf("用户取消时不应安装证书：ok=%v err=%v", ok, err)
	}
	if f.asked != 1 {
		t.Errorf("应询问一次是否安装证书，实际 %d 次", f.asked)
	}

	notifyError("通途", "测试错误")
	if len(f.notified) != 1 || !strings.Contains(f.notified[0], "测试错误") {
		t.Errorf("错误提示应交给宿主界面：%v", f.notified)
	}
}

func TestShouldBindSecondaryTap(t *testing.T) {
	if !shouldBindSecondaryTap("windows") {
		t.Error("windows 应绑定右键点击与左键一致")
	}
	if !shouldBindSecondaryTap("darwin") {
		t.Error("darwin 应绑定右键点击与左键一致")
	}
	if shouldBindSecondaryTap("linux") {
		t.Error("linux 不应绑定右键点击覆盖菜单")
	}
}
