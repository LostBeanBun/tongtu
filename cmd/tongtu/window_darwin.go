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
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"tongtu/internal/units"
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
	ttActionQuit     = 4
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
	_ = [1]struct{}{}[C.TT_ACTION_QUIT-ttActionQuit]
)

// logWindow 只保存跨线程共享的一点点状态：AppKit 对象全部留在 C 侧，
// 避免 Go 指针与 Objective-C 生命周期互相牵扯。
type logWindow struct {
	busy     atomic.Bool
	selfTest atomic.Bool
}

var lw = &logWindow{}

// logDisplay 返回 nil：macOS 面板是控制中心，不承载日志滚动区。
// 日志仍照常写到文件 / 控制台，托盘菜单能打开数据目录。
func logDisplay() logSink { return nil }

func prepareLogWindow() error {
	C.tt_ui_init()
	return nil
}

func showLogWindow() error {
	C.tt_ui_show()
	return nil
}

func toggleLogWindow() error {
	C.tt_ui_toggle()
	return nil
}

// trayLeftClick 是菜单栏图标左键的语义：macOS 上像控制中心一样开/关面板，
// 并把面板对齐到图标正下方（见 tt_ui_toggle_at_status）。
func trayLeftClick() error {
	C.tt_ui_toggle_at_status()
	return nil
}

// setWindowStatus 把最新状态推给面板。C 侧会先把字符串拷成 NSString 再返回，
// 因此这里的 C.CString 在调用后立刻释放是安全的。
func setWindowStatus(st windowStatus) {
	detail := darwinDetail(st)
	cState, cDetail := C.CString(st.State), C.CString(detail)
	defer C.free(unsafe.Pointer(cState))
	defer C.free(unsafe.Pointer(cDetail))
	C.tt_ui_update(cBool(st.Paused), C.int(st.Level), cState, cDetail,
		cBool(st.onOf(uiIDSys)), cBool(st.onOf(uiIDMITM)),
		cBool(slices.Contains(st.Services, "steam")),
		cBool(slices.Contains(st.Services, "github")),
		cBool(st.Autostart))
}

// darwinDetail 生成一行能塞进 320pt 面板的摘要：服务组 · 隧道 · 流量 · 运行时长。
// 完整信息仍在托盘提示和日志里，面板只留扫一眼就够的部分。
func darwinDetail(st windowStatus) string {
	parts := make([]string, 0, 4)
	if len(st.Services) > 0 {
		parts = append(parts, strings.Join(st.Services, "、"))
	}
	parts = append(parts, fmt.Sprintf("%d 隧道", st.ActiveTunnels),
		fmt.Sprintf("↓%s ↑%s", units.Bytes(st.BytesIn), units.Bytes(st.BytesOut)))
	if st.UptimeSec >= 60 {
		parts = append(parts, units.Uptime(st.UptimeSec))
	}
	return strings.Join(parts, " · ")
}

// —— Go 侧的点击回调（由 Objective-C 在主线程调用）——

//export tongtuUIMaster
func tongtuUIMaster(on C.int) {
	darwinDispatchMaster(on == 0)
}

func darwinDispatchMaster(pause bool) {
	go darwinSetPaused(pause)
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
	go darwinToggle(id, on)
}

//export tongtuUIAction
func tongtuUIAction(action C.int) {
	darwinDispatchAction(int(action))
}

func darwinDispatchAction(action int) {
	switch action {
	case ttActionSelfTest:
		go darwinSelfTest()
	case ttActionConfig:
		go darwinOpenConfig()
	case ttActionCopy:
		go darwinCopyAddr()
	case ttActionQuit:
		if act := currentWindowActions(); act.Quit != nil {
			act.Quit()
		}
	}
}

func darwinSetPaused(pause bool) {
	act := currentWindowActions()
	if !lw.busy.CompareAndSwap(false, true) {
		return
	}
	defer lw.busy.Store(false)
	var err error
	if pause {
		if act.StopAll != nil {
			err = act.StopAll()
		}
	} else if act.Resume != nil {
		err = act.Resume()
	}
	if err != nil {
		slog.Warn("界面操作失败", "action", "暂停/恢复", "err", err)
		messageBox("通途 Tongtu — 操作失败", err.Error(), mbOK|mbIconError)
	}
	if act.Refresh != nil {
		act.Refresh()
	}
}

func darwinToggle(id string, on bool) {
	act := currentWindowActions()
	if !lw.busy.CompareAndSwap(false, true) {
		return
	}
	defer lw.busy.Store(false)

	var err error
	switch id {
	case uiIDSys, uiIDMITM:
		if act.ToggleMode == nil {
			return
		}
		// 打开无 SNI 反代前先确保根证书就绪；用户取消安装就保持开关原样。
		// 装证书的询问与安装流程由托盘提供的 EnsureCert 统一处理（macOS 上是原生 NSAlert）。
		if on && id == uiIDMITM && act.EnsureCert != nil {
			ok, err := act.EnsureCert()
			if err != nil {
				slog.Warn("安装根证书失败", "err", err)
				messageBox("通途 Tongtu — 安装根证书失败", err.Error(), mbOK|mbIconError)
			}
			if err != nil || !ok {
				if act.Refresh != nil {
					act.Refresh()
				}
				return
			}
		}
		err = act.ToggleMode(id, on)
	case "steam", "github":
		if act.ToggleService != nil {
			err = act.ToggleService(id, on)
		}
	case "autostart":
		if act.SetAutostart != nil {
			err = act.SetAutostart(on)
		}
	}
	if err != nil {
		slog.Warn("界面操作失败", "action", id, "err", err)
		messageBox("通途 Tongtu — 操作失败", err.Error(), mbOK|mbIconError)
	}
	if act.Refresh != nil {
		act.Refresh()
	}
}

func darwinSelfTest() {
	act := currentWindowActions()
	if act.SelfTest == nil || !lw.selfTest.CompareAndSwap(false, true) {
		return
	}
	defer lw.selfTest.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), selfCheckTimeout+15*time.Second)
	defer cancel()
	rows := act.SelfTest(ctx)
	if len(rows) == 0 {
		return
	}
	messageBox("通途 Tongtu — 自检结果", strings.TrimSpace(renderSummaryText("", selfCheckRows(rows))),
		mbOK|mbIconInformation)
}

func darwinOpenConfig() {
	act := currentWindowActions()
	if act.OpenConfig == nil {
		return
	}
	if err := act.OpenConfig(); err != nil {
		messageBox("通途 Tongtu — 打开配置文件失败", err.Error(), mbOK|mbIconError)
	}
}

func darwinCopyAddr() {
	act := currentWindowActions()
	if act.CopyAddr == nil {
		return
	}
	if err := act.CopyAddr(); err != nil {
		messageBox("通途 Tongtu — 复制代理地址", err.Error(), mbOK|mbIconError)
	}
	// 成功就安静地收起面板：剪贴板是系统级反馈，不必再弹一个对话框挡路。
}

func cBool(b bool) C.int {
	if b {
		return 1
	}
	return 0
}
