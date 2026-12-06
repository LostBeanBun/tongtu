//go:build windows

package main

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"tongtu/internal/units"
)

// Windows 11 系统托盘快捷面板：左键点击托盘图标时在任务栏上方弹出，
// 采用 Win11 圆角边框、Fluent 浅/深色配色、失焦与 Esc 自动收起；
// 业务动作与 macOS 面板及日志窗口共用 start.go 注入的 windowActions。

const (
	wmPaint        = 0x000F
	wmActivate     = 0x0006
	wmKeyDown      = 0x0100
	wmMouseMove    = 0x0200
	wmLButtonDown  = 0x0201
	wmLButtonUp    = 0x0202
	wmMouseLeave   = 0x02A3
	wmSettingChg   = 0x001A
	wsPopup        = 0x80000000
	wsExTopMost    = 0x00000008
	wsExToolWindow = 0x00000080
	dtLeft         = 0x0000
	dtVCenter      = 0x0004
	dtSingleLine   = 0x0020
	dtEndEllipsis  = 0x8000
)

type flyoutPalette struct {
	bg, hover, press, border, sep, text, muted, accent, switchOff, thumb, dot uint32
}

func currentFlyoutPalette(dark bool, level windowStateLevel) flyoutPalette {
	var p flyoutPalette
	if dark {
		// Windows 11 Dark Fluent (BGR 0x00BBGGRR)
		p = flyoutPalette{
			bg:        0x00202020,
			hover:     0x002D2D2D,
			press:     0x00363636,
			border:    0x00404040,
			sep:       0x00333333,
			text:      0x00FFFFFF,
			muted:     0x00A6A6A6,
			accent:    0x00FF9E4C, // #4CC2FF
			switchOff: 0x00666666,
			thumb:     0x001F1F1F,
		}
	} else {
		// Windows 11 Light Fluent (BGR 0x00BBGGRR)
		p = flyoutPalette{
			bg:        0x00F9F9F9,
			hover:     0x00EFEFEF,
			press:     0x00E5E5E5,
			border:    0x00DFDFDF,
			sep:       0x00E6E6E6,
			text:      0x001A1A1A,
			muted:     0x00666666,
			accent:    0x00C06700, // #0067C0
			switchOff: 0x008A8A8A,
			thumb:     0x00FFFFFF,
		}
	}
	switch level {
	case stateOK:
		if dark {
			p.dot = 0x0059C96F
		} else {
			p.dot = 0x00107C10
		}
	case stateDegraded:
		p.dot = 0x00008CFF
	default:
		p.dot = p.muted
	}
	return p
}

type flyoutHit struct {
	id   string
	rect rectT
}

type flyoutWindow struct {
	once       sync.Once
	ready      chan struct{}
	mu         sync.Mutex
	hwnd       windows.Handle
	dpi        uint32
	dark       bool
	status     windowStatus
	hoverID    string
	pressID    string
	tracking   bool
	hits       []flyoutHit
	autoHideAt time.Time
	err        error
	busy       atomic.Bool
	selfTest   atomic.Bool
}

var fw = &flyoutWindow{ready: make(chan struct{})}
var flyoutClassPtr = utf16Ptr("TongtuFlyoutWindow")

func toggleFlyout() error             { return fw.toggle() }
func setFlyoutStatus(st windowStatus) { fw.setStatus(st) }

