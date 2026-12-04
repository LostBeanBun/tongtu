package main

// 窗口的交互层：鼠标悬停 / 点击、悬浮提示、轻量反馈、日志过滤与动作分发。
//
// 分工：几何在 ui_layout_windows.go（绘制与命中判定共用一份），本文件负责
// 「消息进来之后干什么」——所有函数都只在窗口线程（wndProc）上执行。

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"tongtu/internal/clipboard"
)

// —— Win32 常量（只在本文件使用）——
const (
	wmCommand     = 0x0111
	wmTimer       = 0x0113
	wmMouseMove   = 0x0200
	wmLButtonDown = 0x0201
	wmLButtonUp   = 0x0202
	wmMouseLeave  = 0x02A3
	wmSetCursor   = 0x0020
	wmDestroy     = 0x0002

	enChange       = 0x0300 // EN_CHANGE（编辑框内容变化）
	emSetCueBanner = 0x1501 // EM_SETCUEBANNER：空内容时的灰色提示文字
	ecbTrue        = 1

	tmeLeave = 0x00000002 // TRACKMOUSEEVENT 的 TME_LEAVE
	idcHand  = 32649      // IDC_HAND

	srcCopy = 0x00CC0020 // BitBlt 的复制模式

	// 悬浮提示（tooltips_class32）
	ttmAddTool        = 0x0432 // TTM_ADDTOOLW
	ttmUpdateTipText  = 0x0439 // TTM_UPDATETIPTEXTW
	ttmSetMaxTipWidth = 0x0418 // TTM_SETMAXTIPWIDTH
	ttfIDIsHwnd       = 0x0001
	ttfSubclass       = 0x0010
	ttfTransparent    = 0x0100
	ttsAlwaysTip      = 0x01
	ttsNoPrefix       = 0x02
	wsPopup           = 0x80000000
	wsExTopmost       = 0x00000008
	swpNoMoveNoSize   = 0x0002 | 0x0001 // SWP_NOMOVE | SWP_NOSIZE
	diNormal          = 0x0003          // DrawIconEx：DI_NORMAL

	mfChecked = 0x0008

	// 键盘（WM_KEYDOWN 的虚拟键码）
	vkTab    = 0x09
	vkShift  = 0x10
	vkReturn = 0x0D
	vkEscape = 0x1B
	vkSpace  = 0x20
)

var tooltipsClass = utf16Ptr("tooltips_class32")

// toolInfoT 对应 TOOLINFOW（x64 下 64 字节）。
type toolInfoT struct {
	Size     uint32
	Flags    uint32
	Hwnd     windows.Handle
	ID       uintptr
	Rect     rectT
	Instance windows.Handle
	Text     *uint16
	LParam   uintptr
}

// trackMouseT 对应 TRACKMOUSEEVENT。
type trackMouseT struct {
	Size      uint32
	Flags     uint32
	HwndTrack windows.Handle
	HoverTime uint32
}

var (
	procSetCursor       = user32.NewProc("SetCursor")
	procScreenToClient  = user32.NewProc("ScreenToClient")
	procClientToScreen  = user32.NewProc("ClientToScreen")
	procSetCapture      = user32.NewProc("SetCapture")
	procReleaseCapture  = user32.NewProc("ReleaseCapture")
	procTrackMouseEvent = user32.NewProc("TrackMouseEvent")
	procSetTimer        = user32.NewProc("SetTimer")
	procKillTimer       = user32.NewProc("KillTimer")
	procGetWindowTextW  = user32.NewProc("GetWindowTextW")
	procDrawIconEx      = user32.NewProc("DrawIconEx")

	procBitBlt     = gdi32.NewProc("BitBlt")
	procNewMemDC   = gdi32.NewProc("CreateCompatibleDC")
	procNewMemBmp  = gdi32.NewProc("CreateCompatibleBitmap")
	procFreeDC     = gdi32.NewProc("DeleteDC")
	procFreeObject = gdi32.NewProc("DeleteObject")
)

// —— 鼠标与光标 ——

// onMouseMove 更新悬停高亮、手型光标与悬浮提示（都在同一份几何上判定）。
func (w *logWindow) onMouseMove(hwnd windows.Handle, lparam uintptr) {
	x, y := mousePoint(lparam)
	// 只有真实鼠标在客户区内时才请求 WM_MOUSELEAVE。否则 TrackMouseEvent 会立刻
	// 投递一条 leave（因为光标本来就在窗口外），把刚设好的悬停状态又清掉——自动化
	// 测试用 SendMessage 合成 WM_MOUSEMOVE 时就会撞上这个竞态。
	if cursorInClient(hwnd) {
		w.trackMouseLeave(hwnd)
	}

	r, ok := w.regionAt(x, y)
	id := ""
	if ok {
		id = r.ID
	}
	if id == w.hoverID {
		return
	}
	w.hoverID = id
	w.updateTooltip(hwnd, ok, r)
	procInvalidateRect.Call(uintptr(hwnd), 0, 0)
}

// onMouseLeave 清掉悬停状态（鼠标移出客户区或移到子控件上）。
func (w *logWindow) onMouseLeave(hwnd windows.Handle) {
	if w.hoverID == "" {
		return
	}
	w.hoverID = ""
	w.updateTooltip(hwnd, false, uiRegion{})
	procInvalidateRect.Call(uintptr(hwnd), 0, 0)
}

// trackMouseLeave 请求一次 WM_MOUSELEAVE（每次移动都要重新请求）。
func (w *logWindow) trackMouseLeave(hwnd windows.Handle) {
	tme := trackMouseT{Size: uint32(unsafe.Sizeof(trackMouseT{})), Flags: tmeLeave, HwndTrack: hwnd}
	procTrackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
}

// cursorInClient 报告真实鼠标当前是否落在窗口客户区内。
//
// 合成鼠标消息（测试 / 自动化）不会移动真实光标；此时 TrackMouseEvent 会认为
// 鼠标在窗口外并立刻投递 WM_MOUSELEAVE，把刚设好的悬停状态清掉。真实输入不会
// 出现这种情况（WM_MOUSEMOVE 本来只在客户区内产生），所以按真实光标位置决定
// 是否跟踪离开既不影响手感，也让测试不再依赖消息循环的调度顺序。
func cursorInClient(hwnd windows.Handle) bool {
	var pt pointT
	if ok, _, _ := procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt))); ok == 0 {
		return false
	}
	procScreenToClient.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&pt)))
	var cr rectT
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&cr)))
	return pt.X >= cr.Left && pt.X < cr.Right && pt.Y >= cr.Top && pt.Y < cr.Bottom
}

