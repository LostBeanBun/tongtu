//go:build windows

package main

import (
	"context"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"tongtu/internal/clipboard"
)

const (
	hasLogWindow = true
	swHide       = 0
)

var (
	user32         = windows.NewLazySystemDLL("user32.dll")
	gdi32          = windows.NewLazySystemDLL("gdi32.dll")
	procShowWindow = user32.NewProc("ShowWindow")
)

func u32(name string) *windows.LazyProc { return user32.NewProc(name) }
func g32(name string) *windows.LazyProc { return gdi32.NewProc(name) }

const (
	wmSize, wmClose, wmQueryEndSession, wmEndSession     = 0x0005, 0x0010, 0x0011, 0x0016
	wmSetFont, wmCommand, wmVScroll, wmCtlColorEdit      = 0x0030, 0x0111, 0x0115, 0x0133
	wmCtlColorStatic, wmPowerBroadcast, wmDpiChanged     = 0x0138, 0x0218, 0x02E0
	wmThemeChanged, wmContextMenu, wmCopy, wmGetMinMax   = 0x031A, 0x007B, 0x0301, 0x0024
	wmDrawItem                                           = 0x002B
	bsOwnerDraw                                          = 0x0000000B
	odsSelected, odsDisabled                             = 0x0001, 0x0004
	wmAppQuit, wmAppLog                                  = 0x8001, 0x8002
	emSetSel, emReplaceSel, emSetLimitText, emGetTextLen = 0x00B1, 0x00C2, 0x00C5, 0x000E
	wsOverlappedWindow, wsChild, wsVisible               = 0x00CF0000, 0x40000000, 0x10000000
	wsVScroll, wsTabStop, wsClipChildren                 = 0x00200000, 0x00010000, 0x02000000
	esMultiline, esAutoVScroll, esReadOnly               = 0x0004, 0x0040, 0x0800
	swShow, swRestore, sbBot, cwUseDefault               = 5, 9, 7, 0x80000000
	tpmRightButton, tpmReturnCmd, mfString, mfSep        = 0x0002, 0x0100, 0x0000, 0x0800
	pbtResumeCrit, pbtResumeSusp, pbtResumeAuto          = 0x0006, 0x0007, 0x0012
	idBtnSys                                             = 101
	windowMaxBytes                                       = 256 << 10
)

type pointT struct{ X, Y int32 }
type rectT struct{ Left, Top, Right, Bottom int32 }
type wndClassExT struct {
	Size, Style                        uint32
	WndProc                            uintptr
	ClsExtra, WndExtra                 int32
	Instance, Icon, Cursor, Background windows.Handle
	MenuName, ClassName                *uint16
	IconSm                             windows.Handle
}
type msgT struct {
	Wnd     windows.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      pointT
	Private uint32
}

var (
	classNamePtr, windowTitlePtr = utf16Ptr("TongtuLogWindow"), utf16Ptr("通途 Tongtu")
	staticClass, buttonClass     = utf16Ptr("STATIC"), utf16Ptr("BUTTON")
	editClass                    = utf16Ptr("EDIT")
	procSendMessageW             = u32("SendMessageW")
	procDefWindowProcW           = u32("DefWindowProcW")
	procDwmSetWindowAttr         = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
	procUxthemeSetWindowTheme    = windows.NewLazySystemDLL("uxtheme.dll").NewProc("SetWindowTheme")
)

type logWindow struct {
	once                   sync.Once
	ready                  chan struct{}
	mu                     sync.Mutex
	lines                  []logLine
	lineBytes              int
	pendingLines           []logLine
	pendingFull            bool
	logPosted              bool
	status                 windowStatus
	hwnd, edit, lbl        windows.Handle
	btns                   [6]windows.Handle
	bgBrush, cardBrush     uintptr
	textColor, bgColor, cB uint32
	dark                   bool
	font                   uintptr
	dpi                    uint32
	cardRc                 rectT
	btnLabels              [6]string
	btnActive              [6]bool
	pendingMode            string
	selfTesting, pauseBusy bool
	err                    error
}

var lw = &logWindow{ready: make(chan struct{})}

func logDisplay() logSink                { return lw }
func showLogWindow() error               { return lw.show() }
func trayLeftClick() error               { return toggleFlyout() }
func prepareLogWindow() error            { _ = prepareFlyout(); return lw.ensure() }
func toggleLogWindow() error             { return lw.toggle() }
func setWindowStatus(st windowStatus)    { lw.setStatus(st); setFlyoutStatus(st) }
func scaleDPI(v int32, dpi uint32) int32 { return v * int32(dpi) / 96 }
func utf16Ptr(s string) *uint16          { p, _ := windows.UTF16PtrFromString(s); return p }

