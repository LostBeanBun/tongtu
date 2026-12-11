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

// Windows 11 系统托盘快捷面板：左键或右键点击托盘图标时在任务栏上方弹出，
// 采用 Win11 Fluent 分组卡片、DWM 圆角边框、GDI+ 抗锯齿矢量绘制，失焦与 Esc 自动收起；
// 业务动作与 macOS 面板及日志窗口共用 start.go 注入的 windowActions。

const (
	wmPaint        = 0x000F
	wmEraseBkgnd   = 0x0014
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
	bg, card, cardBorder, hover, press, border, sep uint32
	text, muted, accent                             uint32
	switchOffBg, switchOffBorder, switchOffThumb    uint32
	thumb, dot                                      uint32
}

func currentFlyoutPalette(dark bool, level windowStateLevel) flyoutPalette {
	var p flyoutPalette
	if dark {
		// Windows 11 Dark Fluent (BGR 0x00BBGGRR)
		p = flyoutPalette{
			bg:              0x00202020,
			card:            0x002B2B2B,
			cardBorder:      0x00383838,
			hover:           0x00353535,
			press:           0x003E3E3E,
			border:          0x003D3D3D,
			sep:             0x00363636,
			text:            0x00FFFFFF,
			muted:           0x00A6A6A6,
			accent:          0x00FFCD60, // #60CDFF
			switchOffBg:     0x002B2B2B,
			switchOffBorder: 0x009E9E9E,
			switchOffThumb:  0x00D0D0D0,
			thumb:           0x001A1A1A,
		}
	} else {
		// Windows 11 Light Fluent (BGR 0x00BBGGRR)
		p = flyoutPalette{
			bg:              0x00F3F3F3,
			card:            0x00FBFBFB,
			cardBorder:      0x00E5E5E5,
			hover:           0x00EDEDED,
			press:           0x00E3E3E3,
			border:          0x00D6D6D6,
			sep:             0x00E8E8E8,
			text:            0x001A1A1A,
			muted:           0x005F5F5F,
			accent:          0x00C06700, // #0067C0
			switchOffBg:     0x00F5F5F5,
			switchOffBorder: 0x00868686,
			switchOffThumb:  0x005F5F5F,
			thumb:           0x00FFFFFF,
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

// toARGB 将 Win32 COLORREF (0x00BBGGRR) 转为 GDI+ ARGB (0xAARRGGBB)。
func toARGB(bgr uint32, alpha uint8) uint32 {
	r := bgr & 0xFF
	g := (bgr >> 8) & 0xFF
	b := (bgr >> 16) & 0xFF
	return (uint32(alpha) << 24) | (r << 16) | (g << 8) | b
}

var (
	gdiplus                = windows.NewLazySystemDLL("gdiplus.dll")
	gdipStartup            = gdiplus.NewProc("GdiplusStartup")
	gdipCreateFromHDC      = gdiplus.NewProc("GdipCreateFromHDC")
	gdipDeleteGraphics     = gdiplus.NewProc("GdipDeleteGraphics")
	gdipSetSmoothingMode   = gdiplus.NewProc("GdipSetSmoothingMode")
	gdipSetPixelOffsetMode = gdiplus.NewProc("GdipSetPixelOffsetMode")
	gdipCreateSolidFill    = gdiplus.NewProc("GdipCreateSolidFill")
	gdipDeleteBrush        = gdiplus.NewProc("GdipDeleteBrush")
	gdipFillEllipseI       = gdiplus.NewProc("GdipFillEllipseI")
	gdipFillRectangleI     = gdiplus.NewProc("GdipFillRectangleI")
	gdipCreatePath         = gdiplus.NewProc("GdipCreatePath")
	gdipDeletePath         = gdiplus.NewProc("GdipDeletePath")
	gdipAddPathBeziersI    = gdiplus.NewProc("GdipAddPathBeziersI")
	gdipClosePathFigure    = gdiplus.NewProc("GdipClosePathFigure")
	gdipFillPath           = gdiplus.NewProc("GdipFillPath")

	gdipOnce sync.Once
	gdipOK   bool
)

type gdiplusStartupInput struct {
	GdiplusVersion           uint32
	DebugEventCallback       uintptr
	SuppressBackgroundThread int32
	SuppressExternalCodecs   int32
}

func ensureGdiplus() bool {
	gdipOnce.Do(func() {
		if gdiplus.Load() != nil {
			return
		}
		var token uintptr
		in := gdiplusStartupInput{GdiplusVersion: 1}
		if r, _, _ := gdipStartup.Call(uintptr(unsafe.Pointer(&token)), uintptr(unsafe.Pointer(&in)), 0); r == 0 {
			gdipOK = true
		}
	})
	return gdipOK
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

const (
	flyoutBaseW = 328
	flyoutBaseH = 504
)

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

	w := scaleDPI(flyoutBaseW, dpi)
	ht := scaleDPI(flyoutBaseH, dpi)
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
	pal := currentFlyoutPalette(dark, stateOK)
	border := pal.border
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
		0, 0, flyoutBaseW, flyoutBaseH, 0, 0, hInst, 0,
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

	var gfx uintptr
	if ensureGdiplus() {
		if r, _, _ := gdipCreateFromHDC.Call(memDC, uintptr(unsafe.Pointer(&gfx))); r == 0 && gfx != 0 {
			gdipSetSmoothingMode.Call(gfx, 4)   // SmoothingModeAntiAlias
			gdipSetPixelOffsetMode.Call(gfx, 2) // PixelOffsetModeHighQuality
		}
	}

	cardX := sc(12)
	cardR := cr.Right - sc(12)
	pad := sc(22)
	cardRadius := sc(8)
	rowRadius := sc(6)
	borderW := max(1, sc(1))

	// 1) 矢量与抗锯齿图层（全部在 GDI+ 中绘制，消除圆角与圆形边缘毛刺）
	var hits []flyoutHit
	type textCmd struct {
		font  int // 0=title, 1=body, 2=small, 3=sec
		color uint32
		text  string
		rc    rectT
		flags uintptr
	}
	var texts []textCmd

	// 顶部标题 + 总开关
	texts = append(texts, textCmd{0, pal.text, "通途", rectT{sc(16), sc(14), cr.Right - sc(64), sc(38)}, dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis})
	masterRc := rectT{cr.Right - sc(56), sc(16), cr.Right - sc(16), sc(36)}
	drawSwitch(memDC, gfx, masterRc, !st.Paused, pal, dpi)
	hits = append(hits, flyoutHit{id: "master", rect: masterRc})

	// 运行状态点 + 状态词 + 摘要行
	dotRc := rectT{sc(16), sc(44), sc(24), sc(52)}
	drawCircle(memDC, gfx, dotRc, pal.dot)
	stateTxt := st.State
	if stateTxt == "" {
		stateTxt = "运行中"
	}
	texts = append(texts,
		textCmd{2, pal.muted, stateTxt, rectT{sc(30), sc(40), cr.Right - sc(16), sc(56)}, dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis},
		textCmd{2, pal.muted, flyoutDetail(st), rectT{sc(16), sc(56), cr.Right - sc(16), sc(73)}, dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis},
	)

	// 卡片 1：核心模式（系统代理、无 SNI 反代）
	drawCard(memDC, gfx, rectT{cardX, sc(80), cardR, sc(160)}, cardRadius, borderW, pal)
	drawToggleRow := func(id, label string, y int32, on bool) {
		rowRc := rectT{cardX + sc(4), y, cardR - sc(4), y + sc(35)}
		if id == pressID {
			fillRoundRect(memDC, gfx, rowRc, rowRadius, pal.press)
		} else if id == hoverID {
			fillRoundRect(memDC, gfx, rowRc, rowRadius, pal.hover)
		}
		texts = append(texts, textCmd{1, pal.text, label, rectT{pad, y, cr.Right - pad - sc(48), y + sc(35)}, dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis})
		swRc := rectT{cr.Right - pad - sc(40), y + sc(8), cr.Right - pad, y + sc(28)}
		drawSwitch(memDC, gfx, swRc, on, pal, dpi)
		hits = append(hits, flyoutHit{id: id, rect: rowRc})
	}
	drawToggleRow(uiIDSys, "系统代理", sc(84), st.onOf(uiIDSys))
	drawToggleRow(uiIDMITM, "无 SNI 反代", sc(121), st.onOf(uiIDMITM))

	// 卡片 2：加速服务 + 开机自启
	drawCard(memDC, gfx, rectT{cardX, sc(168), cardR, sc(304)}, cardRadius, borderW, pal)
	texts = append(texts, textCmd{3, pal.muted, "加速服务", rectT{pad, sc(173), cr.Right - pad, sc(191)}, dtLeft | dtVCenter | dtSingleLine})
	drawToggleRow("steam", "加速 Steam", sc(191), slices.Contains(st.Services, "steam"))
	drawToggleRow("github", "加速 GitHub", sc(227), slices.Contains(st.Services, "github"))
	drawSep(memDC, gfx, pad, cr.Right-pad, sc(264), pal.sep)
	drawToggleRow("autostart", "开机自启", sc(266), st.Autostart)

	// 卡片 3：常用操作 + 退出
	drawCard(memDC, gfx, rectT{cardX, sc(312), cardR, sc(492)}, cardRadius, borderW, pal)
	drawActionRow := func(id, label string, y int32) {
		rowRc := rectT{cardX + sc(4), y, cardR - sc(4), y + sc(32)}
		if id == pressID {
			fillRoundRect(memDC, gfx, rowRc, rowRadius, pal.press)
		} else if id == hoverID {
			fillRoundRect(memDC, gfx, rowRc, rowRadius, pal.hover)
		}
		texts = append(texts, textCmd{1, pal.text, label, rectT{pad, y, cr.Right - pad, y + sc(32)}, dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis})
		hits = append(hits, flyoutHit{id: id, rect: rowRc})
	}
	drawActionRow("selftest", "自检", sc(316))
	drawActionRow("logwin", "日志窗口", sc(349))
	drawActionRow("config", "打开配置文件", sc(382))
	drawActionRow("copy", "复制代理地址", sc(415))
	drawSep(memDC, gfx, pad, cr.Right-pad, sc(450), pal.sep)
	drawActionRow("quit", "退出", sc(454))

	if gfx != 0 {
		gdipDeleteGraphics.Call(gfx)
	}

	// 2) 文字图层（在 GDI+ 释放后再用 ClearType GDI 绘制，确保互不锁 DC）
	g32("SetBkMode").Call(memDC, 1) // TRANSPARENT
	fonts := [4]uintptr{
		makeFlyoutFont(12, 600, dpi),
		makeFlyoutFont(10, 400, dpi),
		makeFlyoutFont(9, 400, dpi),
		makeFlyoutFont(9, 600, dpi),
	}
	defer func() {
		for _, fn := range fonts {
			if fn != 0 {
				g32("DeleteObject").Call(fn)
			}
		}
	}()
	for _, tc := range texts {
		drawTextRect(memDC, fonts[tc.font], tc.color, tc.text, tc.rc, tc.flags)
	}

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

func drawSep(hdc, gfx uintptr, x1, x2, y int32, color uint32) {
	if gfx != 0 && x2 > x1 {
		var brush uintptr
		if r, _, _ := gdipCreateSolidFill.Call(uintptr(toARGB(color, 0xFF)), uintptr(unsafe.Pointer(&brush))); r == 0 && brush != 0 {
			gdipFillRectangleI.Call(gfx, brush, uintptr(x1), uintptr(y), uintptr(x2-x1), 1)
			gdipDeleteBrush.Call(brush)
			return
		}
	}
	rc := rectT{x1, y, x2, y + 1}
	b, _, _ := g32("CreateSolidBrush").Call(uintptr(color))
	u32("FillRect").Call(hdc, uintptr(unsafe.Pointer(&rc)), b)
	g32("DeleteObject").Call(b)
}

func drawCard(hdc, gfx uintptr, rc rectT, radius, borderW int32, pal flyoutPalette) {
	fillRoundRectBorder(hdc, gfx, rc, radius, borderW, pal.card, pal.cardBorder)
}

func drawCircle(hdc, gfx uintptr, rc rectT, color uint32) {
	w, h := rc.Right-rc.Left, rc.Bottom-rc.Top
	if w <= 0 || h <= 0 {
		return
	}
	if gfx != 0 {
		var brush uintptr
		if r, _, _ := gdipCreateSolidFill.Call(uintptr(toARGB(color, 0xFF)), uintptr(unsafe.Pointer(&brush))); r == 0 && brush != 0 {
			gdipFillEllipseI.Call(gfx, brush, uintptr(rc.Left), uintptr(rc.Top), uintptr(w), uintptr(h))
			gdipDeleteBrush.Call(brush)
			return
		}
	}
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

// roundRectPoints 生成 GDI+ GdipAddPathBeziersI 所需的 25 个控制点，用三次贝塞尔曲线逼近圆角矩形，
// 全整数坐标传参，无需 float32，可在任意 Windows 架构下通过 LazyProc.Call 抗锯齿绘制。
func roundRectPoints(rc rectT, radius int32) [25]pointT {
	w, h := rc.Right-rc.Left, rc.Bottom-rc.Top
	if radius > w/2 {
		radius = w / 2
	}
	if radius > h/2 {
		radius = h / 2
	}
	if radius < 1 {
		radius = 1
	}
	k := (radius * 55228) / 100000
	l, t, r, b := rc.Left, rc.Top, rc.Right, rc.Bottom
	return [25]pointT{
		{l + radius, t},
		{l + radius, t}, {r - radius, t}, {r - radius, t},
		{r - radius + k, t}, {r, t + radius - k}, {r, t + radius},
		{r, t + radius}, {r, b - radius}, {r, b - radius},
		{r, b - radius + k}, {r - radius + k, b}, {r - radius, b},
		{r - radius, b}, {l + radius, b}, {l + radius, b},
		{l + radius - k, b}, {l, b - radius + k}, {l, b - radius},
		{l, b - radius}, {l, t + radius}, {l, t + radius},
		{l, t + radius - k}, {l + radius - k, t}, {l + radius, t},
	}
}

func fillRoundRect(hdc, gfx uintptr, rc rectT, radius int32, color uint32) {
	w, h := rc.Right-rc.Left, rc.Bottom-rc.Top
	if w <= 0 || h <= 0 {
		return
	}
	if gfx != 0 {
		var brush, path uintptr
		if r, _, _ := gdipCreateSolidFill.Call(uintptr(toARGB(color, 0xFF)), uintptr(unsafe.Pointer(&brush))); r == 0 && brush != 0 {
			if pr, _, _ := gdipCreatePath.Call(0, uintptr(unsafe.Pointer(&path))); pr == 0 && path != 0 {
				pts := roundRectPoints(rc, radius)
				gdipAddPathBeziersI.Call(path, uintptr(unsafe.Pointer(&pts[0])), uintptr(len(pts)))
				gdipClosePathFigure.Call(path)
				gdipFillPath.Call(gfx, brush, path)
				gdipDeletePath.Call(path)
			}
			gdipDeleteBrush.Call(brush)
			return
		}
	}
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

func fillRoundRectBorder(hdc, gfx uintptr, rc rectT, radius, borderW int32, fillColor, borderColor uint32) {
	if borderW <= 0 {
		fillRoundRect(hdc, gfx, rc, radius, fillColor)
		return
	}
	fillRoundRect(hdc, gfx, rc, radius, borderColor)
	inner := rectT{rc.Left + borderW, rc.Top + borderW, rc.Right - borderW, rc.Bottom - borderW}
	if inner.Right > inner.Left && inner.Bottom > inner.Top {
		innerR := radius - borderW
		if innerR < 1 {
			innerR = 1
		}
		fillRoundRect(hdc, gfx, inner, innerR, fillColor)
	}
}

func drawSwitch(hdc, gfx uintptr, rc rectT, on bool, pal flyoutPalette, dpi uint32) {
	h := rc.Bottom - rc.Top
	if on {
		fillRoundRect(hdc, gfx, rc, h/2, pal.accent)
	} else {
		borderW := max(1, scaleDPI(1, dpi))
		fillRoundRectBorder(hdc, gfx, rc, h/2, borderW, pal.switchOffBg, pal.switchOffBorder)
	}
	pad := scaleDPI(3, dpi)
	d := h - 2*pad
	var thumbRc rectT
	if on {
		thumbRc = rectT{rc.Right - pad - d, rc.Top + pad, rc.Right - pad, rc.Top + pad + d}
		drawCircle(hdc, gfx, thumbRc, pal.thumb)
	} else {
		thumbRc = rectT{rc.Left + pad, rc.Top + pad, rc.Left + pad + d, rc.Top + pad + d}
		drawCircle(hdc, gfx, thumbRc, pal.switchOffThumb)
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
	case wmEraseBkgnd:
		return 1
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
	case wmDpiChanged:
		newDPI := uint32(wparam & 0xFFFF)
		fw.mu.Lock()
		fw.dpi = newDPI
		fw.mu.Unlock()
		if lparam != nil {
			r := (*rectT)(lparam)
			u32("SetWindowPos").Call(uintptr(hwnd), 0, uintptr(uint32(r.Left)), uintptr(uint32(r.Top)),
				uintptr(uint32(r.Right-r.Left)), uintptr(uint32(r.Bottom-r.Top)), 0x0014)
		}
		u32("InvalidateRect").Call(uintptr(hwnd), 0, 0)
		return 0
	case wmThemeChanged, wmSettingChg:
		fw.mu.Lock()
		fw.dark = systemThemeDark()
		fw.mu.Unlock()
		fw.applyDWM()
		u32("InvalidateRect").Call(uintptr(hwnd), 0, 0)
		return 0
	case wmAppQuit:
		u32("DestroyWindow").Call(uintptr(hwnd))
		u32("PostQuitMessage").Call(0)
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wparam, uintptr(lparam))
	return ret
}