// onSetCursor 在可点击区域上显示手型光标，其余交回系统（箭头）。
func (w *logWindow) onSetCursor(hwnd windows.Handle, lparam uintptr) bool {
	if lparam&0xFFFF != 1 { // 1 = HTCLIENT
		return false
	}
	var pt pointT
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	procScreenToClient.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&pt)))
	if _, ok := w.regionAt(pt.X, pt.Y); !ok {
		return false
	}
	if hand, _, _ := procLoadCursorW.Call(0, idcHand); hand != 0 {
		procSetCursor.Call(hand)
	}
	return true
}

// onLButtonDown 记录按下的区域并捕获鼠标（拖出按钮再松开就等于取消）。
func (w *logWindow) onLButtonDown(hwnd windows.Handle, lparam uintptr) {
	x, y := mousePoint(lparam)
	r, ok := w.regionAt(x, y)
	if !ok {
		// 点在空白处：逻辑焦点回到窗口本身（与系统控件的行为一致）
		w.setFocusID("")
		return
	}
	w.pressID = r.ID
	// 点过的按钮就是键盘的出发点：之后按 Tab 从这里继续，不用从头找。
	// 顶层窗口点客户区本来就会激活，但显式 SetFocus 能让「点完立刻按 Tab」稳定成立。
	w.setFocusID(r.ID)
	procSetFocus.Call(uintptr(hwnd))
	procSetCapture.Call(uintptr(hwnd))
	procInvalidateRect.Call(uintptr(hwnd), 0, 0)
}

// onLButtonUp 在同一区域松开才触发动作（这是按钮的标准手感）。
func (w *logWindow) onLButtonUp(hwnd windows.Handle, lparam uintptr) {
	if w.pressID == "" {
		return
	}
	id := w.pressID
	w.pressID = ""
	procReleaseCapture.Call()
	procInvalidateRect.Call(uintptr(hwnd), 0, 0)

	x, y := mousePoint(lparam)
	r, ok := w.regionAt(x, y)
	if !ok || r.ID != id {
		return // 松手时已经不在这个按钮上：取消
	}
	w.invokeAction(hwnd, id)
}

// mousePoint 从 lparam 取出鼠标客户区坐标（低 16 位 x、高 16 位 y，带符号）。
func mousePoint(lparam uintptr) (int32, int32) {
	return int32(int16(lparam & 0xFFFF)), int32(int16((lparam >> 16) & 0xFFFF))
}

// —— 键盘焦点 ——
//
// 自绘控件不是真正的窗口，系统不会给它们键盘焦点。这里维护一份「逻辑焦点」：
// Tab / Shift+Tab 在全部可交互控件（含过滤框与站点输入框）之间循环，回车 / 空格激活，
// Esc 退出焦点。排序按几何（从上到下、从左到右），与眼睛看到的顺序一致。
//
// 输入框是真控件，焦点落在它们身上时 Tab 不会自动回到父窗口；子类过程把 Tab / Esc
// 交回窗口（见 window_windows.go 的 editSubclassProc），键盘用户因此不会被困在输入框里。

const (
	focusStopFilter     = "focus:filter"
	focusStopSiteInput  = "focus:siteinput"
	focusStopProbeInput = "focus:probeinput"
)

// focusStop 是一个 Tab 停靠点：自绘区域用动作 id，输入框用上面的伪 id。
type focusStop struct {
	ID   string
	Top  int32
	Left int32
}

// focusStopsOf 把一帧里的可交互控件按「从上到下、从左到右」排成 Tab 顺序。
// 纯函数：几何来自 uiLayout，因此可以脱离窗口单测。
func focusStopsOf(l uiLayout) []focusStop {
	stops := make([]focusStop, 0, len(l.Regions)+3)
	for _, r := range l.Regions {
		if r.Kind == uiHotspot {
			continue // 整块卡片的点击是鼠标捷径，不该占用 Tab 顺序
		}
		stops = append(stops, focusStop{ID: r.ID, Top: r.Rect.Top, Left: r.Rect.Left})
	}
	if l.Filter.Right > l.Filter.Left {
		stops = append(stops, focusStop{ID: focusStopFilter, Top: l.Filter.Top, Left: l.Filter.Left})
	}
	if l.SiteInput.Right > l.SiteInput.Left {
		stops = append(stops, focusStop{ID: focusStopSiteInput, Top: l.SiteInput.Top, Left: l.SiteInput.Left})
	}
	if l.ProbeInput.Right > l.ProbeInput.Left {
		stops = append(stops, focusStop{ID: focusStopProbeInput, Top: l.ProbeInput.Top, Left: l.ProbeInput.Left})
	}
	sort.SliceStable(stops, func(i, j int) bool {
		if stops[i].Top != stops[j].Top {
			return stops[i].Top < stops[j].Top
		}
		return stops[i].Left < stops[j].Left
	})
	return stops
}

// moveKeyboardFocus 把焦点移到 from 的下一个 / 上一个停靠点（from 为空时从头开始）。
// from 不在当前几何里（例如刚关掉站点面板）时也从头开始，不会卡住。
func (w *logWindow) moveKeyboardFocus(hwnd windows.Handle, from string, back bool) {
	stops := focusStopsOf(w.ensureLayout())
	if id := nextFocusStop(stops, from, back); id != "" {
		w.setKeyboardFocus(hwnd, id)
	}
}

// nextFocusStop 返回 from 的下一个 / 上一个停靠点 id；列表为空时返回空串。
// 纯函数：循环与回绕的边界（第一个 / 最后一个 / from 不在列表里）可以单测。
func nextFocusStop(stops []focusStop, from string, back bool) string {
	if len(stops) == 0 {
		return ""
	}
	next := 0
	if back {
		next = len(stops) - 1
	}
	for i, s := range stops {
		if s.ID == from {
			next = i + 1
			if back {
				next = i - 1
			}
			break
		}
	}
	next = (next%len(stops) + len(stops)) % len(stops)
	return stops[next].ID
}