func systemThemeDark() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AppsUseLightTheme")
	return err == nil && v == 0
}

func enableDarkMenus() {
	dll, err := windows.LoadDLL("uxtheme.dll")
	if err != nil {
		return
	}
	defer dll.Release()
	if p, err := dll.FindProcByOrdinal(135); err == nil {
		p.Call(1)
	}
	if p, err := dll.FindProcByOrdinal(136); err == nil {
		p.Call()
	}
}

func setDPIAware() {
	if p := u32("SetProcessDpiAwarenessContext"); p.Find() == nil {
		if r, _, _ := p.Call(^uintptr(3)); r != 0 {
			return
		}
	}
	if p := u32("SetProcessDPIAware"); p.Find() == nil {
		p.Call()
	}
}

func windowDPI(hwnd windows.Handle) uint32 {
	if p := u32("GetDpiForWindow"); p.Find() == nil && hwnd != 0 {
		if r, _, _ := p.Call(uintptr(hwnd)); r >= 72 {
			return uint32(r)
		}
	}
	if p := u32("GetDpiForSystem"); p.Find() == nil {
		if r, _, _ := p.Call(); r >= 72 {
			return uint32(r)
		}
	}
	return 96
}

func (w *logWindow) Write(p []byte) (int, error) {
	var lines []logLine
	for _, s := range strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(p), "\r\n", "\n"), "\n"), "\n") {
		lines = append(lines, logLine{Spans: []logSpan{{Style: styleText, Text: s}}})
	}
	w.addLines(lines)
	return len(p), nil
}

func (w *logWindow) addSummary(title string, rows []summaryRow) {
	if lines := renderSummary(title, rows); len(lines) > 0 {
		w.addLines(append([]logLine{{}}, lines...))
	}
}

func (w *logWindow) recentText(n int) string {
	w.mu.Lock()
	lines := append([]logLine(nil), w.lines...)
	w.mu.Unlock()
	return formatRecentLines(lines, n)
}

func formatRecentLines(lines []logLine, n int) string {
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.plain())
		b.WriteByte('\n')
	}
	return b.String()
}

// size 返回这一行占用的近似字节数（含换行），用于界面的行数 / 体积上限。
func (l logLine) size() int {
	n := 2
	for _, s := range l.Spans {
		n += len(s.Text)
	}
	return n
}

func (w *logWindow) addLines(lines []logLine) {
	if len(lines) == 0 {
		return
	}
	w.mu.Lock()
	for _, l := range lines {
		w.lines = append(w.lines, l)
		w.lineBytes += l.size()
	}
	cut := 0
	for w.lineBytes > windowMaxBytes && cut < len(w.lines) {
		w.lineBytes -= w.lines[cut].size()
		cut++
	}
	if cut > 0 {
		w.lines = append([]logLine(nil), w.lines[cut:]...)
		w.pendingFull = true
		w.pendingLines = nil
	} else if !w.pendingFull {
		w.pendingLines = append(w.pendingLines, lines...)
	}
	hwnd := w.hwnd
	shouldPost := hwnd != 0 && !w.logPosted
	if shouldPost {
		w.logPosted = true
	}
	w.mu.Unlock()
	if shouldPost {
		u32("PostMessageW").Call(uintptr(hwnd), wmAppLog, 0, 0)
	}
}

// flushPendingLogs 在窗口消息循环线程内批量把新增日志刷入 EDIT 控件，
// 避免跨线程同步 SendMessageW 造成乱序或在右键菜单期间阻塞其他 goroutine。
func (w *logWindow) flushPendingLogs() {
	w.mu.Lock()
	w.logPosted = false
	edit := w.edit
	full := w.pendingFull
	pending := w.pendingLines
	w.pendingFull = false
	w.pendingLines = nil
	w.mu.Unlock()
	if edit == 0 {
		return
	}
	if full {
		w.renderAll()
		return
	}
	if len(pending) == 0 {
		return
	}
	var b strings.Builder
	for _, l := range pending {
		b.WriteString(l.plain())
		b.WriteString("\r\n")
	}
	n, _, _ := procSendMessageW.Call(uintptr(edit), emGetTextLen, 0, 0)
	procSendMessageW.Call(uintptr(edit), emSetSel, n, n)
	if p := utf16Ptr(b.String()); p != nil {
		procSendMessageW.Call(uintptr(edit), emReplaceSel, 0, uintptr(unsafe.Pointer(p)))
	}
	procSendMessageW.Call(uintptr(edit), wmVScroll, sbBot, 0)
}

