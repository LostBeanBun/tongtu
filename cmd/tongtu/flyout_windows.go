//go:build windows

package main

import (
	"context"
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
	"golang.org/x/sys/windows/registry"
)

// Windows 11 系统托盘快捷面板：左键或右键点击托盘图标时在任务栏上方弹出同一个操作面板，
// 采用 Win11 Fluent 分组卡片、DWM 系统圆角边框与阴影、4× 超采样 GDI+ 双三次抗锯齿绘制，
// 失焦与 Esc 自动收起；业务动作与 macOS 面板及日志窗口共用 start.go 注入的 windowActions。

const (
	wmPaint        = 0x000F
	wmEraseBkgnd   = 0x0014
	wmActivate     = 0x0006
	wmKeyDown      = 0x0100
	wmMouseMove    = 0x0200
	wmLButtonDown  = 0x0201
	wmLButtonUp    = 0x0202
	wmRButtonUp    = 0x0205
	wmMouseLeave   = 0x02A3
	wmSettingChg   = 0x001A
	wmAppToggle    = 0x8003
	wsPopup        = 0x80000000
	wsExTopMost    = 0x00000008
	wsExToolWindow = 0x00000080
	dtLeft         = 0x0000
	dtCenter       = 0x0001
	dtRight        = 0x0002
	dtVCenter      = 0x0004
	dtSingleLine   = 0x0020
	dtEndEllipsis  = 0x8000

	pixelFormat32bppARGB = 0x0026200A
)

type flyoutPalette struct {
	bg, card, cardBorder, hover, press, border, sep uint32
	text, muted, accent, accentHover, accentText    uint32
	switchOffBg, switchOffBorder, switchOffThumb    uint32
	thumb, dot                                      uint32
}