// setKeyboardFocus 把焦点交给某个停靠点：输入框交给真控件，其余记录在 focusID。
func (w *logWindow) setKeyboardFocus(hwnd windows.Handle, id string) {
	switch id {
	case focusStopFilter:
		w.setFocusID("")
		if f := w.filterHandle(); f != 0 {
			procSetFocus.Call(uintptr(f))
		}
	case focusStopSiteInput:
		w.setFocusID("")
		if e := w.siteEditHandle(); e != 0 {
			procSetFocus.Call(uintptr(e))
		}
	case focusStopProbeInput:
		w.setFocusID("")
		if e := w.probeEditHandle(); e != 0 {
			procSetFocus.Call(uintptr(e))
		}
	default:
		w.setFocusID(id)
		if hwnd != 0 {
			procSetFocus.Call(uintptr(hwnd))
		}
	}
	if hwnd != 0 {
		procInvalidateRect.Call(uintptr(hwnd), 0, 0)
	}
}

func (w *logWindow) setFocusID(id string) {
	w.mu.Lock()
	w.focusID = id
	w.mu.Unlock()
}

func (w *logWindow) focusIDValue() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.focusID
}

// onFocusChanged 记录窗口是否持有键盘焦点：失焦时收掉焦点环，回来时按原位置显示。
func (w *logWindow) onFocusChanged(hwnd windows.Handle, focused bool) {
	w.mu.Lock()
	if w.keyFocus == focused {
		w.mu.Unlock()
		return
	}
	w.keyFocus = focused
	w.mu.Unlock()
	procInvalidateRect.Call(uintptr(hwnd), 0, 0)
}

// onKeyDown 处理窗口自己的按键，返回 true 表示已消费（不再交给默认处理）。
func (w *logWindow) onKeyDown(hwnd windows.Handle, vk uintptr) bool {
	switch vk {
	case vkTab:
		w.moveKeyboardFocus(hwnd, w.focusIDValue(), keyShiftDown())
		return true
	case vkReturn, vkSpace:
		if id := w.focusIDValue(); id != "" {
			w.invokeAction(hwnd, id)
			return true
		}
	case vkEscape:
		if w.focusIDValue() != "" {
			w.setFocusID("")
			procInvalidateRect.Call(uintptr(hwnd), 0, 0)
			return true
		}
	}
	return false
}

// keyShiftDown 读取 Shift 的当前按下状态（WM_KEYDOWN 本身不带修饰键信息）。
func keyShiftDown() bool {
	r, _, _ := procGetKeyState.Call(vkShift)
	return int16(r) < 0
}

// —— 悬浮提示 ——

// createTooltip 建一个跟随本窗口的提示条（失败就算了，界面其余部分照常工作）。
func (w *logWindow) createTooltip(hwnd windows.Handle) {
	if tooltipsClass == nil {
		return
	}
	hInst, _, _ := procGetModuleHandleW.Call(0)
	tip, _, _ := procCreateWindowExW.Call(
		wsExTopmost,
		uintptr(unsafe.Pointer(tooltipsClass)),
		0,
		wsPopup|ttsAlwaysTip|ttsNoPrefix,
		0, 0, 0, 0,
		uintptr(hwnd), 0, hInst, 0,
	)
	if tip == 0 {
		return
	}
	procSendMessageW.Call(tip, ttmSetMaxTipWidth, 0, 360)

	ti := toolInfoT{
		Size:     uint32(unsafe.Sizeof(toolInfoT{})),
		Flags:    ttfIDIsHwnd | ttfSubclass | ttfTransparent,
		Hwnd:     hwnd,
		ID:       uintptr(hwnd),
		Instance: windows.Handle(hInst),
		Text:     nil, // 先空着：没有悬停目标时不弹
	}
	var r rectT
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&r)))
	ti.Rect = r
	procSendMessageW.Call(tip, ttmAddTool, 0, uintptr(unsafe.Pointer(&ti)))

	// 过滤框自己带一条固定说明（它是个子控件，鼠标消息不经过父窗口，因此单独挂）
	if filter := w.filterHandle(); filter != 0 {
		if text := utf16Ptr(uiFilterTip); text != nil {
			ft := toolInfoT{
				Size:     uint32(unsafe.Sizeof(toolInfoT{})),
				Flags:    ttfIDIsHwnd | ttfSubclass,
				Hwnd:     filter,
				ID:       uintptr(filter),
				Instance: windows.Handle(hInst),
				Text:     text,
			}
			procSendMessageW.Call(tip, ttmAddTool, 0, uintptr(unsafe.Pointer(&ft)))
		}
	}

	w.mu.Lock()
	w.tooltip = windows.Handle(tip)
	w.mu.Unlock()
}

// updateTooltip 把提示文字换成当前悬停区域的说明，并把提示范围收到该区域上；
// 没有悬停目标时置空——空的提示不会弹出来。
func (w *logWindow) updateTooltip(hwnd windows.Handle, ok bool, r uiRegion) {
	w.mu.Lock()
	tip := w.tooltip
	w.mu.Unlock()
	if tip == 0 {
		return
	}
	ti := toolInfoT{
		Size: uint32(unsafe.Sizeof(toolInfoT{})),
		Hwnd: hwnd,
		ID:   uintptr(hwnd),
	}
	if ok {
		ti.Rect = r.Rect
		if p := utf16Ptr(r.Tip); p != nil {
			ti.Text = p
		}
	}
	procSendMessageW.Call(uintptr(tip), ttmUpdateTipText, 0, uintptr(unsafe.Pointer(&ti)))
}

// —— 轻量反馈（toast）——

// toast 在状态条第二行短暂显示一条反馈。不弹模态框：切换开关这类操作不该打断用户。
func (w *logWindow) toast(text string, style logStyle) {
	if text == "" {
		return
	}

	hwnd := w.handle()
	w.mu.Lock()
	w.toastMsg = uiToast{Text: text, Style: style, Until: time.Now().Add(uiToastMS * time.Millisecond)}
	w.mu.Unlock()
	if hwnd != 0 {
		procSetTimer.Call(uintptr(hwnd), uiTimerToast, uiToastMS, 0)
		procInvalidateRect.Call(uintptr(hwnd), 0, 0)
	}
}

// onTimer 处理提示超时与过滤防抖。
func (w *logWindow) onTimer(hwnd windows.Handle, id uintptr) {
	switch id {
	case uiTimerToast:
		// WM_TIMER 不携带「这是哪一条提示的定时器」：上一条提示的定时器可能正好在
		// 新提示刚发出时到点。若无条件清空，就会把新提示一起吞掉——「正在暂停…」
		// 之后那句「已暂停」偶尔不出现，正是这个原因。所以只清真正到点的那一条，
		// 还没到点就按剩余时间重新挂一次。
		w.mu.Lock()
		t := w.toastMsg
		remain := time.Until(t.Until)
		w.mu.Unlock()
		if t.Text != "" && remain > 0 {
			procSetTimer.Call(uintptr(hwnd), uiTimerToast, uintptr(remain.Milliseconds())+1, 0)
			return
		}
		procKillTimer.Call(uintptr(hwnd), uiTimerToast)
		w.mu.Lock()
		w.toastMsg = uiToast{}
		w.mu.Unlock()
		procInvalidateRect.Call(uintptr(hwnd), 0, 0)
	case uiTimerFilter:
		procKillTimer.Call(uintptr(hwnd), uiTimerFilter)
		w.applyFilter()
	}
}