func (w *logWindow) renderAll() {
	w.mu.Lock()
	edit := w.edit
	lines := append([]logLine(nil), w.lines...)
	w.mu.Unlock()
	if edit == 0 {
		return
	}
	text := formatRecentLines(lines, 0)
	if text == "" {
		text = uiEmptyHint + "\r\n"
	} else {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if p := utf16Ptr(text); p != nil {
		u32("SetWindowTextW").Call(uintptr(edit), uintptr(unsafe.Pointer(p)))
	}
	procSendMessageW.Call(uintptr(edit), wmVScroll, sbBot, 0)
}

func (w *logWindow) setStatus(st windowStatus) {
	w.applyStatus(st, false)
}

func (w *logWindow) applyStatus(st windowStatus, force bool) {
	w.mu.Lock()
	if !force && w.status.key() == st.key() {
		w.mu.Unlock()
		return
	}
	w.status = st
	hwnd, lbl, btns, testing := w.hwnd, w.lbl, w.btns, w.selfTesting
	w.mu.Unlock()
	if hwnd == 0 {
		return
	}
	if lbl != 0 {
		msg := st.Title + " · " + st.State
		if len(st.Detail) > 0 {
			msg += "  (" + strings.Join(st.Detail, " · ") + ")"
		}
		if p := utf16Ptr(msg); p != nil {
			u32("SetWindowTextW").Call(uintptr(lbl), uintptr(unsafe.Pointer(p)))
		}
	}
	mark := func(on bool, s string) string {
		if on {
			return "● " + s
		}
		return "○ " + s
	}
	labels := [6]string{mark(st.onOf(uiIDSys), "系统代理"), mark(st.onOf(uiIDMITM), "无SNI反代"), "自检", "暂停", "配置", "清空"}
	active := [6]bool{st.onOf(uiIDSys), st.onOf(uiIDMITM), false, st.Paused, false, false}
	if testing {
		labels[2] = "自检中…"
	}
	if st.Paused {
		labels[3] = "恢复"
	}
	w.mu.Lock()
	w.btnLabels = labels
	w.btnActive = active
	w.mu.Unlock()
	setTxt := u32("SetWindowTextW")
	inv := u32("InvalidateRect")
	for i, b := range btns {
		if b != 0 {
			if p := utf16Ptr(labels[i]); p != nil {
				setTxt.Call(uintptr(b), uintptr(unsafe.Pointer(p)))
			}
			inv.Call(uintptr(b), 0, 0)
		}
	}
}

func setBtnEnabled(btn windows.Handle, on bool) {
	if btn == 0 {
		return
	}
	var v uintptr
	if on {
		v = 1
	}
	u32("EnableWindow").Call(uintptr(btn), v)
	u32("InvalidateRect").Call(uintptr(btn), 0, 0)
}

func setBtnState(btn windows.Handle, on bool, text string) {
	if btn == 0 {
		return
	}
	lw.mu.Lock()
	for i, h := range lw.btns {
		if h == btn {
			lw.btnLabels[i] = text
			break
		}
	}
	lw.mu.Unlock()
	setBtnEnabled(btn, on)
	if p := utf16Ptr(text); p != nil {
		u32("SetWindowTextW").Call(uintptr(btn), uintptr(unsafe.Pointer(p)))
	}
	u32("InvalidateRect").Call(uintptr(btn), 0, 0)
}

func (w *logWindow) ensure() error {
	w.once.Do(func() { go w.loop() })
	<-w.ready
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

func (w *logWindow) show() error {
	if err := w.ensure(); err != nil {
		return err
	}
	w.mu.Lock()
	h := w.hwnd
	w.mu.Unlock()
	if h == 0 {
		return syscall.EINVAL
	}
	procShowWindow.Call(uintptr(h), swShow)
	if iconic, _, _ := u32("IsIconic").Call(uintptr(h)); iconic != 0 {
		procShowWindow.Call(uintptr(h), swRestore)
	}
	u32("SetForegroundWindow").Call(uintptr(h))
	return nil
}

func (w *logWindow) toggle() error {
	w.mu.Lock()
	h := w.hwnd
	w.mu.Unlock()
	if h != 0 {
		if r, _, _ := u32("IsWindowVisible").Call(uintptr(h)); r != 0 {
			procShowWindow.Call(uintptr(h), swHide)
			return nil
		}
	}
	return w.show()
}

func (w *logWindow) loop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	err := w.create()
	w.mu.Lock()
	w.err = err
	dpi := w.dpi
	st := w.status
	w.mu.Unlock()
	if err == nil {
		w.applyFont(dpi)
		w.layout()
		w.renderAll()
		w.applyStatus(st, true)
	}
	close(w.ready)
	if err != nil {
		return
	}
	var msg msgT
	getMsg, transMsg, dispMsg := u32("GetMessageW"), u32("TranslateMessage"), u32("DispatchMessageW")
	isDlgMsg, getKeyState, getFocus := u32("IsDialogMessageW"), u32("GetKeyState"), u32("GetFocus")
	w.mu.Lock()
	hwnd, edit := w.hwnd, w.edit
	w.mu.Unlock()
	for {
		if r, _, _ := getMsg.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0); int32(r) <= 0 {
			return
		}
		if msg.Message == 0x0100 && msg.WParam == 'A' {
			if ks, _, _ := getKeyState.Call(0x11); int16(ks) < 0 {
				if cur, _, _ := getFocus.Call(); cur == uintptr(edit) {
					procSendMessageW.Call(uintptr(edit), emSetSel, 0, ^uintptr(0))
					continue
				}
			}
		}
		if r, _, _ := isDlgMsg.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&msg))); r != 0 {
			continue
		}
		transMsg.Call(uintptr(unsafe.Pointer(&msg)))
		dispMsg.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (w *logWindow) create() error {
	hInst, _, callErr := kernel32.NewProc("GetModuleHandleW").Call(0)
	if hInst == 0 {
		return callErr
	}
	dpi := windowDPI(0)
	cursor, _, _ := u32("LoadCursorW").Call(0, 32512)
	cls := wndClassExT{WndProc: syscall.NewCallback(wndProc), Instance: windows.Handle(hInst), Cursor: windows.Handle(cursor), ClassName: classNamePtr}
	cls.Size = uint32(unsafe.Sizeof(cls))
	if r, _, err := u32("RegisterClassExW").Call(uintptr(unsafe.Pointer(&cls))); r == 0 {
		return err
	}
	createWin := u32("CreateWindowExW")
	hwnd, _, callErr := createWin.Call(0, uintptr(unsafe.Pointer(classNamePtr)), uintptr(unsafe.Pointer(windowTitlePtr)),
		wsOverlappedWindow|wsClipChildren, uintptr(cwUseDefault), uintptr(cwUseDefault),
		uintptr(scaleDPI(760, dpi)), uintptr(scaleDPI(460, dpi)), 0, 0, hInst, 0)
	if hwnd == 0 {
		return callErr
	}
	lbl, _, _ := createWin.Call(0, uintptr(unsafe.Pointer(staticClass)), 0, wsChild|wsVisible|0x0200|0x4000, 0, 0, 100, 20, hwnd, 0, hInst, 0)
	var btns [6]windows.Handle
	for i := range btns {
		b, _, _ := createWin.Call(0, uintptr(unsafe.Pointer(buttonClass)), 0, wsChild|wsVisible|wsTabStop|bsOwnerDraw, 0, 0, 80, 28, hwnd, uintptr(idBtnSys+i), hInst, 0)
		btns[i] = windows.Handle(b)
	}
	edit, _, callErr := createWin.Call(0, uintptr(unsafe.Pointer(editClass)), 0, wsChild|wsVisible|wsVScroll|esMultiline|esAutoVScroll|esReadOnly, 0, 0, 100, 100, hwnd, 0, hInst, 0)
	if edit == 0 {
		return callErr
	}
	// 默认 Win32 EDIT 上限只有 30,000 字符；调高至 512KB，防止日志累积后静默截断卡死。
	procSendMessageW.Call(edit, emSetLimitText, 512<<10, 0)
	w.mu.Lock()
	w.hwnd, w.lbl, w.btns, w.edit, w.dpi = windows.Handle(hwnd), windows.Handle(lbl), btns, windows.Handle(edit), dpi
	w.mu.Unlock()
	w.applyTheme(systemThemeDark())
	return nil
}

