//go:build windows

package main

import (
	"golang.org/x/sys/windows"
	"testing"
	"time"
)

func TestConsoleCtrlIsClose(t *testing.T) {
	const (
		ctrlCEvent     = 0
		ctrlBreakEvent = 1
	)
	for _, c := range []uint32{ctrlCloseEvent, ctrlLogoffEvent, ctrlShutdownEvent} {
		if !consoleCtrlIsClose(c) {
			t.Fatalf("控制台事件 %d 应触发关闭清理", c)
		}
	}
	for _, c := range []uint32{ctrlCEvent, ctrlBreakEvent, 99} {
		if consoleCtrlIsClose(c) {
			t.Fatalf("控制台事件 %d 不应触发关闭清理", c)
		}
	}
}

func TestWaitProcessExitAccessDeniedKeepsWaiting(t *testing.T) {
	oldOpen, oldAlive, oldInterval := openForWait, aliveForWait, waitPollInterval
	t.Cleanup(func() {
		openForWait, aliveForWait, waitPollInterval = oldOpen, oldAlive, oldInterval
	})
	openForWait = func(int) (windows.Handle, error) { return 0, windows.ERROR_ACCESS_DENIED }
	waitPollInterval = time.Millisecond
	checks := 0
	aliveForWait = func(int) bool { checks++; return checks <= 3 }
	if !waitProcessExit(4242) {
		t.Fatal("打不开句柄但进程活着时应继续等待，不能当成已退出")
	}
	if checks <= 3 {
		t.Errorf("应持续轮询到进程退出，实际只检查了 %d 次", checks)
	}
}

func TestWaitProcessExitGoneImmediately(t *testing.T) {
	oldOpen, oldAlive := openForWait, aliveForWait
	t.Cleanup(func() { openForWait, aliveForWait = oldOpen, oldAlive })
	openForWait = func(int) (windows.Handle, error) { return 0, windows.ERROR_INVALID_PARAMETER }
	aliveForWait = func(int) bool { return false }
	if waitProcessExit(4242) {
		t.Error("确认进程不在时应返回 false（调用方立即还原）")
	}
	if waitProcessExit(0) {
		t.Error("pid<=0 时应返回 false")
	}
}

func TestFlyoutToARGBAndRoundRectPoints(t *testing.T) {
	// Win32 COLORREF 0x00BBGGRR (#0067C0 -> B=0xC0, G=0x67, R=0x00 -> 0x00C06700)
	if got := toARGB(0x00C06700, 0xFF); got != 0xFF0067C0 {
		t.Errorf("toARGB 转换异常: got 0x%08X, want 0xFF0067C0", got)
	}
	pts := roundRectPoints(rectT{Left: 10, Top: 20, Right: 110, Bottom: 60}, 8)
	if pts[0] != pts[len(pts)-1] {
		t.Errorf("圆角路径首尾点未闭合: start=%+v end=%+v", pts[0], pts[len(pts)-1])
	}
	// 半径超过宽高一半时应自动钳位，不能越界
	clamped := roundRectPoints(rectT{Left: 0, Top: 0, Right: 40, Bottom: 20}, 50)
	if clamped[0].X != 10 || clamped[0].Y != 0 {
		t.Errorf("圆角半径钳位异常: start=%+v", clamped[0])
	}
}

func TestFlyoutPaletteContrast(t *testing.T) {
	light := currentFlyoutPalette(false, stateOK)
	dark := currentFlyoutPalette(true, stateOK)
	if light.bg == light.card || dark.bg == dark.card {
		t.Error("Win11 Fluent 卡片底色应与面板底色有区分")
	}
	if dark.switchOffBorder == dark.bg || dark.switchOffThumb == dark.bg {
		t.Error("深色模式下关闭态开关边框与滑块不能与底色相同")
	}
	accDark, _, txtDark := adjustAccentForTheme(0x00402010, true)
	if accDark == 0x00402010 || txtDark == 0 {
		t.Errorf("深色模式过暗强调色应自动提亮: accent=0x%06X text=0x%06X", accDark, txtDark)
	}
}

func TestShouldAttachParentConsole(t *testing.T) {
	for _, args := range [][]string{
		nil,
		{"start"},
		{"--hidden"},
		{"start", "--hidden"},
		{"--config", `C:\tongtu\config.yaml`},
		{"--config", `C:\tongtu\config.yaml`, "start"},
		{"--config", `C:\tongtu\config.yaml`, "--hidden"},
		{"__guard"},
		{"__recover"},
	} {
		if shouldAttachParentConsole(args) {
			t.Errorf("GUI/后台启动参数 %v 不应附加父控制台（避免黑框）", args)
		}
	}
	for _, args := range [][]string{
		{"status"},
		{"version"},
		{"test"},
		{"config", "check"},
		{"--config", `C:\tongtu\config.yaml`, "status"},
		{"stop"},
		{"--help"},
		{"--no-tray"},
	} {
		if !shouldAttachParentConsole(args) {
			t.Errorf("CLI 命令参数 %v 应附加父控制台以输出终端信息", args)
		}
	}
}
