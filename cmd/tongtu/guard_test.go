package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"tongtu/internal/config"
)

func TestGuardTokenRoundTrip(t *testing.T) {
	path := guardStatePath()
	old, readErr := os.ReadFile(path)
	defer func() {
		if readErr == nil {
			_ = os.WriteFile(path, old, 0o644)
			return
		}
		_ = os.Remove(path)
	}()
	_ = os.Remove(path)
	token := claimGuard()
	check(t, !(token == ""), "claimGuard 应返回令牌")
	length := len(token)
	if length < 16 {
		t.Errorf("令牌太短，容易撞车: %q", token)
	}
	gi, err := readGuardInfo()
	must(t, err)
	if gi.Token != token || gi.PID != os.Getpid() {
		t.Errorf("令牌文件内容不符: %+v（期望 pid=%d token=%s）", gi, os.Getpid(), token)
	}
	if gi.At.IsZero() {
		t.Error("令牌文件应记录写入时间")
	}
	next := claimGuard()
	if next == token {
		t.Error("每次 claimGuard 都应生成新令牌")
	}
}

func TestGuardStillOurs(t *testing.T) {
	gi := guardInfo{PID: 4242, Token: "abc", At: time.Now()}
	if !guardStillOurs(gi, 4242, "abc") {
		t.Error("同一轮次（pid 与令牌都一致）应当继续守护")
	}
	if guardStillOurs(gi, 4243, "abc") {
		t.Error("pid 变了说明是新实例，旧监护不能动手")
	}
	if guardStillOurs(gi, 4242, "def") {
		t.Error("令牌变了说明是新实例，旧监护不能动手")
	}
}

func TestForeignGuardOwner(t *testing.T) {
	const self = 1234
	alive := func(pid int) bool { return pid == 9001 }
	if pid, ok := foreignGuardOwner(guardInfo{}, self, alive); ok {
		t.Errorf("没有令牌信息时不该认定有别的实例: pid=%d", pid)
	}
	if _, ok := foreignGuardOwner(guardInfo{PID: self}, self, alive); ok {
		t.Error("自己不该被当成别的实例")
	}
	if _, ok := foreignGuardOwner(guardInfo{PID: 9002}, self, alive); ok {
		t.Error("已经退出的实例不该被当成活的")
	}
	pid, ok := foreignGuardOwner(guardInfo{PID: 9001}, self, alive)
	if !ok || pid != 9001 {
		t.Errorf("活着的另一个实例应当被识别出来: pid=%d ok=%v", pid, ok)
	}
}

func TestGuardCommandHidden(t *testing.T) {
	if !guardCmd.Hidden {
		t.Error("__guard 必须是对用户隐藏的子命令")
	}
	if _, err := guardCmd.Flags().GetInt("guard-pid"); err != nil {
		t.Errorf("缺少 --guard-pid: %v", err)
	}
	if _, err := guardCmd.Flags().GetString("guard-token"); err != nil {
		t.Errorf("缺少 --guard-token: %v", err)
	}
	found := false
	for _, c := range rootCmd.Commands() {
		if c == guardCmd {
			found = true
		}
	}
	if !found {
		t.Error("监护子命令应挂在根命令上")
	}
}

func TestGuardLogPathInDataDir(t *testing.T) {
	if dir := config.Dir(); dir == "" {
		t.Skip("当前环境没有数据目录")
	}
	if !strings.HasPrefix(guardLogPath(), config.Dir()) {
		t.Errorf("监护日志应位于数据目录内: %s", guardLogPath())
	}
}

func stashGuardState(t *testing.T) func() {
	t.Helper()
	path := guardStatePath()
	old, err := os.ReadFile(path)
	return func() {
		if err == nil {
			_ = os.WriteFile(path, old, 0o644)
			return
		}
		_ = os.Remove(path)
	}
}

func writeGuardState(t *testing.T, gi guardInfo) {
	t.Helper()
	data, err := json.Marshal(gi)
	must(t, err)
	must(t, os.WriteFile(guardStatePath(), data, 0o644))
}

func setGuardToken(t *testing.T, token string) func() {
	t.Helper()
	guard.mu.Lock()
	old := guard.token
	guard.token = token
	guard.mu.Unlock()
	return func() {
		guard.mu.Lock()
		guard.token = old
		guard.mu.Unlock()
	}
}

func TestRecycleStaleGuard(t *testing.T) {
	restore := stashGuardState(t)
	defer restore()
	writeGuardState(t, guardInfo{PID: 1 << 30, Token: "stale", At: time.Now()})
	if !recycleStaleGuard() {
		t.Error("主人已退出的陈旧令牌应被回收")
	}
	if _, err := os.Stat(guardStatePath()); !os.IsNotExist(err) {
		t.Error("陈旧令牌文件应被删除")
	}
	if recycleStaleGuard() {
		t.Error("没有令牌文件时不该报告回收成功")
	}
	writeGuardState(t, guardInfo{PID: os.Getpid(), Token: "mine", At: time.Now()})
	if recycleStaleGuard() {
		t.Error("自己的令牌不该被回收")
	}
	if _, err := os.Stat(guardStatePath()); err != nil {
		t.Errorf("自己的令牌文件不该被删除: %v", err)
	}
	writeGuardState(t, guardInfo{PID: os.Getppid(), Token: "alive", At: time.Now()})
	_ = recycleStaleGuard()
	if _, err := os.Stat(guardStatePath()); err != nil {
		t.Errorf("进程仍存活时不该回收: %v", err)
	}
}