func (w *logWindow) applyTheme(dark bool) {
	pal := currentFlyoutPalette(dark, stateOK)
	w.mu.Lock()
	w.dark = dark
	w.bgColor, w.cB, w.textColor = pal.bg, pal.card, pal.text
	solidBrush, delObj := g32("CreateSolidBrush"), g32("DeleteObject")
	if w.bgBrush != 0 {
		delObj.Call(w.bgBrush)
	}
	if w.cardBrush != 0 {
		delObj.Call(w.cardBrush)
	}
	w.bgBrush, _, _ = solidBrush.Call(uintptr(w.bgColor))
	w.cardBrush, _, _ = solidBrush.Call(uintptr(w.cB))
	hwnd, edit, btns := w.hwnd, w.edit, w.btns
	w.mu.Unlock()
	if procDwmSetWindowAttr.Find() == nil && hwnd != 0 {
		var v int32
		if dark {
			v = 1
		}
		for _, a := range []uintptr{20, 19} {
			if r, _, _ := procDwmSetWindowAttr.Call(uintptr(hwnd), a, uintptr(unsafe.Pointer(&v)), unsafe.Sizeof(v)); r == 0 {
				break
			}
		}
		round := int32(2) // DWMWCP_ROUND（Windows 11 原生圆角窗口）
		procDwmSetWindowAttr.Call(uintptr(hwnd), 33, uintptr(unsafe.Pointer(&round)), unsafe.Sizeof(round))
		border := pal.border
		procDwmSetWindowAttr.Call(uintptr(hwnd), 34, uintptr(unsafe.Pointer(&border)), unsafe.Sizeof(border))
	}
	if procUxthemeSetWindowTheme.Find() == nil {
		name := "Explorer"
		if dark {
			name = "DarkMode_Explorer"
		}
		if p := utf16Ptr(name); p != nil {
			for _, h := range append([]windows.Handle{edit}, btns[:]...) {
				procUxthemeSetWindowTheme.Call(uintptr(h), uintptr(unsafe.Pointer(p)), 0)
			}
		}
	}
	if hwnd != 0 {
		u32("InvalidateRect").Call(uintptr(hwnd), 0, 1)
	}
}

