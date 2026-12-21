//go:build darwin && cgo

package main

// macOS 面板的交互只有「点开关 / 点行」两种，真正容易错的是 id 映射与
// 忙闲串行：这一层不依赖窗口，直接调回调就能验证。

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// waitDarwinIdle 等面板忙闲标志落回空闲：动作在 goroutine 里跑，
// 上一条命令结束后才能安全地发下一条（否则会被忙闲保护吞掉）。
func waitDarwinIdle(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for lw.busy.Load() {
		if time.Now().After(deadline) {
			t.Fatal("面板动作一直没结束")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDarwinToggleRoutesToActions(t *testing.T) {
	old := windowActionsHook
	t.Cleanup(func() { windowActionsHook = old })

	for _, tc := range []struct {
		name   string
		toggle int
		want   string
	}{
		{"系统代理", ttToggleSys, uiIDSys},
		{"无 SNI 反代", ttToggleMITM, uiIDMITM},
		{"Steam", ttToggleSteam, "steam"},
		{"GitHub", ttToggleGitHub, "github"},
	} {
		for _, wantOn := range []bool{true, false} {
			var mu sync.Mutex
			var gotID string
			var gotOn bool
			done := make(chan struct{}, 1)
			record := func(id string, on bool) error {
				mu.Lock()
				gotID, gotOn = id, on
				mu.Unlock()
				done <- struct{}{}
				return nil
			}
			windowActionsHook = func() windowActions {
				return windowActions{
					ToggleMode:    record,
					ToggleService: record,
					Refresh:       func() {},
				}
			}
			darwinDispatchToggle(tc.toggle, wantOn)
			select {
			case <-done:
			case <-time.After(2 * time.Second):
				t.Fatalf("%s（on=%v）：开关没有被处理", tc.name, wantOn)
			}
			mu.Lock()
			id, on := gotID, gotOn
			mu.Unlock()
			if id != tc.want || on != wantOn {
				t.Errorf("%s：应把 (id=%q,on=%v) 交给动作层，实际 (%q,%v)", tc.name, tc.want, wantOn, id, on)
			}
			waitDarwinIdle(t)
		}
	}
}

func TestDarwinMasterPauseResume(t *testing.T) {
	old := windowActionsHook
	t.Cleanup(func() { windowActionsHook = old })

	var mu sync.Mutex
	var calls []string
	done := make(chan struct{}, 2)
	windowActionsHook = func() windowActions {
		return windowActions{
			StopAll: func() error {
				mu.Lock()
				calls = append(calls, "stop")
				mu.Unlock()
				done <- struct{}{}
				return nil
			},
			Resume: func() error {
				mu.Lock()
				calls = append(calls, "resume")
				mu.Unlock()
				done <- struct{}{}
				return nil
			},
			Refresh: func() {},
		}
	}
	darwinDispatchMaster(true) // 总开关关掉 = 暂停
	<-done
	waitDarwinIdle(t)
	darwinDispatchMaster(false) // 总开关打开 = 恢复
	<-done
	waitDarwinIdle(t)

	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 2 || calls[0] != "stop" || calls[1] != "resume" {
		t.Fatalf("总开关应先暂停再恢复，实际 %v", calls)
	}
}

func TestDarwinMITMEnsuresCertFirst(t *testing.T) {
	old := windowActionsHook
	t.Cleanup(func() { windowActionsHook = old })

	for _, tc := range []struct {
		name       string
		certOK     bool
		wantToggle bool
	}{
		{"用户取消安装", false, false},
		{"证书已就绪", true, true},
	} {
		var toggled bool
		var gotID string
		var gotOn bool
		done := make(chan struct{}, 1)
		windowActionsHook = func() windowActions {
			return windowActions{
				EnsureCert: func() (bool, error) { return tc.certOK, nil },
				ToggleMode: func(id string, on bool) error {
					toggled, gotID, gotOn = true, id, on
					return nil
				},
				Refresh: func() {
					select {
					case done <- struct{}{}:
					default:
					}
				},
			}
		}
		lw.mu.Lock()
		lw.lastKey = "cached-before-cancel"
		lw.mu.Unlock()
		darwinDispatchToggle(ttToggleMITM, true)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("%s：开关没有被处理", tc.name)
		}
		if toggled != tc.wantToggle {
			t.Fatalf("%s：ToggleMode 调用 = %v，期望 %v", tc.name, toggled, tc.wantToggle)
		}
		if toggled && (gotID != uiIDMITM || !gotOn) {
			t.Fatalf("%s：应把 (mitm,true) 交给动作层，实际 (%q,%v)", tc.name, gotID, gotOn)
		}
		lw.mu.Lock()
		cached := lw.lastKey
		lw.mu.Unlock()
		if cached != "" {
			t.Fatalf("%s：刷新前应清空 lastKey 避免开关视觉卡死，实际 %q", tc.name, cached)
		}
		waitDarwinIdle(t)
	}
}

func TestDarwinAutostartAction(t *testing.T) {
	old := windowActionsHook
	t.Cleanup(func() { windowActionsHook = old })

	got := make(chan bool, 1)
	windowActionsHook = func() windowActions {
		return windowActions{
			SetAutostart: func(on bool) error {
				got <- on
				return nil
			},
			Refresh: func() {},
		}
	}
	darwinDispatchToggle(ttToggleAuto, true)
	select {
	case on := <-got:
		if !on {
			t.Fatal("开机自启开关应把目标状态 true 交给动作层")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("开机自启开关没有被处理")
	}
	waitDarwinIdle(t)
}

func TestDarwinDetailStaysShort(t *testing.T) {
	st := windowStatus{
		Services:      []string{"steam", "github"},
		ActiveTunnels: 2,
		BytesIn:       1024,
		BytesOut:      2048,
		UptimeSec:     90,
		Detail:        []string{"这一段较长的人话不该出现在面板里"},
	}
	got := statusSummaryLine(st)
	if strings.Contains(got, "这一段") {
		t.Fatalf("面板摘要不该复用 Windows 的长文本: %q", got)
	}
	if !strings.Contains(got, "steam、github") || !strings.Contains(got, "1 分钟") {
		t.Fatalf("面板摘要缺少关键信息: %q", got)
	}
	if len([]rune(got)) > 56 {
		t.Fatalf("面板摘要在 320pt 下会截断: %q", got)
	}
}

func TestDarwinUpdateAndQuitActions(t *testing.T) {
	old := windowActionsHook
	t.Cleanup(func() { setWindowActionsHook(old) })
	updated := make(chan struct{}, 1)
	quit := make(chan struct{}, 1)
	setWindowActionsHook(func() windowActions {
		return windowActions{
			CheckUpdate: func() { updated <- struct{}{} },
			Quit:        func() { quit <- struct{}{} },
		}
	})
	darwinDispatchAction(ttActionUpdate)
	select {
	case <-updated:
	case <-time.After(2 * time.Second):
		t.Fatal("点「检查更新」没有触发检查更新")
	}
	darwinDispatchAction(ttActionQuit)
	select {
	case <-quit:
	case <-time.After(2 * time.Second):
		t.Fatal("点「退出通途」没有触发退出")
	}
}
