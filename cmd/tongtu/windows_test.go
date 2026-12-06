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