func (f *flyoutWindow) ensure() error {
	f.once.Do(func() { go f.loop() })
	<-f.ready
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

func (f *flyoutWindow) toggle() error {
	if err := f.ensure(); err != nil {
		return err
	}
	f.mu.Lock()
	h := f.hwnd
	recentlyHidden := !f.autoHideAt.IsZero() && time.Since(f.autoHideAt) < 350*time.Millisecond
	if recentlyHidden {
		f.autoHideAt = time.Time{}
	}
	f.mu.Unlock()
	if h == 0 {
		return syscall.EINVAL
	}
	if r, _, _ := u32("IsWindowVisible").Call(uintptr(h)); r != 0 {
		procShowWindow.Call(uintptr(h), swHide)
		return nil
	}
	if recentlyHidden {
		return nil
	}
	f.positionAndShow()
	return nil
}

func (f *flyoutWindow) setStatus(st windowStatus) {
	f.mu.Lock()
	if f.status.key() == st.key() {
		f.mu.Unlock()
		return
	}
	f.status = st
	h := f.hwnd
	f.mu.Unlock()
	if h != 0 {
		u32("InvalidateRect").Call(uintptr(h), 0, 0)
	}
}

func (f *flyoutWindow) hide() {
	f.mu.Lock()
	h := f.hwnd
	f.hoverID, f.pressID = "", ""
	f.mu.Unlock()
	if h != 0 {
		procShowWindow.Call(uintptr(h), swHide)
	}
}

func (f *flyoutWindow) positionAndShow() {
	f.mu.Lock()
	h := f.hwnd
	f.hoverID, f.pressID = "", ""
	f.mu.Unlock()
	if h == 0 {
		return
	}
	var pt pointT
	u32("GetCursorPos").Call(uintptr(unsafe.Pointer(&pt)))
	work := monitorWorkArea(pt)
	dpi := windowDPI(h)
	f.mu.Lock()
	f.dpi = dpi
	f.dark = systemThemeDark()
	f.mu.Unlock()
	f.applyDWM()

	w := scaleDPI(316, dpi)
	ht := scaleDPI(478, dpi)
	margin := scaleDPI(12, dpi)
	x := work.Right - w - margin
	y := work.Bottom - ht - margin
	if x < work.Left+margin {
		x = work.Left + margin
	}
	if y < work.Top+margin {
		y = work.Top + margin
	}
	u32("SetWindowPos").Call(uintptr(h), 0, uintptr(x), uintptr(y), uintptr(w), uintptr(ht), 0x0040|0x0004)
	procShowWindow.Call(uintptr(h), swShow)
	u32("SetForegroundWindow").Call(uintptr(h))
	u32("InvalidateRect").Call(uintptr(h), 0, 0)
}

type monitorInfoT struct {
	Size    uint32
	Monitor rectT
	Work    rectT
	Flags   uint32
}

func monitorWorkArea(pt pointT) rectT {
	if pMon := u32("MonitorFromPoint"); pMon.Find() == nil {
		// pt 按值传入 64 位 POINT（X 低 32 位，Y 高 32 位）
		packed := uintptr(uint32(pt.X)) | (uintptr(uint32(pt.Y)) << 32)
		if hMon, _, _ := pMon.Call(packed, 2); hMon != 0 {
			var mi monitorInfoT
			mi.Size = uint32(unsafe.Sizeof(mi))
			if r, _, _ := u32("GetMonitorInfoW").Call(hMon, uintptr(unsafe.Pointer(&mi))); r != 0 {
				return mi.Work
			}
		}
	}
	var rc rectT
	u32("SystemParametersInfoW").Call(0x0030, 0, uintptr(unsafe.Pointer(&rc)), 0)
	return rc
}

func (f *flyoutWindow) applyDWM() {
	if procDwmSetWindowAttr.Find() != nil {
		return
	}
	f.mu.Lock()
	h, dark := f.hwnd, f.dark
	f.mu.Unlock()
	if h == 0 {
		return
	}
	var darkVal int32
	if dark {
		darkVal = 1
	}
	procDwmSetWindowAttr.Call(uintptr(h), 20, uintptr(unsafe.Pointer(&darkVal)), unsafe.Sizeof(darkVal))
	round := int32(2) // DWMWCP_ROUND
	procDwmSetWindowAttr.Call(uintptr(h), 33, uintptr(unsafe.Pointer(&round)), unsafe.Sizeof(round))
	border := uint32(0x00DFDFDF)
	if dark {
		border = 0x00404040
	}
	procDwmSetWindowAttr.Call(uintptr(h), 34, uintptr(unsafe.Pointer(&border)), unsafe.Sizeof(border))
}

func (f *flyoutWindow) loop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := f.create()
	f.mu.Lock()
	f.err = err
	f.mu.Unlock()
	close(f.ready)
	if err != nil {
		return
	}
	var msg msgT
	getMsg, transMsg, dispMsg := u32("GetMessageW"), u32("TranslateMessage"), u32("DispatchMessageW")
	for {
		if r, _, _ := getMsg.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(r) <= 0 {
			return
		}
		transMsg.Call(uintptr(unsafe.Pointer(&msg)))
		dispMsg.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (f *flyoutWindow) create() error {
	hInst, _, callErr := kernel32.NewProc("GetModuleHandleW").Call(0)
	if hInst == 0 {
		return callErr
	}
	cursor, _, _ := u32("LoadCursorW").Call(0, 32512)
	cls := wndClassExT{WndProc: syscall.NewCallback(flyoutWndProc), Instance: windows.Handle(hInst), Cursor: windows.Handle(cursor), ClassName: flyoutClassPtr}
	cls.Size = uint32(unsafe.Sizeof(cls))
	if r, _, err := u32("RegisterClassExW").Call(uintptr(unsafe.Pointer(&cls))); r == 0 {
		return err
	}
	hwnd, _, callErr := u32("CreateWindowExW").Call(
		wsExTopMost|wsExToolWindow,
		uintptr(unsafe.Pointer(flyoutClassPtr)),
		uintptr(unsafe.Pointer(windowTitlePtr)),
		wsPopup|wsClipChildren,
		0, 0, 316, 478, 0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return callErr
	}
	f.mu.Lock()
	f.hwnd = windows.Handle(hwnd)
	f.dpi = windowDPI(windows.Handle(hwnd))
	f.dark = systemThemeDark()
	f.mu.Unlock()
	f.applyDWM()
	return nil
}

type paintStructT struct {
	Hdc        uintptr
	Erase      int32
	Paint      rectT
	Restore    int32
	IncUpdate  int32
	RgbReserve [32]byte
}

func (f *flyoutWindow) paint(hwnd windows.Handle) {
	var ps paintStructT
	hdc, _, _ := u32("BeginPaint").Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer u32("EndPaint").Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))

	var cr rectT
	u32("GetClientRect").Call(uintptr(hwnd), uintptr(unsafe.Pointer(&cr)))
	w, h := cr.Right-cr.Left, cr.Bottom-cr.Top
	if w <= 0 || h <= 0 {
		return
	}

	memDC, _, _ := g32("CreateCompatibleDC").Call(hdc)
	bmp, _, _ := g32("CreateCompatibleBitmap").Call(hdc, uintptr(w), uintptr(h))
	oldBmp, _, _ := g32("SelectObject").Call(memDC, bmp)
	defer func() {
		g32("SelectObject").Call(memDC, oldBmp)
		g32("DeleteObject").Call(bmp)
		g32("DeleteDC").Call(memDC)
	}()

	f.mu.Lock()
	st, dpi, dark, hoverID, pressID := f.status, f.dpi, f.dark, f.hoverID, f.pressID
	f.mu.Unlock()
	if dpi == 0 {
		dpi = 96
	}
	pal := currentFlyoutPalette(dark, st.Level)
	sc := func(v int32) int32 { return scaleDPI(v, dpi) }

	bgBrush, _, _ := g32("CreateSolidBrush").Call(uintptr(pal.bg))
	u32("FillRect").Call(memDC, uintptr(unsafe.Pointer(&cr)), bgBrush)
	g32("DeleteObject").Call(bgBrush)

	g32("SetBkMode").Call(memDC, 1) // TRANSPARENT

	titleFont := makeFlyoutFont(11, 600, dpi)
	bodyFont := makeFlyoutFont(10, 400, dpi)
	smallFont := makeFlyoutFont(9, 400, dpi)
	secFont := makeFlyoutFont(9, 600, dpi)
	defer func() {
		for _, fn := range []uintptr{titleFont, bodyFont, smallFont, secFont} {
			if fn != 0 {
				g32("DeleteObject").Call(fn)
			}
		}
	}()

	pad := sc(16)
	var hits []flyoutHit

	// 顶部标题 + 总开关
	drawTextRect(memDC, titleFont, pal.text, "通途", rectT{pad, sc(14), cr.Right - pad - sc(48), sc(36)}, dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis)
	masterRc := rectT{cr.Right - pad - sc(40), sc(15), cr.Right - pad, sc(35)}
	drawSwitch(memDC, masterRc, !st.Paused, pal, dpi)
	hits = append(hits, flyoutHit{id: "master", rect: masterRc})

	// 运行状态点 + 状态词 + 摘要行
	dotRc := rectT{pad, sc(42), pad + sc(8), sc(50)}
	drawCircle(memDC, dotRc, pal.dot)
	stateTxt := st.State
	if stateTxt == "" {
		stateTxt = "运行中"
	}
	drawTextRect(memDC, smallFont, pal.muted, stateTxt, rectT{pad + sc(14), sc(38), cr.Right - pad, sc(54)}, dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis)
	drawTextRect(memDC, smallFont, pal.muted, flyoutDetail(st), rectT{pad, sc(56), cr.Right - pad, sc(72)}, dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis)

	drawSep(memDC, pad, cr.Right-pad, sc(78), pal.sep)

	drawToggle := func(id, label string, y int32, on bool) {
		rowRc := rectT{sc(8), y, cr.Right - sc(8), y + sc(34)}
		if id == pressID {
			fillRoundRect(memDC, rowRc, sc(6), pal.press)
		} else if id == hoverID {
			fillRoundRect(memDC, rowRc, sc(6), pal.hover)
		}
		drawTextRect(memDC, bodyFont, pal.text, label, rectT{pad, y, cr.Right - pad - sc(48), y + sc(34)}, dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis)
		swRc := rectT{cr.Right - pad - sc(40), y + sc(7), cr.Right - pad, y + sc(27)}
		drawSwitch(memDC, swRc, on, pal, dpi)
		hits = append(hits, flyoutHit{id: id, rect: rowRc})
	}

	drawToggle(uiIDSys, "系统代理", sc(86), st.onOf(uiIDSys))
	drawToggle(uiIDMITM, "无 SNI 反代", sc(122), st.onOf(uiIDMITM))

	drawSep(memDC, pad, cr.Right-pad, sc(162), pal.sep)
	drawTextRect(memDC, secFont, pal.muted, "加速服务", rectT{pad, sc(168), cr.Right - pad, sc(186)}, dtLeft|dtVCenter|dtSingleLine)
	drawToggle("steam", "加速 Steam", sc(188), slices.Contains(st.Services, "steam"))
	drawToggle("github", "加速 GitHub", sc(224), slices.Contains(st.Services, "github"))

	drawSep(memDC, pad, cr.Right-pad, sc(264), pal.sep)
	drawToggle("autostart", "开机自启", sc(270), st.Autostart)

	drawSep(memDC, pad, cr.Right-pad, sc(310), pal.sep)

	drawAction := func(id, label string, y int32) {
		rowRc := rectT{sc(8), y, cr.Right - sc(8), y + sc(30)}
		if id == pressID {
			fillRoundRect(memDC, rowRc, sc(6), pal.press)
		} else if id == hoverID {
			fillRoundRect(memDC, rowRc, sc(6), pal.hover)
		}
		drawTextRect(memDC, bodyFont, pal.text, label, rectT{pad, y, cr.Right - pad, y + sc(30)}, dtLeft|dtVCenter|dtSingleLine|dtEndEllipsis)
		hits = append(hits, flyoutHit{id: id, rect: rowRc})
	}

	drawAction("selftest", "自检", sc(316))
	drawAction("logwin", "日志窗口", sc(347))
	drawAction("config", "打开配置文件", sc(378))
	drawAction("copy", "复制代理地址", sc(409))
	drawAction("quit", "退出", sc(440))

	f.mu.Lock()
	f.hits = hits
	f.mu.Unlock()

	g32("BitBlt").Call(hdc, 0, 0, uintptr(w), uintptr(h), memDC, 0, 0, 0x00CC0020) // SRCCOPY
}

