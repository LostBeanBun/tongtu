//go:build darwin && cgo

package main

// macOS 原生界面：AppKit 画一个贴着菜单栏的玻璃面板，行为与 Windows 版的
// 按钮一一对应。面板只负责「显示状态 + 触发动作」，具体怎么做仍在 start.go
// 注入的 windowActions 里，两个平台共用同一套动作，不复制业务逻辑。

/*
#cgo darwin CFLAGS: -fobjc-arc
#cgo darwin LDFLAGS: -framework Cocoa -framework QuartzCore
#include <stdlib.h>
#include "window_darwin.h"
*/
import "C"

import (
	"slices"
	"sync"
	"sync/atomic"
	"unsafe"
)

const hasLogWindow = true

// 与 window_darwin.h 的枚举一一对应；下面的编译期断言保证两边不会漂移。
const (
	ttToggleSys    = 1
	ttToggleMITM   = 2
	ttToggleSteam  = 3
	ttToggleGitHub = 4
	ttToggleAuto   = 5

	ttActionSelfTest = 1
	ttActionConfig   = 2
	ttActionCopy     = 3
	ttActionUpdate   = 4
	ttActionQuit     = 5
)

var (
	_ = [1]struct{}{}[C.TT_TOGGLE_SYS-ttToggleSys]
	_ = [1]struct{}{}[C.TT_TOGGLE_MITM-ttToggleMITM]
	_ = [1]struct{}{}[C.TT_TOGGLE_STEAM-ttToggleSteam]
	_ = [1]struct{}{}[C.TT_TOGGLE_GITHUB-ttToggleGitHub]
	_ = [1]struct{}{}[C.TT_TOGGLE_AUTO-ttToggleAuto]
	_ = [1]struct{}{}[C.TT_ACTION_SELFTEST-ttActionSelfTest]
	_ = [1]struct{}{}[C.TT_ACTION_CONFIG-ttActionConfig]
	_ = [1]struct{}{}[C.TT_ACTION_COPY-ttActionCopy]
	_ = [1]struct{}{}[C.TT_ACTION_UPDATE-ttActionUpdate]
	_ = [1]struct{}{}[C.TT_ACTION_QUIT-ttActionQuit]
)

// logWindow 只保存跨线程共享的一点点状态：AppKit 对象全部留在 C 侧，
// 避免 Go 指针与 Objective-C 生命周期互相牵扯。
type logWindow struct {
	mu       sync.Mutex
	lastKey  string
	busy     atomic.Bool
	selfTest atomic.Bool
}

var lw = &logWindow{}

func (w *logWindow) panel() panelHooks {
	return panelHooks{
		busy:       &w.busy,
		selfTest:   &w.selfTest,
		alert:      messageBox,
		beforeSync: w.resetStatusCache,
	}
}

func (w *logWindow) resetStatusCache() {
	w.mu.Lock()
	w.lastKey = ""
	w.mu.Unlock()
}

// logDisplay 返回 nil：macOS 面板是控制中心，不承载日志滚动区。
// 日志仍照常写到文件 / 控制台。
func logDisplay() logSink { return nil }

func prepareLogWindow() error {
	C.tt_ui_init()
	return nil
}

func closeUIWindows() {
	C.tt_ui_close()
}

func showLogWindow() error {
	C.tt_ui_show()
	return nil
}

// trayLeftClick 是菜单栏图标点击的语义：macOS 上像控制中心一样开/关面板，
// 并把面板对齐到图标正下方（见 tt_ui_toggle_at_status）。
func trayLeftClick() error {
	C.tt_ui_toggle_at_status()
	return nil
}

// setWindowStatus 把最新状态推给面板。C 侧会先把字符串拷成 NSString 再返回，
// 因此这里的 C.CString 在调用后立刻释放是安全的。
func setWindowStatus(st windowStatus) {
	key := st.key()
	lw.mu.Lock()
	if lw.lastKey == key {
		lw.mu.Unlock()
		return
	}
	lw.lastKey = key
	lw.mu.Unlock()
	detail := statusSummaryLine(st)
	cState, cDetail := C.CString(st.State), C.CString(detail)
	defer C.free(unsafe.Pointer(cState))
	defer C.free(unsafe.Pointer(cDetail))
	C.tt_ui_update(cBool(st.Paused), C.int(st.Level), cState, cDetail,
		cBool(st.onOf(uiIDSys)), cBool(st.onOf(uiIDMITM)),
		cBool(slices.Contains(st.Services, "steam")),
		cBool(slices.Contains(st.Services, "github")),
		cBool(st.Autostart))
}

// —— Go 侧的点击回调（由 Objective-C 在主线程调用）——

//export tongtuUIMaster
func tongtuUIMaster(on C.int) {
	darwinDispatchMaster(on == 0)
}

func darwinDispatchMaster(pause bool) {
	go lw.panel().runMaster(currentWindowActions(), pause)
}

//export tongtuUIToggle
func tongtuUIToggle(toggle, on C.int) {
	darwinDispatchToggle(int(toggle), on != 0)
}

// darwinDispatchToggle 把面板上的开关编号映射成动作层的 id（单独抽出来是为了
// 让测试不必经过 cgo）。
func darwinDispatchToggle(toggle int, on bool) {
	id := ""
	switch toggle {
	case ttToggleSys:
		id = uiIDSys
	case ttToggleMITM:
		id = uiIDMITM
	case ttToggleSteam:
		id = "steam"
	case ttToggleGitHub:
		id = "github"
	case ttToggleAuto:
		id = "autostart"
	default:
		return
	}
	go lw.panel().runToggle(currentWindowActions(), id, on)
}

//export tongtuUIAction
func tongtuUIAction(action C.int) {
	darwinDispatchAction(int(action))
}

func darwinDispatchAction(action int) {
	act := currentWindowActions()
	switch action {
	case ttActionSelfTest:
		go lw.panel().runSelfTest(act)
	case ttActionConfig:
		go runOpenConfig(act, messageBox)
	case ttActionCopy:
		go runCopyAddr(act, messageBox)
	case ttActionUpdate:
		if act.CheckUpdate != nil {
			go act.CheckUpdate()
		}
	case ttActionQuit:
		if act.Quit != nil {
			act.Quit()
		}
	}
}

func cBool(b bool) C.int {
	if b {
		return 1
	}
	return 0
}