func TestReleaseGuardOnlyOwnToken(t *testing.T) {
	restore := stashGuardState(t)
	defer restore()
	restoreToken := setGuardToken(t, "own-token")
	defer restoreToken()
	setGuardToken(t, "own-token")
	writeGuardState(t, guardInfo{PID: os.Getpid(), Token: "own-token", At: time.Now()})
	releaseGuard()
	if _, err := os.Stat(guardStatePath()); !os.IsNotExist(err) {
		t.Error("本轮令牌应在优雅退出时被回收")
	}
	setGuardToken(t, "own-token")
	writeGuardState(t, guardInfo{PID: os.Getpid(), Token: "new-round", At: time.Now()})
	releaseGuard()
	if gi, err := readGuardInfo(); err != nil || gi.Token != "new-round" {
		t.Errorf("不该删掉新实例的令牌: %+v err=%v", gi, err)
	}
	setGuardToken(t, "own-token")
	writeGuardState(t, guardInfo{PID: os.Getpid() + 1, Token: "own-token", At: time.Now()})
	releaseGuard()
	if _, err := os.Stat(guardStatePath()); err != nil {
		t.Errorf("别人的令牌不该被删除: %v", err)
	}
	setGuardToken(t, "")
	_ = os.Remove(guardStatePath())
	releaseGuard()
	if _, err := os.Stat(guardStatePath()); !os.IsNotExist(err) {
		t.Error("没有本轮令牌时不该创建文件")
	}
}

func TestMarkBreakawayFailed(t *testing.T) {
	guard.mu.Lock()
	old := guard.breakawayFailed
	guard.breakawayFailed = false
	guard.mu.Unlock()
	defer func() {
		guard.mu.Lock()
		guard.breakawayFailed = old
		guard.mu.Unlock()
	}()
	check(t, !(guardBreakawayFailed()), "初始状态应为 false")
	guard.markBreakawayFailed()
	if !guardBreakawayFailed() {
		t.Error("标记后应为 true")
	}
}

func TestGuardRow(t *testing.T) {
	if _, ok := guardRow(false); ok {
		t.Error("一切正常时不该出现崩溃防护行（没消息就是好消息）")
	}
	row, ok := guardRow(true)
	check(t, ok, "无法脱离作业对象时应出现崩溃防护行")
	if row.Mark != markWarn {
		t.Errorf("受限应标为警告标记: %v", row.Mark)
	}
	if row.Label != "崩溃防护" {
		t.Errorf("标签不对: %q", row.Label)
	}
	if !strings.Contains(row.Value, "受限") {
		t.Errorf("说明里要写清是「受限」: %q", row.Value)
	}
}

func ensureGuardDir(t *testing.T) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(guardStatePath()), 0o755))
}

func TestFinishGuardCleanupKeepsRunOnceWhileStateHeld(t *testing.T) {
	ensureGuardDir(t)
	restore := stashGuardState(t)
	defer restore()
	writeGuardState(t, guardInfo{PID: 1, Token: "t", At: time.Now()})
	oldActive := stateActive
	stateActive = func() bool { return true }
	t.Cleanup(func() { stateActive = oldActive })
	f := &fakeRunOnce{cur: "recover-cmd"}
	f.install(t)
	finishGuardCleanup()
	if f.clears != 0 || f.cur == "" {
		t.Errorf("系统状态仍被持有，不应撤 RunOnce（cur=%q clears=%d）", f.cur, f.clears)
	}
	if _, err := os.Stat(guardStatePath()); err != nil {
		t.Error("系统状态仍被持有，不应删除 guard.json")
	}
}

func TestFinishGuardCleanupClearsWhenStateGone(t *testing.T) {
	ensureGuardDir(t)
	restore := stashGuardState(t)
	defer restore()
	writeGuardState(t, guardInfo{PID: 1, Token: "t", At: time.Now()})
	oldActive := stateActive
	stateActive = func() bool { return false }
	t.Cleanup(func() { stateActive = oldActive })
	f := &fakeRunOnce{cur: "recover-cmd"}
	f.install(t)
	finishGuardCleanup()
	if f.clears != 1 || f.cur != "" {
		t.Errorf("状态已还原应撤掉 RunOnce（cur=%q clears=%d）", f.cur, f.clears)
	}
	if _, err := os.Stat(guardStatePath()); !os.IsNotExist(err) {
		t.Errorf("状态已还原应回收 guard.json（stat err=%v）", err)
	}
}

func TestShouldDisarmRunOnce(t *testing.T) {
	oldActive := stateActive
	t.Cleanup(func() { stateActive = oldActive })
	stateActive = func() bool { return true }
	if shouldDisarmRunOnce() {
		t.Error("系统里还有待还原状态（另一个实例持有）时不应撤 RunOnce")
	}
	stateActive = func() bool { return false }
	if !shouldDisarmRunOnce() {
		t.Error("没有待还原状态时应允许撤 RunOnce")
	}
}

func TestGuardStartupDecisions(t *testing.T) {
	if shouldClaimGuard(true) {
		t.Error("另一个实例活着时不应占用本轮令牌（会覆盖它的 guard.json）")
	}
	if !shouldClaimGuard(false) {
		t.Error("没有别的实例时应占用本轮令牌")
	}
	restoreToken := setGuardToken(t, "")
	defer restoreToken()
	if !needLateClaim(true, true) {
		t.Error("启动时没占令牌、本轮又接管成功，应补占令牌")
	}
	if needLateClaim(false, true) {
		t.Error("本轮不接管系统代理时不该补占令牌")
	}
	if needLateClaim(true, false) {
		t.Error("本轮没接管成功时不该补占令牌")
	}
	setGuardToken(t, "tok")
	if !guardClaimed() {
		t.Error("已经占过令牌时 guardClaimed 应为真")
	}
	if needLateClaim(true, true) {
		t.Error("已经占过令牌时不应重复占用")
	}
}