// activeToast 返回当前仍有效的提示（已过期或被清掉时返回零值）。
func (w *logWindow) activeToast() uiToast {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.toastMsg.Text == "" || time.Now().After(w.toastMsg.Until) {
		return uiToast{}
	}
	return w.toastMsg
}

// —— 日志过滤 ——

// filterText 读取过滤框里的关键字。
func (w *logWindow) filterText() string {
	w.mu.Lock()
	filter := w.filter
	w.mu.Unlock()
	if filter == 0 {
		return ""
	}
	buf := make([]uint16, 256)
	n, _, _ := procGetWindowTextW.Call(uintptr(filter), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return strings.TrimSpace(windows.UTF16ToString(buf[:n]))
}

// onFilterChanged 每次输入都重置防抖定时器：连续打字只在停手后重画一次。
func (w *logWindow) onFilterChanged(hwnd windows.Handle) {
	procSetTimer.Call(uintptr(hwnd), uiTimerFilter, uiFilterWaitMS, 0)
}

// scheduleFilter 请求一次（带防抖的）重画：过滤生效期间来了新日志时用。
func (w *logWindow) scheduleFilter() {
	hwnd := w.handle()
	if hwnd == 0 {
		return
	}
	if !w.filterActive() {
		return // 没过滤时新日志照常追加，不必整体重画
	}
	procSetTimer.Call(uintptr(hwnd), uiTimerFilter, uiFilterWaitMS, 0)
}

// filterActive 报告当前是否有过滤条件（关键字或只看警告）。
func (w *logWindow) filterActive() bool {
	w.mu.Lock()
	only := w.onlyWarn
	w.mu.Unlock()
	return only || w.filterText() != ""
}

// applyFilter 按当前条件重画日志区（没有任何日志时给出空状态提示）。
func (w *logWindow) applyFilter() {
	query, only := w.filterText(), w.onlyWarnValue()
	w.mu.Lock()
	lines := append([]logLine(nil), w.lines...)
	w.mu.Unlock()

	visible := filterLines(lines, query, only)
	if len(visible) == 0 && (query != "" || only) {
		visible = []logLine{{Spans: []logSpan{{Style: styleMuted, Text: uiNoMatchHint}}}}
	}
	w.renderLines(visible)
}

// setOnlyWarn 切换「只看警告」并立即重画（用户明确点了，不必防抖）。
func (w *logWindow) setOnlyWarn(on bool) {
	w.mu.Lock()
	w.onlyWarn = on
	w.mu.Unlock()
	w.applyFilter()
	hwnd := w.handle()
	if hwnd != 0 {
		procInvalidateRect.Call(uintptr(hwnd), 0, 0) // 让按钮的选中态跟着变
	}
}

// onlyWarnValue 读取「只看警告」的当前状态。
func (w *logWindow) onlyWarnValue() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.onlyWarn
}

// clearLog 清空窗口里的日志（日志文件与控制台不受影响）。
// 清空后日志区回到空状态提示，而不是留一块空白。
func (w *logWindow) clearLog() {
	w.mu.Lock()
	w.lines = nil
	w.lineBytes = 0
	w.mu.Unlock()
	w.renderLines(nil)
}

// —— 动作分发 ——

// uiModeNames 是开关项在反馈文案里的名字。
var uiModeNames = map[string]string{
	uiIDSys:  "系统代理",
	uiIDMITM: "无SNI反代",
}

// invokeAction 执行一次界面动作：成功的给轻量反馈，失败的写日志 + 提示原因。
func (w *logWindow) invokeAction(hwnd windows.Handle, id string) {
	switch id {
	case uiIDClear:
		w.clearLog()
		w.toast("日志已清空", styleMuted)
		return
	case uiIDOnlyWarn:
		w.setOnlyWarn(!w.onlyWarnValue())
		return
	}

	act := currentWindowActions()
	switch id {
	case uiIDOverview:
		w.showOverview()
	case uiIDLogView, uiIDChartCard, uiIDActivityCard:
		w.showLogView()
	case uiIDSys, uiIDMITM:
		if act.ToggleMode == nil {
			w.toast("当前实例没有可用的开关实现", styleWarn)
			return
		}
		w.toggleMode(act, id)
	case uiIDServices, uiIDServiceCard:
		w.showServicesMenu(hwnd)
	case uiIDSelfTest:
		w.runSelfTest(act)
	case uiIDTodo:
		w.showTodoMenu(hwnd)
	case uiIDLog:
		w.showLogMenu(hwnd)
	case uiIDOpenLog:
		if act.OpenLog == nil {
			w.toast("当前实例找不到日志文件", styleWarn)
			return
		}
		if err := act.OpenLog(); err != nil {
			w.report(id, err)
			return
		}
		w.toast("已在资源管理器中定位日志文件", styleOK)
	case uiIDDiag:
		if act.Diagnostics == nil {
			w.toast("当前实例无法生成诊断信息", styleWarn)
			return
		}
		if err := clipboard.Copy(act.Diagnostics()); err != nil {
			w.report(id, err)
			return
		}
		w.toast("诊断信息已复制到剪贴板", styleOK)
	case uiIDCopyProxy:
		if act.ProxyAddr == nil {
			w.toast("当前实例没有本地代理地址", styleWarn)
			return
		}
		addr := act.ProxyAddr()
		if addr == "" {
			w.toast("本地代理还没启动，暂时没有地址可复制", styleWarn)
			return
		}
		if err := clipboard.Copy("http://" + addr); err != nil {
			w.report(id, err)
			return
		}
		w.toast("已复制代理地址 http://"+addr, styleOK)
	case uiIDPause:
		if act.Resume == nil || (act.StopAll == nil && act.PauseFor == nil) {
			w.toast("当前实例无法暂停加速", styleWarn)
			return
		}
		if w.statusSnapshot().Paused {
			// 已经暂停：这一个按钮就是「恢复」，不再多问一层。
			w.resumePause(act)
			return
		}
		// 没暂停：先问停多久。暂停从「一次点击」变成「选一个时长」，
		// 因为 0.7.0 起它可以定时自动恢复，时长是这次操作的一部分。
		w.showPauseMenu(hwnd, act)
	case uiIDSites:
		w.toggleSitesPanel()
	case uiIDSiteAdd:
		w.addSiteFromInput()
	case uiIDProbe:
		w.toggleProbePanel()
	case uiIDProbeRun:
		w.runProbeFromInput()
	case uiIDProbeCopy:
		w.copyProbeResult()
	case uiIDProbeAdd:
		w.probeAddSite()
	case uiIDProbeMITM:
		w.probeOpenMITM()
	case uiIDProbeTodo:
		w.showTodoMenu(hwnd)
	case uiIDConfig, uiIDProbeConfig:
		if act.OpenConfig == nil {
			w.toast("当前实例无法打开配置文件", styleWarn)
			return
		}
		if err := act.OpenConfig(); err != nil {
			w.report(id, err)
		}
	case uiIDQuit:
		if act.Quit != nil {
			act.Quit()
		}
	default:
		// 站点面板每一行的两个动作：删除 / 反代开关。
		if pattern, ok := uiSiteFromID(id, uiSiteDelPrefix); ok {
			w.removeSite(pattern)
			return
		}
		if pattern, ok := uiSiteFromID(id, uiSiteMITMPrefix); ok {
			on := true
			if r, ok := w.regionAtID(id); ok {
				on = !r.On // 点一下就是「切换」：当前是开就关，当前是关就开
			}
			w.toggleSiteMITM(pattern, on)
			return
		}
	}
}