func flyoutDetail(st windowStatus) string {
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

func makeFlyoutFont(pt, weight int32, dpi uint32) uintptr {
	f, _, _ := g32("CreateFontW").Call(
		uintptr(-(pt * int32(dpi) / 72)), 0, 0, 0, uintptr(weight),
		0, 0, 0, 1, 0, 0, 5, 0,
		uintptr(unsafe.Pointer(utf16Ptr("Microsoft YaHei UI"))),
	)
	return f
}

func drawTextRect(hdc, font uintptr, color uint32, text string, rc rectT, flags uintptr) {
	if font != 0 {
		old, _, _ := g32("SelectObject").Call(hdc, font)
		defer g32("SelectObject").Call(hdc, old)
	}
	g32("SetTextColor").Call(hdc, uintptr(color))
	if p := utf16Ptr(text); p != nil {
		u32("DrawTextW").Call(hdc, uintptr(unsafe.Pointer(p)), ^uintptr(0), uintptr(unsafe.Pointer(&rc)), flags)
	}
}

func drawSep(hdc uintptr, x1, x2, y int32, color uint32) {
	rc := rectT{x1, y, x2, y + 1}
	b, _, _ := g32("CreateSolidBrush").Call(uintptr(color))
	u32("FillRect").Call(hdc, uintptr(unsafe.Pointer(&rc)), b)
	g32("DeleteObject").Call(b)
}

func drawCircle(hdc uintptr, rc rectT, color uint32) {
	b, _, _ := g32("CreateSolidBrush").Call(uintptr(color))
	pen, _, _ := g32("CreatePen").Call(5, 0, 0) // PS_NULL
	oldB, _, _ := g32("SelectObject").Call(hdc, b)
	oldP, _, _ := g32("SelectObject").Call(hdc, pen)
	g32("Ellipse").Call(hdc, uintptr(rc.Left), uintptr(rc.Top), uintptr(rc.Right), uintptr(rc.Bottom))
	g32("SelectObject").Call(hdc, oldB)
	g32("SelectObject").Call(hdc, oldP)
	g32("DeleteObject").Call(b)
	g32("DeleteObject").Call(pen)
}

func fillRoundRect(hdc uintptr, rc rectT, radius int32, color uint32) {
	b, _, _ := g32("CreateSolidBrush").Call(uintptr(color))
	pen, _, _ := g32("CreatePen").Call(5, 0, 0)
	oldB, _, _ := g32("SelectObject").Call(hdc, b)
	oldP, _, _ := g32("SelectObject").Call(hdc, pen)
	g32("RoundRect").Call(hdc, uintptr(rc.Left), uintptr(rc.Top), uintptr(rc.Right), uintptr(rc.Bottom), uintptr(radius*2), uintptr(radius*2))
	g32("SelectObject").Call(hdc, oldB)
	g32("SelectObject").Call(hdc, oldP)
	g32("DeleteObject").Call(b)
	g32("DeleteObject").Call(pen)
}

func drawSwitch(hdc uintptr, rc rectT, on bool, pal flyoutPalette, dpi uint32) {
	h := rc.Bottom - rc.Top
	if on {
		fillRoundRect(hdc, rc, h/2, pal.accent)
	} else {
		b, _, _ := g32("CreateSolidBrush").Call(uintptr(pal.bg))
		pen, _, _ := g32("CreatePen").Call(0, 1, uintptr(pal.switchOff))
		oldB, _, _ := g32("SelectObject").Call(hdc, b)
		oldP, _, _ := g32("SelectObject").Call(hdc, pen)
		g32("RoundRect").Call(hdc, uintptr(rc.Left), uintptr(rc.Top), uintptr(rc.Right), uintptr(rc.Bottom), uintptr(h), uintptr(h))
		g32("SelectObject").Call(hdc, oldB)
		g32("SelectObject").Call(hdc, oldP)
		g32("DeleteObject").Call(b)
		g32("DeleteObject").Call(pen)
	}
	pad := scaleDPI(3, dpi)
	d := h - 2*pad
	var thumbRc rectT
	if on {
		thumbRc = rectT{rc.Right - pad - d, rc.Top + pad, rc.Right - pad, rc.Top + pad + d}
		drawCircle(hdc, thumbRc, pal.thumb)
	} else {
		thumbRc = rectT{rc.Left + pad, rc.Top + pad, rc.Left + pad + d, rc.Top + pad + d}
		drawCircle(hdc, thumbRc, pal.switchOff)
	}
}

func (f *flyoutWindow) hitTest(x, y int32) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, h := range f.hits {
		if x >= h.rect.Left && x < h.rect.Right && y >= h.rect.Top && y < h.rect.Bottom {
			return h.id
		}
	}
	return ""
}