func (w *logWindow) applyFont(dpi uint32) {
	font, _, _ := g32("CreateFontW").Call(uintptr(-(10 * int32(dpi) / 72)), 0, 0, 0, 400, 0, 0, 0, 1, 0, 0, 5, 0, uintptr(unsafe.Pointer(utf16Ptr("Microsoft YaHei UI"))))
	if font == 0 {
		return
	}
	w.mu.Lock()
	oldFont := w.font
	w.font, w.dpi = font, dpi
	lbl, edit, btns := w.lbl, w.edit, w.btns
	w.mu.Unlock()
	for _, h := range append([]windows.Handle{lbl, edit}, btns[:]...) {
		if h != 0 {
			procSendMessageW.Call(uintptr(h), wmSetFont, font, 1)
		}
	}
	if oldFont != 0 {
		g32("DeleteObject").Call(oldFont)
	}
}

func (w *logWindow) layout() {
	w.mu.Lock()
	hwnd, lbl, edit, btns, dpi := w.hwnd, w.lbl, w.edit, w.btns, w.dpi
	w.mu.Unlock()
	if hwnd == 0 || edit == 0 {
		return
	}
	var cr rectT
	u32("GetClientRect").Call(uintptr(hwnd), uintptr(unsafe.Pointer(&cr)))
	move := u32("MoveWindow")
	pad, gap, btnH, row1Y := scaleDPI(12, dpi), scaleDPI(8, dpi), scaleDPI(30, dpi), scaleDPI(36, dpi)
	if lbl != 0 {
		move.Call(uintptr(lbl), uintptr(pad), uintptr(pad), uintptr(cr.Right-2*pad), uintptr(scaleDPI(20, dpi)), 1)
	}
	bw := max(scaleDPI(64, dpi), (cr.Right-2*pad-5*gap)/6)
	for i, b := range btns {
		if b == 0 {
			continue
		}
		x := pad + int32(i)*(bw+gap)
		w := bw
		if i == len(btns)-1 && cr.Right-pad > x {
			w = cr.Right - pad - x
		}
		move.Call(uintptr(b), uintptr(x), uintptr(row1Y), uintptr(w), uintptr(btnH), 1)
	}
	top := row1Y + btnH + pad
	cardRc := rectT{pad, top, cr.Right - pad, cr.Bottom - pad}
	w.mu.Lock()
	w.cardRc = cardRc
	w.mu.Unlock()
	inset := scaleDPI(6, dpi)
	if ew, eh := (cardRc.Right-cardRc.Left)-2*inset, (cardRc.Bottom-cardRc.Top)-2*inset; ew > 10 && eh > 10 {
		move.Call(uintptr(edit), uintptr(cardRc.Left+inset), uintptr(cardRc.Top+inset), uintptr(ew), uintptr(eh), 1)
	}
	u32("InvalidateRect").Call(uintptr(hwnd), 0, 0)
}