// toggleMode 切换单个加速模式。开关的当前状态取自状态条（与显示完全一致）。
//
// 切换放到后台 goroutine 上做：app 层要改系统代理 / hosts，启用无 SNI 反代还会重新预热，
// 可能耗时几秒。如果在窗口线程里直接做，这几秒窗口既不重画也不响应鼠标（看着像卡死），
// 所以窗口线程只负责立刻给一句「正在切换」的反馈，做完再回报结果。
//
// 切换期间忽略再次点击：状态还没回读，连着点只会得到与期望相反的结果（托盘菜单是同样
// 的行为——它也把动作放在自己的 goroutine 上串行执行）。
func (w *logWindow) toggleMode(act windowActions, id string) {
	w.mu.Lock()
	if busy := w.pendingMode; busy != "" {
		w.mu.Unlock()
		w.toast(uiModeNames[busy]+"正在切换，请稍候…", styleMuted)
		return
	}
	on := !w.status.onOf(id)
	w.pendingMode = id
	w.mu.Unlock()

	name := uiModeNames[id]
	w.toast(name+"正在切换…", styleMuted)

	go func() {
		defer func() {
			w.mu.Lock()
			w.pendingMode = ""
			w.mu.Unlock()
		}()

		// 无 SNI 反代的前置条件：根证书必须已在当前用户存储里。
		// 在窗口里点开关的人不该被要求去开终端（0.2.0「不用命令行」）：
		// 没装就在这里问一次、装完继续开。
		if on && id == uiIDMITM && act.CertReady != nil && !act.CertReady() {
			if act.InstallCert == nil {
				w.report(id, fmt.Errorf("根证书未安装，且当前实例不支持一键安装"))
				return
			}
			if !confirmInstallCert() {
				w.toast("已取消：开启无 SNI 反代需要根证书", styleMuted)
				return
			}
			w.toast("正在安装根证书（可能弹出系统确认框，请留意屏幕）…", styleMuted)
			if err := act.InstallCert(); err != nil {
				w.report(id, err)
				return
			}
			w.toast("根证书已安装，正在开启反代…", styleOK)
		}

		err := act.ToggleMode(id, on)
		if err != nil {
			w.report(id, err)
			return
		}
		word := "已关闭"
		if on {
			word = "已开启"
		}
		w.toast(name+word, styleOK)
		if act.Refresh != nil {
			act.Refresh() // 立刻回读真实状态，不等下一轮 3 秒轮询
		}
	}()
}

// pauseChoice 是「暂停」菜单里的一项：时长 + 显示文案。
type pauseChoice struct {
	ID    string
	Label string
	D     time.Duration
}

// pauseChoices 是暂停时长选项，顺序即菜单顺序。
//
// 最后一项是「一直停到手动恢复」：0.6.0 的暂停就是它，只是现在要从菜单里选一次。
// 不把时长做成输入框：常用值就这几个，选择比输入快，也不用校验用户输入的奇怪数值。
var pauseChoices = []pauseChoice{
	{ID: "pause:15m", Label: "暂停 15 分钟", D: 15 * time.Minute},
	{ID: "pause:30m", Label: "暂停 30 分钟", D: 30 * time.Minute},
	{ID: "pause:1h", Label: "暂停 1 小时", D: time.Hour},
	{ID: "pause:2h", Label: "暂停 2 小时", D: 2 * time.Hour},
	{ID: "pause:0", Label: "暂停，直到手动恢复", D: 0},
}

// pauseChoiceByID 按菜单项 id 找回时长（找不到时 ok=false）。
func pauseChoiceByID(id string) (pauseChoice, bool) {
	for _, c := range pauseChoices {
		if c.ID == id {
			return c, true
		}
	}
	return pauseChoice{}, false
}

// pauseMenuItems 把选项转成弹出菜单项（纯函数，便于单测）。
func pauseMenuItems() []uiMenuItem {
	out := make([]uiMenuItem, 0, len(pauseChoices))
	for _, c := range pauseChoices {
		out = append(out, uiMenuItem{ID: c.ID, Label: c.Label})
	}
	return out
}

// humanPause 把时长写成菜单/提示里用的中文（15 分钟 / 1 小时）。
func humanPause(d time.Duration) string {
	if d <= 0 {
		return "手动恢复"
	}
	if d%time.Hour == 0 {
		return strconv.Itoa(int(d/time.Hour)) + " 小时"
	}
	return strconv.Itoa(int(d/time.Minute)) + " 分钟"
}

// showPauseMenu 在「暂停」按钮下弹出时长菜单，选中后在后台执行暂停。
func (w *logWindow) showPauseMenu(hwnd windows.Handle, act windowActions) {
	picked, ok := w.popupMenu(hwnd, uiIDPause, pauseMenuItems())
	if !ok {
		return
	}
	w.pauseFor(act, picked.ID)
}