func (f *flyoutWindow) handleClick(id string) {
	act := currentWindowActions()
	switch id {
	case "master":
		go f.runMaster(act)
	case uiIDSys, uiIDMITM, "steam", "github", "autostart":
		go f.runToggle(act, id)
	case "selftest":
		f.hide()
		go f.runSelfTest(act)
	case "logwin":
		f.hide()
		_ = showLogWindow()
	case "config":
		f.hide()
		if act.OpenConfig != nil {
			if err := act.OpenConfig(); err != nil {
				messageBox("通途 Tongtu — 打开配置文件失败", err.Error(), mbOK|mbIconError)
			}
		}
	case "copy":
		f.hide()
		if act.CopyAddr != nil {
			if err := act.CopyAddr(); err != nil {
				messageBox("通途 Tongtu — 复制代理地址", err.Error(), mbOK|mbIconError)
			}
		}
	case "quit":
		f.hide()
		if act.Quit != nil {
			act.Quit()
		}
	}
}

func (f *flyoutWindow) runMaster(act windowActions) {
	if !f.busy.CompareAndSwap(false, true) {
		return
	}
	defer f.busy.Store(false)
	f.mu.Lock()
	paused := f.status.Paused
	f.mu.Unlock()
	var err error
	if paused {
		if act.Resume != nil {
			err = act.Resume()
		}
	} else if act.StopAll != nil {
		err = act.StopAll()
	}
	if err != nil {
		slog.Warn("快捷面板操作失败", "action", "暂停/恢复", "err", err)
		messageBox("通途 Tongtu — 操作失败", err.Error(), mbOK|mbIconError)
	}
	if act.Refresh != nil {
		act.Refresh()
	}
}