type drawItemStructT struct {
	CtlType    uint32
	CtlID      uint32
	ItemID     uint32
	ItemAction uint32
	ItemState  uint32
	HwndItem   windows.Handle
	HDC        uintptr
	RcItem     rectT
	ItemData   uintptr
}

func (w *logWindow) paintBg(hwnd windows.Handle) {
	var ps paintStructT
	hdc, _, _ := u32("BeginPaint").Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer u32("EndPaint").Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))
	var cr rectT
	u32("GetClientRect").Call(uintptr(hwnd), uintptr(unsafe.Pointer(&cr)))
	cw, ch := cr.Right-cr.Left, cr.Bottom-cr.Top
	if cw <= 0 || ch <= 0 {
		return
	}
	w.mu.Lock()
	dark, dpi, cardRc, bgBrush := w.dark, w.dpi, w.cardRc, w.bgBrush
	w.mu.Unlock()
	if dpi == 0 {
		dpi = 96
	}
	pal := currentFlyoutPalette(dark, stateOK)
	if bgBrush != 0 {
		u32("FillRect").Call(hdc, uintptr(unsafe.Pointer(&cr)), bgBrush)
	}
	if cardRc.Right > cardRc.Left && cardRc.Bottom > cardRc.Top {
		bw := cardRc.Right - cardRc.Left
		bh := cardRc.Bottom - cardRc.Top
		if ss := newSSCanvas(bw, bh, dpi, pal.bg); ss != nil {
			ss.fillRoundRectBorder(rectT{0, 0, bw, bh}, scaleDPI(8, dpi), max(1, scaleDPI(1, dpi)), pal.card, pal.cardBorder)
			ss.flushToDC(hdc, cardRc.Left, cardRc.Top, bw, bh)
			ss.close()
		}
	}
}

func (w *logWindow) drawButton(dis *drawItemStructT) {
	if dis == nil || dis.HDC == 0 {
		return
	}
	idx := int(dis.CtlID) - idBtnSys
	if idx < 0 || idx >= len(w.btns) {
		return
	}
	rc := dis.RcItem
	bw, bh := rc.Right-rc.Left, rc.Bottom-rc.Top
	if bw <= 0 || bh <= 0 {
		return
	}
	w.mu.Lock()
	dark, dpi, font := w.dark, w.dpi, w.font
	label, active := w.btnLabels[idx], w.btnActive[idx]
	w.mu.Unlock()
	if dpi == 0 {
		dpi = 96
	}
	pal := currentFlyoutPalette(dark, stateOK)
	pressed := dis.ItemState&odsSelected != 0
	disabled := dis.ItemState&odsDisabled != 0

	fill := pal.card
	border := pal.cardBorder
	txtColor := pal.text
	switch {
	case disabled:
		fill = pal.bg
		border = pal.sep
		txtColor = pal.muted
	case active:
		fill = pal.accent
		border = pal.accent
		txtColor = pal.accentText
		if pressed {
			fill = pal.accentHover
			border = pal.accentHover
		}
	case pressed:
		fill = pal.press
		border = pal.border
	}

	memDC, _, _ := g32("CreateCompatibleDC").Call(dis.HDC)
	bmp, _, _ := g32("CreateCompatibleBitmap").Call(dis.HDC, uintptr(bw), uintptr(bh))
	oldBmp, _, _ := g32("SelectObject").Call(memDC, bmp)
	defer func() {
		g32("SelectObject").Call(memDC, oldBmp)
		g32("DeleteObject").Call(bmp)
		g32("DeleteDC").Call(memDC)
	}()

	if ss := newSSCanvas(bw, bh, dpi, pal.bg); ss != nil {
		ss.fillRoundRectBorder(rectT{0, 0, bw, bh}, scaleDPI(6, dpi), max(1, scaleDPI(1, dpi)), fill, border)
		ss.flushToDC(memDC, 0, 0, bw, bh)
		ss.close()
	} else {
		fillRoundRectGDI(memDC, rectT{0, 0, bw, bh}, scaleDPI(6, dpi), fill)
	}
	g32("SetBkMode").Call(memDC, 1)
	drawTextRect(memDC, font, txtColor, label, rectT{0, 0, bw, bh}, dtCenter|dtVCenter|dtSingleLine|dtEndEllipsis)
	g32("BitBlt").Call(dis.HDC, uintptr(rc.Left), uintptr(rc.Top), uintptr(bw), uintptr(bh), memDC, 0, 0, 0x00CC0020)
}