// pauseFor 按选中的时长暂停全部加速。
//
// 和 toggleMode 一样放到后台：暂停要还原系统代理、退出 hosts 接管，可能要几秒；
// 在窗口线程里做会让窗口在这几秒里完全不响应。暂停期间重复点击只提示，不再派发。
func (w *logWindow) pauseFor(act windowActions, id string) {
	choice, ok := pauseChoiceByID(id)
	if !ok {
		w.toast("无法识别的暂停时长", styleWarn)
		return
	}
	w.mu.Lock()
	if w.pauseBusy {
		w.mu.Unlock()
		w.toast("正在切换，请稍候…", styleMuted)
		return
	}
	w.pauseBusy = true
	w.mu.Unlock()

	w.toast("正在暂停加速…", styleMuted)
	go func() {
		defer func() {
			w.mu.Lock()
			w.pauseBusy = false
			w.mu.Unlock()
		}()
		var err error
		switch {
		case act.PauseFor != nil:
			err = act.PauseFor(choice.D)
		case act.StopAll != nil:
			// 没有定时能力的实例（例如旧装配路径）至少能暂停。
			err = act.StopAll()
		}
		if err != nil {
			w.report(uiIDPause, err)
			return
		}
		if choice.D > 0 {
			w.toast("已暂停，将在 "+humanPause(choice.D)+"后自动恢复", styleOK)
		} else {
			w.toast("已暂停加速：系统代理已还原，点「恢复」可再打开", styleOK)
		}
		if act.Refresh != nil {
			act.Refresh()
		}
	}()
}

// resumePause 恢复「一键暂停」撤掉的项（暂停状态下的同一个按钮）。
func (w *logWindow) resumePause(act windowActions) {
	w.mu.Lock()
	if w.pauseBusy {
		w.mu.Unlock()
		w.toast("正在切换，请稍候…", styleMuted)
		return
	}
	w.pauseBusy = true
	w.mu.Unlock()

	w.toast("正在恢复加速…", styleMuted)
	go func() {
		defer func() {
			w.mu.Lock()
			w.pauseBusy = false
			w.mu.Unlock()
		}()
		if err := act.Resume(); err != nil {
			w.report(uiIDPause, err)
			return
		}
		w.toast("已恢复加速", styleOK)
		if act.Refresh != nil {
			act.Refresh()
		}
	}()
}

// —— 自定义站点面板 ——

// siteInputText 读取站点输入框里的内容。
func (w *logWindow) siteInputText() string {
	w.mu.Lock()
	edit := w.siteEdit
	w.mu.Unlock()
	return windowText(edit)
}

// setSiteInputText 写入站点输入框（只在窗口线程调用）。
//
// 不用 setEditText：那是给日志控件用的（会把换行转成 CRLF 并滚到末尾），
// 单行输入框只需要最朴素的 WM_SETTEXT。
func (w *logWindow) setSiteInputText(s string) {
	w.mu.Lock()
	edit := w.siteEdit
	w.mu.Unlock()
	if edit != 0 {
		setWindowText(edit, s)
	}
}

// windowText 读取一个子控件的文本（控件不存在时返回空串）。
func windowText(h windows.Handle) string {
	if h == 0 {
		return ""
	}
	buf := make([]uint16, 512)
	n, _, _ := procGetWindowTextW.Call(uintptr(h), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return strings.TrimSpace(windows.UTF16ToString(buf[:n]))
}

// viewValue 返回当前视图（加锁：后台 goroutine 与测试也会读）。
func (w *logWindow) viewValue() uiView {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.view
}

// setView 切换卡片区视图。整个窗口只有这一个写入点：改值、重排、重绘与焦点处理
// 都在这里完成，避免三处调用各自记得清理互斥字段（以前正是这样漏的）。
// 返回是否真的发生了变化（同一视图重复点击不必重排）。
func (w *logWindow) setView(v uiView) bool {
	w.mu.Lock()
	changed := w.view != v
	w.view = v
	w.mu.Unlock()
	if !changed {
		return false
	}
	w.layout()
	if hwnd := w.handle(); hwnd != 0 {
		procInvalidateRect.Call(uintptr(hwnd), 0, 0)
		// 焦点先交回窗口：离开日志视图时日志控件会被隐藏，不能让键盘停在一个
		// 看不见的控件上；站点 / 诊断随后再把焦点给它们自己的输入框。
		procSetFocus.Call(uintptr(hwnd))
	}
	return true
}

// showOverview 切到概览（Dashboard）。它是主界面，再点一次也不会关闭。
func (w *logWindow) showOverview() { w.setView(uiViewOverview) }

// showLogView 切到运行日志（过滤框 + RichEdit 日志）。
func (w *logWindow) showLogView() { w.setView(uiViewLog) }

// toggleSitesPanel 打开 / 关闭卡片区的自定义站点面板（顶部「站点」标签）。
//
// 打开时顺带把焦点给输入框：用户点这个标签就是想加/删站点，让他再点一次输入框
// 纯属多余。列表在后台读取——app 层可能正持锁重写 hosts（切开关 / 暂停之后），
// 窗口线程不能为了几行文字去等它。
func (w *logWindow) toggleSitesPanel() {
	// 关闭永远可用：即使当前实例不能管理站点，也不该把用户困在面板里。
	if w.viewValue() == uiViewSites {
		w.setView(uiViewLog)
		return
	}
	act := currentWindowActions()
	if act.Sites == nil || act.AddSite == nil {
		w.toast("当前实例无法管理自定义站点", styleWarn)
		return
	}
	w.setView(uiViewSites)
	if edit := w.siteEditHandle(); edit != 0 {
		procSetFocus.Call(uintptr(edit))
	}
	go w.applySites(w.handle(), act, false)
}

// applySites 在后台读取最新站点列表、写回窗口状态，再请窗口线程重排（绘制 / 命中）。
//
// 列表只能在这里读：它要走 app 的锁，可能正在写 hosts。窗口线程拿到数据后只做
// 纯界面的事（onSitesChanged）。
func (w *logWindow) applySites(hwnd windows.Handle, act windowActions, clearInput bool) {
	var sites []uiSite
	if act.Sites != nil {
		sites = act.Sites()
	}
	w.mu.Lock()
	w.sites = sites
	w.mu.Unlock()
	if hwnd == 0 {
		return
	}
	var wp uintptr
	if clearInput {
		wp = 1
	}
	procPostMessageW.Call(uintptr(hwnd), wmAppSitesChanged, wp, 0)
}

// onSitesChanged 在窗口线程刷新面板（后台增删完成后由 wmAppSitesChanged 触发）。
// 数据已经由 applySites 写好了，这里只动控件与几何。
func (w *logWindow) onSitesChanged(clearInput bool) {
	if clearInput {
		w.setSiteInputText("")
	}
	w.layout()
	if h := w.handle(); h != 0 {
		procInvalidateRect.Call(uintptr(h), 0, 0)
	}
}

// siteBusyBegin 尝试进入「正在处理」状态；已经在处理时返回 false。
//
// 增删要改配置并重建规则（hosts 开着时还会拉一次远程列表），可能耗时几秒；
// 期间重复点击只提示，不排队——排队的第二个操作多半是误触。
func (w *logWindow) siteBusyBegin() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.sitesBusy {
		return false
	}
	w.sitesBusy = true
	return true
}