func (f *flyoutWindow) runToggle(act windowActions, id string) {
	if !f.busy.CompareAndSwap(false, true) {
		return
	}
	defer f.busy.Store(false)
	f.mu.Lock()
	st := f.status
	f.mu.Unlock()
	var err error
	switch id {
	case uiIDSys, uiIDMITM:
		if act.ToggleMode == nil {
			return
		}
		on := !st.onOf(id)
		if on && id == uiIDMITM && act.EnsureCert != nil {
			ok, cerr := act.EnsureCert()
			if cerr != nil {
				slog.Warn("安装根证书失败", "err", cerr)
				messageBox("通途 Tongtu — 安装根证书失败", cerr.Error(), mbOK|mbIconError)
			}
			if cerr != nil || !ok {
				if act.Refresh != nil {
					act.Refresh()
				}
				return
			}
		}
		err = act.ToggleMode(id, on)
	case "steam", "github":
		if act.ToggleService != nil {
			err = act.ToggleService(id, !slices.Contains(st.Services, id))
		}
	case "autostart":
		if act.SetAutostart != nil {
			err = act.SetAutostart(!st.Autostart)
		}
	}
	if err != nil {
		slog.Warn("快捷面板操作失败", "action", id, "err", err)
		messageBox("通途 Tongtu — 操作失败", err.Error(), mbOK|mbIconError)
	}
	if act.Refresh != nil {
		act.Refresh()
	}
}

