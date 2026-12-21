//go:build windows || (darwin && cgo)

package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"tongtu/internal/selfcheck"
	"tongtu/internal/units"
)

var (
	windowActionsMu   sync.RWMutex
	windowActionsHook func() windowActions
)

func setWindowActionsHook(fn func() windowActions) {
	windowActionsMu.Lock()
	windowActionsHook = fn
	windowActionsMu.Unlock()
}

func currentWindowActions() windowActions {
	windowActionsMu.RLock()
	fn := windowActionsHook
	windowActionsMu.RUnlock()
	if fn == nil {
		return windowActions{}
	}
	return fn()
}

func (s windowStatus) onOf(action string) bool {
	for _, it := range s.Items {
		if it.Action == action {
			return it.On
		}
	}
	return false
}

// statusSummaryLine 生成一行能塞进小面板的摘要：服务组 · 隧道 · 流量 · 运行时长。
// 完整信息仍在托盘提示和日志里，面板只留扫一眼就够的部分。
func statusSummaryLine(st windowStatus) string {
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

func selfCheckRows(rows []selfcheck.Row) []summaryRow {
	out := make([]summaryRow, 0, len(rows)+1)
	for _, r := range rows {
		mark := markWarn
		if r.Verdict == selfcheck.VerdictOK {
			mark = markOK
		}
		out = append(out, summaryRow{mark, r.Host, r.Describe()})
	}
	if len(rows) > 0 {
		out = append(out, summaryRow{markInfo, "合计", selfcheck.Summary(rows)})
	}
	return out
}

// panelHooks 是 Windows 快捷面板与 macOS 玻璃面板共用的动作编排钩子，
// 让两端共享同一套「忙闲互斥、证书确认、错误弹窗、状态刷新」流程。
type panelHooks struct {
	busy       *atomic.Bool
	selfTest   *atomic.Bool
	alert      func(title, msg string, flags uint32) int32
	enterModal func() // 可选：进入模态对话框前通知（如阻止失焦自动隐藏）
	exitModal  func()
	beforeSync func() // 可选：刷新状态前清缓存（macOS 面板需重置 lastKey）
	afterTest  func() // 可选：自检结束后的额外刷新
}

func (h panelHooks) showAlert(title, msg string, flags uint32) {
	if h.alert != nil {
		h.alert(title, msg, flags)
	}
}

func (h panelHooks) refresh(act windowActions) {
	if h.beforeSync != nil {
		h.beforeSync()
	}
	if act.Refresh != nil {
		act.Refresh()
	}
}

func (h panelHooks) runMaster(act windowActions, pause bool) {
	if !h.busy.CompareAndSwap(false, true) {
		h.refresh(act)
		return
	}
	defer h.busy.Store(false)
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
		h.showAlert("通途 Tongtu — 操作失败", err.Error(), mbOK|mbIconError)
	}
	h.refresh(act)
}

func (h panelHooks) runToggle(act windowActions, id string, on bool) {
	if !h.busy.CompareAndSwap(false, true) {
		h.refresh(act)
		return
	}
	defer h.busy.Store(false)
	var err error
	switch id {
	case uiIDSys, uiIDMITM:
		if act.ToggleMode == nil {
			return
		}
		if on && id == uiIDMITM && act.EnsureCert != nil {
			if h.enterModal != nil {
				h.enterModal()
			}
			ok, cerr := act.EnsureCert()
			if h.exitModal != nil {
				h.exitModal()
			}
			if cerr != nil {
				slog.Warn("安装根证书失败", "err", cerr)
				h.showAlert("通途 Tongtu — 安装根证书失败", cerr.Error(), mbOK|mbIconError)
			}
			if cerr != nil || !ok {
				h.refresh(act)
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
		h.showAlert("通途 Tongtu — 操作失败", err.Error(), mbOK|mbIconError)
	}
	h.refresh(act)
}

func (h panelHooks) runSelfTest(act windowActions) {
	if act.SelfTest == nil || !h.selfTest.CompareAndSwap(false, true) {
		return
	}
	defer func() {
		h.selfTest.Store(false)
		if h.afterTest != nil {
			h.afterTest()
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), selfCheckTimeout+15*time.Second)
	defer cancel()
	rows := act.SelfTest(ctx)
	if len(rows) == 0 {
		return
	}
	h.showAlert("通途 Tongtu — 自检结果", strings.TrimSpace(renderSummaryText("", selfCheckRows(rows))), mbOK|mbIconInformation)
}

func runOpenConfig(act windowActions, alert func(string, string, uint32) int32) {
	if act.OpenConfig == nil {
		return
	}
	if err := act.OpenConfig(); err != nil && alert != nil {
		alert("通途 Tongtu — 打开配置文件失败", err.Error(), mbOK|mbIconError)
	}
}

func runCopyAddr(act windowActions, alert func(string, string, uint32) int32) {
	if act.CopyAddr == nil {
		return
	}
	if err := act.CopyAddr(); err != nil && alert != nil {
		alert("通途 Tongtu — 复制代理地址", err.Error(), mbOK|mbIconError)
	}
}