func (w *logWindow) handleCommand(id int) {
	act := currentWindowActions()
	switch id {
	case idBtnSys + 5:
		w.mu.Lock()
		w.lines, w.lineBytes = nil, 0
		w.mu.Unlock()
		w.renderAll()
	case idBtnSys + 4:
		if act.OpenConfig != nil {
			_ = act.OpenConfig()
		}
	case idBtnSys, idBtnSys + 1:
		mode, idx := uiIDSys, id-idBtnSys
		if idx == 1 {
			mode = uiIDMITM
		}
		w.mu.Lock()
		if act.ToggleMode == nil || w.pendingMode != "" {
			w.mu.Unlock()
			return
		}
		on, btn := !w.status.onOf(mode), w.btns[idx]
		w.pendingMode = mode
		w.mu.Unlock()
		setBtnEnabled(btn, false)
		go func() {
			defer func() {
				w.mu.Lock()
				w.pendingMode = ""
				w.mu.Unlock()
				setBtnEnabled(btn, true)
			}()
			if on && mode == uiIDMITM && act.EnsureCert != nil {
				ok, err := act.EnsureCert()
				if err != nil {
					slog.Warn("安装根证书失败", "err", err)
				}
				if err != nil || !ok {
					return
				}
			}
			if err := act.ToggleMode(mode, on); err != nil {
				slog.Warn("界面操作失败", "action", mode, "err", err)
			} else if act.Refresh != nil {
				act.Refresh()
			}
		}()
	case idBtnSys + 2:
		w.mu.Lock()
		if act.SelfTest == nil || w.selfTesting {
			w.mu.Unlock()
			return
		}
		btn := w.btns[2]
		w.selfTesting = true
		w.mu.Unlock()
		setBtnState(btn, false, "自检中…")
		go func() {
			defer func() {
				w.mu.Lock()
				w.selfTesting = false
				w.mu.Unlock()
				setBtnState(btn, true, "自检")
			}()
			ctx, cancel := context.WithTimeout(context.Background(), selfCheckTimeout+15*time.Second)
			defer cancel()
			if rows := act.SelfTest(ctx); len(rows) > 0 {
				w.addSummary("自检结果", selfCheckRows(rows))
			}
		}()
	case idBtnSys + 3:
		w.mu.Lock()
		if w.pauseBusy {
			w.mu.Unlock()
			return
		}
		paused, btn := w.status.Paused, w.btns[3]
		w.pauseBusy = true
		w.mu.Unlock()
		setBtnEnabled(btn, false)
		go func() {
			defer func() {
				w.mu.Lock()
				w.pauseBusy = false
				w.mu.Unlock()
				setBtnEnabled(btn, true)
			}()
			if paused && act.Resume != nil {
				_ = act.Resume()
			} else if act.PauseFor != nil {
				_ = act.PauseFor(0)
			} else if act.StopAll != nil {
				_ = act.StopAll()
			}
			if act.Refresh != nil {
				act.Refresh()
			}
		}()
	}
}