func (w *logWindow) siteBusyEnd() {
	w.mu.Lock()
	w.sitesBusy = false
	w.mu.Unlock()
}

// addSiteFromInput 把输入框里的域名加进自定义站点（「添加」按钮）。
func (w *logWindow) addSiteFromInput() {
	act := currentWindowActions()
	if act.AddSite == nil {
		w.toast("当前实例无法添加自定义站点", styleWarn)
		return
	}
	raw := w.siteInputText()
	if raw == "" {
		w.toast("请先输入域名，例如 huggingface.co", styleWarn)
		return
	}
	// 完全相同的域名直接提示，不派发（省一次写配置与一次无意义的告警日志）。
	for _, s := range w.panelSnapshot().Sites {
		if strings.EqualFold(s.Pattern, raw) {
			w.toast(s.Pattern+" 已经在自定义站点里", styleMuted)
			return
		}
	}
	if !w.siteBusyBegin() {
		w.toast("正在处理，请稍候…", styleMuted)
		return
	}
	hwnd := w.handle()
	w.toast("正在添加 "+raw+"…", styleMuted)
	go func() {
		defer w.siteBusyEnd()
		pattern, err := act.AddSite(raw)
		if err != nil {
			w.report(uiIDSiteAdd, err)
			return
		}
		w.toast("已添加 "+pattern+"，立即生效", styleOK)
		w.applySites(hwnd, act, true)
		if act.Refresh != nil {
			act.Refresh()
		}
	}()
}

// removeSite 删除一个自定义站点（行内的「删除」按钮）。
func (w *logWindow) removeSite(pattern string) {
	act := currentWindowActions()
	if act.RemoveSite == nil {
		w.toast("当前实例无法删除自定义站点", styleWarn)
		return
	}
	if !w.siteBusyBegin() {
		w.toast("正在处理，请稍候…", styleMuted)
		return
	}
	hwnd := w.handle()
	go func() {
		defer w.siteBusyEnd()
		if err := act.RemoveSite(pattern); err != nil {
			w.report(uiIDSites, err)
			return
		}
		w.toast("已删除 "+pattern, styleOK)
		w.applySites(hwnd, act, false)
		if act.Refresh != nil {
			act.Refresh()
		}
	}()
}

// toggleSiteMITM 切换某个站点是否走无 SNI 反代（行内的「反代」胶囊）。
func (w *logWindow) toggleSiteMITM(pattern string, on bool) {
	act := currentWindowActions()
	if act.SetSiteMITM == nil {
		w.toast("当前实例无法修改反代设置", styleWarn)
		return
	}
	if !w.siteBusyBegin() {
		w.toast("正在处理，请稍候…", styleMuted)
		return
	}
	hwnd := w.handle()
	go func() {
		defer w.siteBusyEnd()
		if err := act.SetSiteMITM(pattern, on); err != nil {
			w.report(uiIDSites, err)
			return
		}
		word := "已关闭反代"
		if on {
			word = "已打开反代"
		}
		w.toast(pattern+" "+word, styleOK)
		w.applySites(hwnd, act, false)
		if act.Refresh != nil {
			act.Refresh()
		}
	}()
}

// report 把失败写进日志（窗口里能看到完整原因），并在状态条上给一行简短提示。
func (w *logWindow) report(id string, err error) {
	slog.Warn("界面操作失败", "action", id, "err", err)
	w.toast(err.Error(), styleWarn)
}

// —— 弹出菜单（服务组 / 日志 / 待办共用一套）——

// uiMenuItem 是一条弹出菜单项。
type uiMenuItem struct {
	ID      string
	Label   string
	Checked bool
}

// menuBase 是弹出菜单项 id 的起点：0 在 TrackPopupMenu 里表示「没选中」。
const menuBase = 100

// anchorPoint 返回锚点区域左下角的**屏幕**坐标（找不到区域时退回当前鼠标位置）。
//
// 必须做客户区 → 屏幕的换算：几何层里的矩形是客户区坐标，而 TrackPopupMenu 认的是
// 屏幕坐标——漏掉这一步，菜单就会弹到窗口左上角附近的错误位置。
func (w *logWindow) anchorPoint(id string) pointT {
	var pt pointT
	if r, ok := w.regionAtID(id); ok {
		pt = pointT{X: r.Rect.Left, Y: r.Rect.Bottom}
		procClientToScreen.Call(uintptr(w.handle()), uintptr(unsafe.Pointer(&pt)))
		return pt
	}
	// GetCursorPos 给的本来就是屏幕坐标，不用换算
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	return pt
}

// servicesMenuPoint 返回「服务组」菜单的锚点（单测直接断言它锚在按钮左下角）。
func (w *logWindow) servicesMenuPoint() pointT { return w.anchorPoint(uiIDServices) }

// popupMenu 在锚点处弹出一个弹出菜单，返回被选中的项（取消时 ok=false）。
//
// 先把窗口设成前台窗口是弹出菜单的标准做法：否则菜单可能不跟随点击自动消失
// （我们本来就该是前台窗口——用户刚点了这里；这行只是把它变成确定的）。
func (w *logWindow) popupMenu(hwnd windows.Handle, anchor string, items []uiMenuItem) (uiMenuItem, bool) {
	if len(items) == 0 {
		return uiMenuItem{}, false
	}
	pt := w.anchorPoint(anchor)
	procSetForegroundWindow.Call(uintptr(hwnd))

	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return uiMenuItem{}, false
	}
	defer procDestroyMenu.Call(menu)

	for i, it := range items {
		flags := uintptr(mfString)
		if it.Checked {
			flags |= mfChecked
		}
		appendMenuItem(menu, flags, uintptr(menuBase+i), it.Label)
	}

	cmd, _, _ := procTrackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd,
		uintptr(pt.X), uintptr(pt.Y), 0, uintptr(hwnd), 0)
	idx := int(int32(cmd)) - menuBase
	if idx < 0 || idx >= len(items) {
		return uiMenuItem{}, false // 用户点了空白处 / 按了 Esc
	}
	return items[idx], true
}