// systemAccentColor 读取 Windows 11 DWM 强调色（HKCU\Software\Microsoft\Windows\DWM\AccentColor，
// 注册表值为 0xAABBGGRR，低 24 位即 Win32 COLORREF 0x00BBGGRR）。
func systemAccentColor() (uint32, bool) {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\DWM`, registry.QUERY_VALUE)
	if err != nil {
		return 0, false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AccentColor")
	if err != nil {
		return 0, false
	}
	bgr := uint32(v) & 0x00FFFFFF
	if bgr == 0 {
		return 0, false
	}
	return bgr, true
}

func adjustAccentForTheme(bgr uint32, dark bool) (accent, hover, onText uint32) {
	r := int(bgr & 0xFF)
	g := int((bgr >> 8) & 0xFF)
	b := int((bgr >> 16) & 0xFF)
	lum := (299*r + 587*g + 114*b) / 1000
	if dark {
		// 深色模式下提亮过暗的强调色，保证在 #2B2B2B 卡片上有足够对比度（近似 WinUI AccentLight2）
		if lum < 145 {
			r = r + (255-r)*42/100
			g = g + (255-g)*42/100
			b = b + (255-b)*42/100
		}
		accent = uint32(r) | (uint32(g) << 8) | (uint32(b) << 16)
		hr := min(255, r+14)
		hg := min(255, g+14)
		hb := min(255, b+14)
		hover = uint32(hr) | (uint32(hg) << 8) | (uint32(hb) << 16)
		onText = 0x00141414
		return accent, hover, onText
	}
	// 浅色模式下略压深过亮的强调色，保证白色滑块与文字清晰
	if lum > 165 {
		r = r * 72 / 100
		g = g * 72 / 100
		b = b * 72 / 100
	}
	accent = uint32(r) | (uint32(g) << 8) | (uint32(b) << 16)
	hr := max(0, r-14)
	hg := max(0, g-14)
	hb := max(0, b-14)
	hover = uint32(hr) | (uint32(hg) << 8) | (uint32(hb) << 16)
	onText = 0x00FFFFFF
	return accent, hover, onText
}

func currentFlyoutPalette(dark bool, level windowStateLevel) flyoutPalette {
	var p flyoutPalette
	if dark {
		// Windows 11 Dark Fluent (BGR 0x00BBGGRR)
		p = flyoutPalette{
			bg:              0x00202020,
			card:            0x002B2B2B,
			cardBorder:      0x00373737,
			hover:           0x00363636,
			press:           0x003E3E3E,
			border:          0x003F3F3F,
			sep:             0x00363636,
			text:            0x00FFFFFF,
			muted:           0x00A8A8A8,
			accent:          0x00FFCD60, // #60CDFF
			accentHover:     0x00FFD77A,
			accentText:      0x00141414,
			switchOffBg:     0x002B2B2B,
			switchOffBorder: 0x009E9E9E,
			switchOffThumb:  0x00CFCFCF,
			thumb:           0x00141414,
		}
	} else {
		// Windows 11 Light Fluent (BGR 0x00BBGGRR)
		p = flyoutPalette{
			bg:              0x00F3F3F3,
			card:            0x00FBFBFB,
			cardBorder:      0x00E5E5E5,
			hover:           0x00EFEFEF,
			press:           0x00E5E5E5,
			border:          0x00D6D6D6,
			sep:             0x00E8E8E8,
			text:            0x001B1B1B,
			muted:           0x00606060,
			accent:          0x00C06700, // #0067C0
			accentHover:     0x00B05C00,
			accentText:      0x00FFFFFF,
			switchOffBg:     0x00F5F5F5,
			switchOffBorder: 0x008A8A8A,
			switchOffThumb:  0x005E5E5E,
			thumb:           0x00FFFFFF,
		}
	}
	if sysAccent, ok := systemAccentColor(); ok {
		acc, accHover, onTxt := adjustAccentForTheme(sysAccent, dark)
		p.accent, p.accentHover, p.accentText, p.thumb = acc, accHover, onTxt, onTxt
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
	gdiplus                     = windows.NewLazySystemDLL("gdiplus.dll")
	gdipStartup                 = gdiplus.NewProc("GdiplusStartup")
	gdipCreateFromHDC           = gdiplus.NewProc("GdipCreateFromHDC")
	gdipDeleteGraphics          = gdiplus.NewProc("GdipDeleteGraphics")
	gdipCreateBitmapFromScan0   = gdiplus.NewProc("GdipCreateBitmapFromScan0")
	gdipDisposeImage            = gdiplus.NewProc("GdipDisposeImage")
	gdipGetImageGraphicsContext = gdiplus.NewProc("GdipGetImageGraphicsContext")
	gdipGraphicsClear           = gdiplus.NewProc("GdipGraphicsClear")
	gdipSetSmoothingMode        = gdiplus.NewProc("GdipSetSmoothingMode")
	gdipSetPixelOffsetMode      = gdiplus.NewProc("GdipSetPixelOffsetMode")
	gdipSetInterpolationMode    = gdiplus.NewProc("GdipSetInterpolationMode")
	gdipDrawImageRectI          = gdiplus.NewProc("GdipDrawImageRectI")
	gdipCreateSolidFill         = gdiplus.NewProc("GdipCreateSolidFill")
	gdipDeleteBrush             = gdiplus.NewProc("GdipDeleteBrush")
	gdipFillEllipseI            = gdiplus.NewProc("GdipFillEllipseI")
	gdipFillRectangleI          = gdiplus.NewProc("GdipFillRectangleI")
	gdipCreatePath              = gdiplus.NewProc("GdipCreatePath")
	gdipDeletePath              = gdiplus.NewProc("GdipDeletePath")
	gdipAddPathBeziersI         = gdiplus.NewProc("GdipAddPathBeziersI")
	gdipClosePathFigure         = gdiplus.NewProc("GdipClosePathFigure")
	gdipFillPath                = gdiplus.NewProc("GdipFillPath")

	shcore            = windows.NewLazySystemDLL("shcore.dll")
	procGetDpiMonitor = shcore.NewProc("GetDpiForMonitor")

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

// ssCanvas 是 4×/2× 超采样 GDI+ 离屏矢量画布：
// 所有圆角、1px 细边框、胶囊开关和圆点都在高分辨率整数坐标下绘制（贝塞尔控制点误差 <0.08%），
// 最后经 HighQualityBicubic 下采样回屏幕 DC，彻底消除圆角毛刺与棱角。
type ssCanvas struct {
	scale int32
	bmp   uintptr
	gfx   uintptr
}

func newSSCanvas(w, h int32, dpi uint32, bg uint32) *ssCanvas {
	if !ensureGdiplus() || w <= 0 || h <= 0 {
		return nil
	}
	scale := int32(4)
	if dpi > 144 {
		scale = 2
	}
	var bmp, gfx uintptr
	if r, _, _ := gdipCreateBitmapFromScan0.Call(
		uintptr(w*scale), uintptr(h*scale), 0, pixelFormat32bppARGB, 0, uintptr(unsafe.Pointer(&bmp)),
	); r != 0 || bmp == 0 {
		return nil
	}
	if r, _, _ := gdipGetImageGraphicsContext.Call(bmp, uintptr(unsafe.Pointer(&gfx))); r != 0 || gfx == 0 {
		gdipDisposeImage.Call(bmp)
		return nil
	}
	gdipSetSmoothingMode.Call(gfx, 4)   // SmoothingModeHighQuality / AntiAlias
	gdipSetPixelOffsetMode.Call(gfx, 4) // PixelOffsetModeHalf
	gdipGraphicsClear.Call(gfx, uintptr(toARGB(bg, 0xFF)))
	return &ssCanvas{scale: scale, bmp: bmp, gfx: gfx}
}

func (c *ssCanvas) flushToDC(hdc uintptr, x, y, w, h int32) {
	if c == nil {
		return
	}
	var dst uintptr
	if r, _, _ := gdipCreateFromHDC.Call(hdc, uintptr(unsafe.Pointer(&dst))); r == 0 && dst != 0 {
		gdipSetInterpolationMode.Call(dst, 7) // InterpolationModeHighQualityBicubic
		gdipSetPixelOffsetMode.Call(dst, 4)   // PixelOffsetModeHalf
		gdipDrawImageRectI.Call(dst, c.bmp, uintptr(x), uintptr(y), uintptr(w), uintptr(h))
		gdipDeleteGraphics.Call(dst)
	}
}

func (c *ssCanvas) close() {
	if c == nil {
		return
	}
	if c.gfx != 0 {
		gdipDeleteGraphics.Call(c.gfx)
		c.gfx = 0
	}
	if c.bmp != 0 {
		gdipDisposeImage.Call(c.bmp)
		c.bmp = 0
	}
}

func (c *ssCanvas) fillRoundRect(rc rectT, radius int32, color uint32) {
	if c == nil || rc.Right <= rc.Left || rc.Bottom <= rc.Top {
		return
	}
	s := c.scale
	scaled := rectT{rc.Left * s, rc.Top * s, rc.Right * s, rc.Bottom * s}
	var brush, path uintptr
	if r, _, _ := gdipCreateSolidFill.Call(uintptr(toARGB(color, 0xFF)), uintptr(unsafe.Pointer(&brush))); r == 0 && brush != 0 {
		if pr, _, _ := gdipCreatePath.Call(0, uintptr(unsafe.Pointer(&path))); pr == 0 && path != 0 {
			pts := roundRectPoints(scaled, radius*s)
			gdipAddPathBeziersI.Call(path, uintptr(unsafe.Pointer(&pts[0])), uintptr(len(pts)))
			gdipClosePathFigure.Call(path)
			gdipFillPath.Call(c.gfx, brush, path)
			gdipDeletePath.Call(path)
		}
		gdipDeleteBrush.Call(brush)
	}
}

func (c *ssCanvas) fillRoundRectBorder(rc rectT, radius, borderW int32, fillColor, borderColor uint32) {
	if c == nil {
		return
	}
	if borderW <= 0 {
		c.fillRoundRect(rc, radius, fillColor)
		return
	}
	s := c.scale
	bw := borderW * s
	if borderW == 1 && s >= 4 {
		// 4× 超采样下用 3px（等效 0.75px 光学细线），呈现 WinUI 3 原生纤细描边质感
		bw = 3
	}
	outer := rectT{rc.Left * s, rc.Top * s, rc.Right * s, rc.Bottom * s}
	inner := rectT{outer.Left + bw, outer.Top + bw, outer.Right - bw, outer.Bottom - bw}
	outerR := radius * s
	innerR := outerR - bw
	if innerR < 1 {
		innerR = 1
	}
	drawScaledPath := func(r rectT, rad int32, color uint32) {
		if r.Right <= r.Left || r.Bottom <= r.Top {
			return
		}
		var brush, path uintptr
		if res, _, _ := gdipCreateSolidFill.Call(uintptr(toARGB(color, 0xFF)), uintptr(unsafe.Pointer(&brush))); res == 0 && brush != 0 {
			if pr, _, _ := gdipCreatePath.Call(0, uintptr(unsafe.Pointer(&path))); pr == 0 && path != 0 {
				pts := roundRectPoints(r, rad)
				gdipAddPathBeziersI.Call(path, uintptr(unsafe.Pointer(&pts[0])), uintptr(len(pts)))
				gdipClosePathFigure.Call(path)
				gdipFillPath.Call(c.gfx, brush, path)
				gdipDeletePath.Call(path)
			}
			gdipDeleteBrush.Call(brush)
		}
	}
	drawScaledPath(outer, outerR, borderColor)
	drawScaledPath(inner, innerR, fillColor)
}

func (c *ssCanvas) drawCircle(rc rectT, color uint32) {
	if c == nil || rc.Right <= rc.Left || rc.Bottom <= rc.Top {
		return
	}
	s := c.scale
	w := (rc.Right - rc.Left) * s
	h := (rc.Bottom - rc.Top) * s
	var brush uintptr
	if r, _, _ := gdipCreateSolidFill.Call(uintptr(toARGB(color, 0xFF)), uintptr(unsafe.Pointer(&brush))); r == 0 && brush != 0 {
		gdipFillEllipseI.Call(c.gfx, brush, uintptr(rc.Left*s), uintptr(rc.Top*s), uintptr(w), uintptr(h))
		gdipDeleteBrush.Call(brush)
	}
}

func (c *ssCanvas) drawSep(x1, x2, y int32, color uint32) {
	if c == nil || x2 <= x1 {
		return
	}
	s := c.scale
	thick := s
	if s >= 4 {
		thick = 3
	}
	var brush uintptr
	if r, _, _ := gdipCreateSolidFill.Call(uintptr(toARGB(color, 0xFF)), uintptr(unsafe.Pointer(&brush))); r == 0 && brush != 0 {
		gdipFillRectangleI.Call(c.gfx, brush, uintptr(x1*s), uintptr(y*s), uintptr((x2-x1)*s), uintptr(thick))
		gdipDeleteBrush.Call(brush)
	}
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
	modalCount atomic.Int32
}

var fw = &flyoutWindow{ready: make(chan struct{})}
var flyoutClassPtr = utf16Ptr("TongtuFlyoutWindow")

func prepareFlyout() error            { return fw.ensure() }
func toggleFlyout() error             { return fw.toggle() }
func setFlyoutStatus(st windowStatus) { fw.setStatus(st) }

func (f *flyoutWindow) ensure() error {
	f.once.Do(func() { go f.loop() })
	<-f.ready
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.err
}

// toggle 通过 PostMessageW 切到面板自身的消息循环线程执行显示/隐藏与 SetForegroundWindow，
// 避免从 fyne.io/systray 线程跨线程切换焦点导致右键点击或折叠托盘区内偶发失灵。
func (f *flyoutWindow) toggle() error {
	if err := f.ensure(); err != nil {
		return err
	}
	f.mu.Lock()
	h := f.hwnd
	f.mu.Unlock()
	if h == 0 {
		return syscall.EINVAL
	}
	u32("PostMessageW").Call(uintptr(h), wmAppToggle, 0, 0)
	return nil
}

func (f *flyoutWindow) toggleOnThread() {
	f.mu.Lock()
	h := f.hwnd
	recentlyHidden := !f.autoHideAt.IsZero() && time.Since(f.autoHideAt) < 350*time.Millisecond
	if recentlyHidden {
		f.autoHideAt = time.Time{}
	}
	f.mu.Unlock()
	if h == 0 {
		return
	}
	if r, _, _ := u32("IsWindowVisible").Call(uintptr(h)); r != 0 {
		procShowWindow.Call(uintptr(h), swHide)
		return
	}
	if recentlyHidden {
		return
	}
	f.positionAndShow()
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
	flyoutBaseH = 536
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
	work, dpi := monitorWorkAreaAndDPI(pt, h)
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
	// 先在不可见状态下定位并缩放，再 ShowWindow + UpdateWindow 立即同步绘出首帧，杜绝黑框闪烁。
	const (
		swpNoZOrder   = 0x0004
		swpNoActivate = 0x0010
	)
	u32("SetWindowPos").Call(uintptr(h), 0, uintptr(x), uintptr(y), uintptr(w), uintptr(ht), swpNoZOrder|swpNoActivate)
	u32("InvalidateRect").Call(uintptr(h), 0, 0)
	procShowWindow.Call(uintptr(h), swShow)
	u32("UpdateWindow").Call(uintptr(h))
	u32("SetForegroundWindow").Call(uintptr(h))
}

type monitorInfoT struct {
	Size    uint32
	Monitor rectT
	Work    rectT
	Flags   uint32
}

func monitorWorkAreaAndDPI(pt pointT, fallbackHwnd windows.Handle) (rectT, uint32) {
	dpi := windowDPI(fallbackHwnd)
	if pMon := u32("MonitorFromPoint"); pMon.Find() == nil {
		// pt 按值传入 64 位 POINT（X 低 32 位，Y 高 32 位）
		packed := uintptr(uint32(pt.X)) | (uintptr(uint32(pt.Y)) << 32)
		if hMon, _, _ := pMon.Call(packed, 2); hMon != 0 {
			if procGetDpiMonitor.Find() == nil {
				var dx, dy uint32
				if r, _, _ := procGetDpiMonitor.Call(hMon, 0, uintptr(unsafe.Pointer(&dx)), uintptr(unsafe.Pointer(&dy))); r == 0 && dx >= 72 {
					dpi = dx
				}
			}
			var mi monitorInfoT
			mi.Size = uint32(unsafe.Sizeof(mi))
			if r, _, _ := u32("GetMonitorInfoW").Call(hMon, uintptr(unsafe.Pointer(&mi))); r != 0 {
				return mi.Work, dpi
			}
		}
	}
	var rc rectT
	u32("SystemParametersInfoW").Call(0x0030, 0, uintptr(unsafe.Pointer(&rc)), 0)
	return rc, dpi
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
	round := int32(2) // DWMWCP_ROUND（Windows 11 原生 8dp 抗锯齿圆角与柔和投影）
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

	// 使用 4×/2× 超采样离屏画布绘制全部矢量控件，彻底消除圆角与圆形边缘毛刺。
	ss := newSSCanvas(w, h, dpi, pal.bg)
	if ss == nil {
		bgBrush, _, _ := g32("CreateSolidBrush").Call(uintptr(pal.bg))
		u32("FillRect").Call(memDC, uintptr(unsafe.Pointer(&cr)), bgBrush)
		g32("DeleteObject").Call(bgBrush)
	}

	cardX := sc(12)
	cardR := cr.Right - sc(12)
	pad := sc(22)
	cardRadius := sc(8)
	rowRadius := sc(6)
	borderW := max(1, sc(1))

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
	drawSwitchSS(memDC, ss, masterRc, !st.Paused, hoverID == "master", pal, dpi)
	hits = append(hits, flyoutHit{id: "master", rect: masterRc})

	// 运行状态点 + 状态词 + 摘要行
	dotRc := rectT{sc(16), sc(44), sc(24), sc(52)}
	drawCircleSS(memDC, ss, dotRc, pal.dot)
	stateTxt := st.State
	if stateTxt == "" {
		stateTxt = "运行中"
	}
	texts = append(texts,
		textCmd{2, pal.muted, stateTxt, rectT{sc(30), sc(40), cr.Right - sc(16), sc(56)}, dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis},
		textCmd{2, pal.muted, statusSummaryLine(st), rectT{sc(16), sc(56), cr.Right - sc(16), sc(73)}, dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis},
	)

	// 卡片 1：核心模式（系统代理、无 SNI 反代）
	drawCardSS(memDC, ss, rectT{cardX, sc(80), cardR, sc(160)}, cardRadius, borderW, pal)
	drawToggleRow := func(id, label string, y int32, on bool) {
		rowRc := rectT{cardX + sc(4), y, cardR - sc(4), y + sc(35)}
		if id == pressID {
			fillRoundRectSS(memDC, ss, rowRc, rowRadius, pal.press)
		} else if id == hoverID {
			fillRoundRectSS(memDC, ss, rowRc, rowRadius, pal.hover)
		}
		texts = append(texts, textCmd{1, pal.text, label, rectT{pad, y, cr.Right - pad - sc(48), y + sc(35)}, dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis})
		swRc := rectT{cr.Right - pad - sc(40), y + sc(8), cr.Right - pad, y + sc(28)}
		drawSwitchSS(memDC, ss, swRc, on, id == hoverID, pal, dpi)
		hits = append(hits, flyoutHit{id: id, rect: rowRc})
	}
	drawToggleRow(uiIDSys, "系统代理", sc(84), st.onOf(uiIDSys))
	drawToggleRow(uiIDMITM, "无 SNI 反代", sc(121), st.onOf(uiIDMITM))

	// 卡片 2：加速服务 + 开机自启
	drawCardSS(memDC, ss, rectT{cardX, sc(168), cardR, sc(304)}, cardRadius, borderW, pal)
	texts = append(texts, textCmd{3, pal.muted, "加速服务", rectT{pad, sc(173), cr.Right - pad, sc(191)}, dtLeft | dtVCenter | dtSingleLine})
	drawToggleRow("steam", "加速 Steam", sc(191), slices.Contains(st.Services, "steam"))
	drawToggleRow("github", "加速 GitHub", sc(227), slices.Contains(st.Services, "github"))
	drawSepSS(memDC, ss, pad, cr.Right-pad, sc(264), pal.sep)
	drawToggleRow("autostart", "开机自启", sc(266), st.Autostart)

	// 卡片 3：常用操作 + 退出
	drawCardSS(memDC, ss, rectT{cardX, sc(312), cardR, sc(524)}, cardRadius, borderW, pal)
	drawActionRow := func(id, label string, y int32) {
		rowRc := rectT{cardX + sc(4), y, cardR - sc(4), y + sc(32)}
		if id == pressID {
			fillRoundRectSS(memDC, ss, rowRc, rowRadius, pal.press)
		} else if id == hoverID {
			fillRoundRectSS(memDC, ss, rowRc, rowRadius, pal.hover)
		}
		texts = append(texts, textCmd{1, pal.text, label, rectT{pad, y, cr.Right - pad, y + sc(32)}, dtLeft | dtVCenter | dtSingleLine | dtEndEllipsis})
		hits = append(hits, flyoutHit{id: id, rect: rowRc})
	}
	selfTestLabel := "自检"
	if f.selfTest.Load() {
		selfTestLabel = "自检中…"
	}
	drawActionRow("selftest", selfTestLabel, sc(316))
	drawActionRow("logwin", "日志窗口", sc(349))
	drawActionRow("config", "打开配置文件", sc(382))
	drawActionRow("copy", "复制代理地址", sc(415))
	drawActionRow("update", "检查更新", sc(448))
	drawSepSS(memDC, ss, pad, cr.Right-pad, sc(482), pal.sep)
	drawActionRow("quit", "退出", sc(486))

	if ss != nil {
		ss.flushToDC(memDC, 0, 0, w, h)
		ss.close()
	}

	// 文字图层（原生 1× ClearType 渲染，字形锐利清晰）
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

func drawSepSS(hdc uintptr, ss *ssCanvas, x1, x2, y int32, color uint32) {
	if ss != nil {
		ss.drawSep(x1, x2, y, color)
		return
	}
	rc := rectT{x1, y, x2, y + 1}
	b, _, _ := g32("CreateSolidBrush").Call(uintptr(color))
	u32("FillRect").Call(hdc, uintptr(unsafe.Pointer(&rc)), b)
	g32("DeleteObject").Call(b)
}

func drawCardSS(hdc uintptr, ss *ssCanvas, rc rectT, radius, borderW int32, pal flyoutPalette) {
	if ss != nil {
		ss.fillRoundRectBorder(rc, radius, borderW, pal.card, pal.cardBorder)
		return
	}
	fillRoundRectGDI(hdc, rc, radius, pal.card)
}

func drawCircleSS(hdc uintptr, ss *ssCanvas, rc rectT, color uint32) {
	if ss != nil {
		ss.drawCircle(rc, color)
		return
	}
	b, _, _ := g32("CreateSolidBrush").Call(uintptr(color))
	pen, _, _ := g32("CreatePen").Call(5, 0, 0)
	oldB, _, _ := g32("SelectObject").Call(hdc, b)
	oldP, _, _ := g32("SelectObject").Call(hdc, pen)
	g32("Ellipse").Call(hdc, uintptr(rc.Left), uintptr(rc.Top), uintptr(rc.Right), uintptr(rc.Bottom))
	g32("SelectObject").Call(hdc, oldB)
	g32("SelectObject").Call(hdc, oldP)
	g32("DeleteObject").Call(b)
	g32("DeleteObject").Call(pen)
}

// roundRectPoints 生成 GDI+ GdipAddPathBeziersI 所需的 25 个控制点，用三次贝塞尔曲线逼近圆角矩形，
// 在 4× 超采样下使用四舍五入句柄系数（0.552285），圆弧拟合误差低于 0.08%。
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
	k := (radius*552285 + 500000) / 1000000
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

func fillRoundRectSS(hdc uintptr, ss *ssCanvas, rc rectT, radius int32, color uint32) {
	if ss != nil {
		ss.fillRoundRect(rc, radius, color)
		return
	}
	fillRoundRectGDI(hdc, rc, radius, color)
}

func fillRoundRectGDI(hdc uintptr, rc rectT, radius int32, color uint32) {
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

// drawSwitchSS 按 Windows 11 WinUI 3 ToggleSwitch 规范绘制：
// 40×20dp 胶囊轨道、12dp 圆形滑块（悬停态柔和放大至 14dp）、系统强调色填充。
func drawSwitchSS(hdc uintptr, ss *ssCanvas, rc rectT, on, hovered bool, pal flyoutPalette, dpi uint32) {
	h := rc.Bottom - rc.Top
	if on {
		trackColor := pal.accent
		if hovered {
			trackColor = pal.accentHover
		}
		fillRoundRectSS(hdc, ss, rc, h/2, trackColor)
	} else {
		borderW := max(1, scaleDPI(1, dpi))
		bg := pal.switchOffBg
		if hovered {
			bg = pal.hover
		}
		if ss != nil {
			ss.fillRoundRectBorder(rc, h/2, borderW, bg, pal.switchOffBorder)
		} else {
			fillRoundRectGDI(hdc, rc, h/2, bg)
		}
	}
	pad := scaleDPI(4, dpi)
	if hovered && pad > scaleDPI(3, dpi) {
		pad = scaleDPI(3, dpi)
	}
	d := h - 2*pad
	var thumbRc rectT
	if on {
		thumbRc = rectT{rc.Right - pad - d, rc.Top + pad, rc.Right - pad, rc.Top + pad + d}
		drawCircleSS(hdc, ss, thumbRc, pal.thumb)
	} else {
		thumbRc = rectT{rc.Left + pad, rc.Top + pad, rc.Left + pad + d, rc.Top + pad + d}
		drawCircleSS(hdc, ss, thumbRc, pal.switchOffThumb)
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

func (f *flyoutWindow) modalBox(title, msg string, flags uint32) int32 {
	f.modalCount.Add(1)
	defer f.modalCount.Add(-1)
	return messageBox(title, msg, flags)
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
		go func() { _ = showLogWindow() }()
	case "config":
		f.hide()
		go func() {
			if act.OpenConfig != nil {
				if err := act.OpenConfig(); err != nil {
					messageBox("通途 Tongtu — 打开配置文件失败", err.Error(), mbOK|mbIconError)
				}
			}
		}()
	case "copy":
		f.hide()
		go func() {
			if act.CopyAddr != nil {
				if err := act.CopyAddr(); err != nil {
					messageBox("通途 Tongtu — 复制代理地址", err.Error(), mbOK|mbIconError)
				}
			}
		}()
	case "update":
		f.hide()
		if act.CheckUpdate != nil {
			go act.CheckUpdate()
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
		f.modalBox("通途 Tongtu — 操作失败", err.Error(), mbOK|mbIconError)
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
			f.modalCount.Add(1)
			ok, cerr := act.EnsureCert()
			f.modalCount.Add(-1)
			if cerr != nil {
				slog.Warn("安装根证书失败", "err", cerr)
				f.modalBox("通途 Tongtu — 安装根证书失败", cerr.Error(), mbOK|mbIconError)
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
		f.modalBox("通途 Tongtu — 操作失败", err.Error(), mbOK|mbIconError)
	}
	if act.Refresh != nil {
		act.Refresh()
	}
}

func (f *flyoutWindow) runSelfTest(act windowActions) {
	if act.SelfTest == nil || !f.selfTest.CompareAndSwap(false, true) {
		return
	}
	defer func() {
		f.selfTest.Store(false)
		f.mu.Lock()
		h := f.hwnd
		f.mu.Unlock()
		if h != 0 {
			u32("InvalidateRect").Call(uintptr(h), 0, 0)
		}
	}()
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
	case wmAppToggle:
		fw.toggleOnThread()
		return 0
	case wmActivate:
		if wparam&0xFFFF == 0 && fw.modalCount.Load() == 0 {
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
	case wmRButtonUp:
		return 0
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
		fw.hoverID = hit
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