func wndProc(hwnd windows.Handle, msg uint32, wparam uintptr, lparam unsafe.Pointer) uintptr {
	switch msg {
	case wmEraseBkgnd:
		return 1
	case wmPaint:
		lw.paintBg(hwnd)
		return 0
	case wmDrawItem:
		if lparam != nil {
			lw.drawButton((*drawItemStructT)(lparam))
			return 1
		}
	case wmSize:
		lw.layout()
		return 0
	case wmClose:
		procShowWindow.Call(uintptr(hwnd), swHide)
		return 0
	case wmAppLog:
		lw.flushPendingLogs()
		return 0
	case wmAppQuit:
		u32("DestroyWindow").Call(uintptr(hwnd))
		u32("PostQuitMessage").Call(0)
		return 0
	case wmQueryEndSession:
		runSessionEnd()
		return 1
	case wmEndSession:
		if wparam != 0 {
			runSessionEnd()
		}
		return 0
	case wmPowerBroadcast:
		if wparam == pbtResumeAuto || wparam == pbtResumeSusp || wparam == pbtResumeCrit {
			runPowerResume()
		}
		return 1
	case wmGetMinMax:
		if lparam != nil {
			dpi := windowDPI(hwnd)
			(*[5]pointT)(lparam)[3] = pointT{scaleDPI(520, dpi), scaleDPI(280, dpi)}
		}
		return 0
	case wmCommand:
		if id := int(wparam & 0xFFFF); id >= idBtnSys && id <= idBtnSys+5 {
			lw.handleCommand(id)
			return 0
		}
	case wmDpiChanged:
		newDPI := uint32(wparam & 0xFFFF)
		if lparam != nil {
			r := (*rectT)(lparam)
			u32("SetWindowPos").Call(uintptr(hwnd), 0, uintptr(uint32(r.Left)), uintptr(uint32(r.Top)),
				uintptr(uint32(r.Right-r.Left)), uintptr(uint32(r.Bottom-r.Top)), 0x0014)
		}
		lw.applyFont(newDPI)
		lw.layout()
		return 0
	case wmCtlColorStatic, wmCtlColorEdit:
		lw.mu.Lock()
		bg, card, txt, bgB, cardB, edit := lw.bgColor, lw.cB, lw.textColor, lw.bgBrush, lw.cardBrush, lw.edit
		lw.mu.Unlock()
		g32("SetTextColor").Call(wparam, uintptr(txt))
		if uintptr(lparam) == uintptr(edit) {
			g32("SetBkColor").Call(wparam, uintptr(card))
			return cardB
		}
		g32("SetBkColor").Call(wparam, uintptr(bg))
		return bgB
	case wmThemeChanged:
		lw.applyTheme(systemThemeDark())
		enableDarkMenus()
		return 0
	case wmContextMenu:
		lw.mu.Lock()
		edit := lw.edit
		lw.mu.Unlock()
		if edit != 0 && wparam == uintptr(edit) {
			if menu, _, _ := u32("CreatePopupMenu").Call(); menu != 0 {
				defer u32("DestroyMenu").Call(menu)
				appMenu := u32("AppendMenuW")
				for _, it := range []struct {
					f, id uintptr
					s     string
				}{{mfString, 1, "复制"}, {mfString, 2, "全选"}, {mfSep, 0, ""}, {mfString, 3, "复制代理地址"}, {mfString, 4, "清空日志"}} {
					var lp uintptr
					if it.s != "" {
						lp = uintptr(unsafe.Pointer(utf16Ptr(it.s)))
					}
					appMenu.Call(menu, it.f, it.id, lp)
				}
				var pt pointT
				u32("GetCursorPos").Call(uintptr(unsafe.Pointer(&pt)))
				cmd, _, _ := u32("TrackPopupMenu").Call(menu, tpmRightButton|tpmReturnCmd, uintptr(pt.X), uintptr(pt.Y), 0, uintptr(hwnd), 0)
				switch int32(cmd) {
				case 1:
					procSendMessageW.Call(uintptr(edit), wmCopy, 0, 0)
				case 2:
					procSendMessageW.Call(uintptr(edit), emSetSel, 0, ^uintptr(0))
				case 3:
					if act := currentWindowActions(); act.ProxyAddr != nil {
						if addr := act.ProxyAddr(); addr != "" {
							_ = clipboard.Copy("http://" + addr)
						}
					}
				case 4:
					lw.handleCommand(idBtnSys + 5)
				}
			}
			return 0
		}
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wparam, uintptr(lparam))
	return ret
}

var (
	eventMu         sync.Mutex
	sessionEndFn    func()
	sessionEndLast  time.Time
	powerResumeFn   func(string)
	powerResumeLast time.Time
)

func setSessionEndHandler(fn func())        { eventMu.Lock(); sessionEndFn = fn; eventMu.Unlock() }
func setPowerResumeHandler(fn func(string)) { eventMu.Lock(); powerResumeFn = fn; eventMu.Unlock() }
func runSessionEnd() {
	eventMu.Lock()
	fn := sessionEndFn
	if fn == nil || time.Since(sessionEndLast) < 3*time.Second {
		eventMu.Unlock()
		return
	}
	sessionEndLast = time.Now()
	eventMu.Unlock()
	fn()
}
func runPowerResume() {
	eventMu.Lock()
	fn := powerResumeFn
	if fn == nil || time.Since(powerResumeLast) < 2*time.Second {
		eventMu.Unlock()
		return
	}
	powerResumeLast = time.Now()
	eventMu.Unlock()
	fn("系统从睡眠恢复")
}

func closeUIWindows() {
	lw.mu.Lock()
	lh := lw.hwnd
	lw.mu.Unlock()
	if lh != 0 {
		u32("PostMessageW").Call(uintptr(lh), wmAppQuit, 0, 0)
	}
	fw.mu.Lock()
	fh := fw.hwnd
	fw.mu.Unlock()
	if fh != 0 {
		u32("PostMessageW").Call(uintptr(fh), wmAppQuit, 0, 0)
	}
}