// showServicesMenu 在「服务组」按钮下弹出可勾选的服务组菜单（与托盘同一套开关）。
func (w *logWindow) showServicesMenu(hwnd windows.Handle) {
	act := currentWindowActions()
	if act.Services == nil || act.SetServices == nil {
		w.toast("当前实例没有可选的服务组", styleWarn)
		return
	}
	svcs := act.Services()
	if len(svcs) == 0 {
		w.toast("当前实例没有可选的服务组", styleWarn)
		return
	}

	items := make([]uiMenuItem, 0, len(svcs))
	for _, s := range svcs {
		label := s.Name
		if !strings.HasPrefix(label, "加速") {
			label = "加速 " + label
		}
		items = append(items, uiMenuItem{ID: s.ID, Label: label, Checked: s.On})
	}
	picked, ok := w.popupMenu(hwnd, uiIDServices, items)
	if !ok {
		return
	}
	id := picked.ID

	next := make([]string, 0, len(svcs)+1)
	for _, s := range svcs {
		if s.On && s.ID != id {
			next = append(next, s.ID)
		}
	}
	on := false
	for _, s := range svcs {
		if s.ID == id {
			on = !s.On
		}
	}
	if on {
		next = append(next, id)
	}
	if err := act.SetServices(next); err != nil {
		w.report(uiIDServices, err)
		return
	}
	word := "已关闭"
	if on {
		word = "已开启"
	}
	w.toast("服务组 "+id+" "+word, styleOK)
	if act.Refresh != nil {
		act.Refresh()
	}
}

// showLogMenu 在「日志」按钮下弹出日志相关动作。
//
// 打开日志文件、复制诊断信息、清空窗口日志放在一起：它们都是「看日志」这件事的一部分，
// 常用的是前两个，清空很少用但不该消失。
func (w *logWindow) showLogMenu(hwnd windows.Handle) {
	act := currentWindowActions()
	items := []uiMenuItem{
		{ID: uiIDOpenLog, Label: "打开日志文件"},
		{ID: uiIDDiag, Label: "复制诊断信息"},
		{ID: uiIDClear, Label: "清空窗口日志"},
	}
	if act.LogPath != nil && act.LogPath() == "" {
		items[0].Label = "打开数据目录（未启用文件日志）"
	}
	picked, ok := w.popupMenu(hwnd, uiIDLog, items)
	if !ok {
		return
	}
	w.invokeAction(hwnd, picked.ID)
}

// showTodoMenu 在「待办」按钮下弹出待处理事项；选中一项就在后台执行它。
func (w *logWindow) showTodoMenu(hwnd windows.Handle) {
	act := currentWindowActions()
	if act.Todos == nil {
		w.toast("当前实例没有待办信息", styleWarn)
		return
	}
	todos := act.Todos()
	if len(todos) == 0 {
		w.toast("没有待处理的事", styleMuted)
		return
	}
	items := make([]uiMenuItem, 0, len(todos))
	for _, t := range todos {
		items = append(items, uiMenuItem{ID: t.ID, Label: t.Label})
	}
	picked, ok := w.popupMenu(hwnd, uiIDTodo, items)
	if !ok {
		return
	}
	if act.RunTodo == nil {
		w.toast("当前实例无法处理待办", styleWarn)
		return
	}
	w.toast("正在处理："+picked.Label+"…", styleMuted)
	go func() {
		if err := act.RunTodo(picked.ID); err != nil {
			if errors.Is(err, errTodoCancelled) {
				w.toast(err.Error(), styleMuted)
				return
			}
			w.report(picked.ID, err)
			return
		}
		w.toast("已完成："+picked.Label, styleOK)
		if act.Refresh != nil {
			act.Refresh() // 待办数量 / 开关状态都可能变了
		}
	}()
}

// runSelfTest 在后台跑一次端到端自检，把结果写进日志卡片（不新开窗口/面板）。
//
// 为什么放后台：一次体检要串行访问十几个域名，最坏几十秒。窗口线程必须保持响应，
// 否则用户会以为程序卡死了（与切换开关同理）。
func (w *logWindow) runSelfTest(act windowActions) {
	if act.SelfTest == nil {
		w.toast("当前实例没有自检实现", styleWarn)
		return
	}
	w.mu.Lock()
	if w.selfTesting {
		w.mu.Unlock()
		w.toast("自检正在进行，请稍候…", styleMuted)
		return
	}
	w.selfTesting = true
	w.mu.Unlock()

	hwnd := w.handle()
	w.toast("正在自检（逐个测试加速域名，约 10 秒）…", styleMuted)
	if hwnd != 0 {
		procInvalidateRect.Call(uintptr(hwnd), 0, 0)
	}

	go func() {
		// 在 SelfTest 自己的超时之外再留一点余量：它收手后我们还能把结果写出来
		ctx, cancel := context.WithTimeout(context.Background(), selfCheckTimeout+15*time.Second)
		defer cancel()
		rows := act.SelfTest(ctx)

		// 先把结果写出来，最后才把「体检中」标记放下：标记一放下，按钮就回到「自检」，
		// 用户（以及测试）就会以为这件事已经彻底结束。放到结果之后收尾，
		// 「按钮恢复」与「结果出现」这两个信号才是同一件事。
		if len(rows) == 0 {
			w.toast("自检没有结果（已中断）", styleWarn)
		} else {
			w.addSummary("自检结果", selfCheckRows(rows))
			text, style := selfCheckToast(rows)
			w.toast(text, style)
			slog.Info("自检完成", "结果", text)
		}
		w.mu.Lock()
		w.selfTesting = false
		w.mu.Unlock()
		if hwnd != 0 {
			procInvalidateRect.Call(uintptr(hwnd), 0, 0)
		}
	}()
}

// regionAtID 按动作 id 找当前几何里的区域（找不到返回 false）。
func (w *logWindow) regionAtID(id string) (uiRegion, bool) {
	for _, r := range w.ensureLayout().Regions {
		if r.ID == id {
			return r, true
		}
	}
	return uiRegion{}, false
}