func (f *flyoutWindow) runSelfTest(act windowActions) {
	if act.SelfTest == nil || !f.selfTest.CompareAndSwap(false, true) {
		return
	}
	defer f.selfTest.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), selfCheckTimeout+15*time.Second)
	defer cancel()
	rows := act.SelfTest(ctx)
	if len(rows) == 0 {
		return
	}
	messageBox("通途 Tongtu — 自检结果", strings.TrimSpace(renderSummaryText("", selfCheckRows(rows))), mbOK|mbIconInformation)
}

type trackMouseEventT struct {
	Size      uint32
	Flags     uint32
	HwndTrack windows.Handle
	HoverTime uint32
}

func flyoutWndProc(hwnd windows.Handle, msg uint32, wparam uintptr, lparam unsafe.Pointer) uintptr {
	switch msg {
	case wmPaint:
		fw.paint(hwnd)
		return 0
	case wmActivate:
		if wparam&0xFFFF == 0 {
			fw.mu.Lock()
			fw.autoHideAt = time.Now()
			fw.mu.Unlock()
			fw.hide()
		}
		return 0
	case wmKeyDown:
		if wparam == 0x1B { // VK_ESCAPE
			fw.hide()
			return 0
		}
	case wmMouseMove:
		x := int32(int16(uintptr(lparam) & 0xFFFF))
		y := int32(int16((uintptr(lparam) >> 16) & 0xFFFF))
		hit := fw.hitTest(x, y)
		fw.mu.Lock()
		needTrack := !fw.tracking
		fw.tracking = true
		changed := fw.hoverID != hit
		fw.hoverID = hit
		fw.mu.Unlock()
		if needTrack {
			tme := trackMouseEventT{Flags: 0x00000002, HwndTrack: hwnd}
			tme.Size = uint32(unsafe.Sizeof(tme))
			u32("TrackMouseEvent").Call(uintptr(unsafe.Pointer(&tme)))
		}
		if changed {
			u32("InvalidateRect").Call(uintptr(hwnd), 0, 0)
		}
		return 0
	case wmMouseLeave:
		fw.mu.Lock()
		fw.tracking = false
		changed := fw.hoverID != "" || fw.pressID != ""
		fw.hoverID, fw.pressID = "", ""
		fw.mu.Unlock()
		if changed {
			u32("InvalidateRect").Call(uintptr(hwnd), 0, 0)
		}
		return 0
	case wmLButtonDown:
		x := int32(int16(uintptr(lparam) & 0xFFFF))
		y := int32(int16((uintptr(lparam) >> 16) & 0xFFFF))
		hit := fw.hitTest(x, y)
		fw.mu.Lock()
		fw.pressID = hit
		fw.mu.Unlock()
		if hit != "" {
			u32("SetCapture").Call(uintptr(hwnd))
			u32("InvalidateRect").Call(uintptr(hwnd), 0, 0)
		}
		return 0
	case wmLButtonUp:
		u32("ReleaseCapture").Call()
		x := int32(int16(uintptr(lparam) & 0xFFFF))
		y := int32(int16((uintptr(lparam) >> 16) & 0xFFFF))
		hit := fw.hitTest(x, y)
		fw.mu.Lock()
		was := fw.pressID
		fw.pressID = ""
		fw.mu.Unlock()
		u32("InvalidateRect").Call(uintptr(hwnd), 0, 0)
		if was != "" && was == hit {
			fw.handleClick(hit)
		}
		return 0
	case wmThemeChanged, wmSettingChg:
		fw.mu.Lock()
		fw.dark = systemThemeDark()
		fw.mu.Unlock()
		fw.applyDWM()
		u32("InvalidateRect").Call(uintptr(hwnd), 0, 0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wparam, uintptr(lparam))
	return ret
}
