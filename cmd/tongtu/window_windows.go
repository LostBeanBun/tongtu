//go:build windows

package main

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"tongtu/internal/config"
	"tongtu/internal/icon"
	"tongtu/internal/selfcheck"
)

// 本文件实现「通途自己的窗口」——双击启动时的界面。
//
// 为什么不直接用控制台窗口：Windows 上点击控制台窗口的 X 时，系统会给所有已连接的
// 进程发 CTRL_CLOSE_EVENT，并在处理函数返回之后强制结束进程（返回「已处理」也拦不住，
// 最多多给 5 秒做清理）。也就是说控制台窗口天生做不到「点 X 只关窗口、不关程序」。
// 因此双击启动的实例改用本文件的窗口承载状态与运行日志：
//   - 点 X（或 Alt+F4）只是隐藏窗口，服务与托盘继续运行；
//   - 再打开：左键点托盘图标，或托盘右键 →「显示/隐藏窗口」。
//
// UI 要点：随系统主题（深/浅色）着色、按显示器 DPI 渲染、顶部状态条随状态刷新、
// 日志区不打断用户划选与往上翻看、窗口位置与大小记忆到 %APPDATA%\tongtu\window.json。

// hasLogWindow 表示当前平台提供独立的日志窗口（供 start.go 决定是否挂托盘菜单项）。
const hasLogWindow = true

// 窗口消息、控件样式与常量（见 MSDN）。
const (
	wmSetRedraw       = 0x000B
	wmGetText         = 0x000D
	wmGetTextLen      = 0x000E
	wmPaint           = 0x000F
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEraseBkgnd      = 0x0014
	wmEndSession      = 0x0016
	wmPowerBroadcast  = 0x0218
	wmSize            = 0x0005
	wmSetFocus        = 0x0007
	wmKillFocus       = 0x0008
	wmKeyDown         = 0x0100
	wmGetMinMaxInfo   = 0x0024
	wmSetFont         = 0x0030
	wmGetFont         = 0x0031
	wmDpiChanged      = 0x02E0
	wmContextMenu     = 0x007B
	wmExitSizeMove    = 0x0232
	wmCopy            = 0x0301
	wmPrint           = 0x0317
	wmPrintClient     = 0x0318
	wmCtlColorStatic  = 0x0138
	wmCtlColorEdit    = 0x0133
	wmThemeChanged    = 0x031A
	wmVScroll         = 0x0115
	sbBottom          = 7 // WM_VSCROLL 的 SB_BOTTOM

	// WM_APP 段：只在本进程内使用的消息（后台线程 → 窗口线程）。
	wmAppSitesChanged = 0x8000 + 1 // 自定义站点集合已变：刷新面板
	wmAppTab          = 0x8000 + 2 // 子控件把 Tab 交回窗口：wparam 低两位 = Shift / 来自站点输入框
	wmAppEscape       = 0x8000 + 3 // 子控件把 Esc 交回窗口：焦点回到窗口
	wmAppSiteEnter    = 0x8000 + 4 // 站点输入框里按回车 = 点「添加」
	wmAppProbeEnter   = 0x8000 + 5 // 诊断输入框里按回车 = 点「诊断」
	wmAppProbeDone    = 0x8000 + 6 // 后台诊断结束：窗口线程刷新面板

	emGetSel              = 0x00B0
	emSetSel              = 0x00B1
	emGetLineCount        = 0x00BA
	emReplaceSel          = 0x00C2
	emLineScroll          = 0x00B6
	emScrollCaret         = 0x00B7
	emGetFirstVisibleLine = 0x00CE

	wsOverlappedWindow = 0x00CF0000
	wsChild            = 0x40000000
	wsVisible          = 0x10000000
	wsVScroll          = 0x00200000
	// 父窗口自绘状态条，必须把子控件挖掉，否则绘制会被子控件覆盖（闪）。
	wsClipChildren = 0x02000000
	wsClipSiblings = 0x04000000

	esMultiline   = 0x0004
	esAutoVScroll = 0x0040
	esAutoHScroll = 0x0080
	esLeft        = 0x0000
	esReadOnly    = 0x0800

	swShow         = 0x5
	swShowMaximize = 0x3
	swMinimize     = 0x6
	swRestore      = 0x9
	swpNoZOrder    = 0x0004
	swpNoActivate  = 0x0010

	cwUseDefault = -0x80000000

	fwNormal         = 400
	fwSemiBold       = 600
	defaultCharset   = 1
	cleartypeQuality = 5

	smCXIcon   = 11
	smCYIcon   = 12
	smCXSmIcon = 49
	smCYSmIcon = 50

	monitorDefaultToNull = 0
	logPixelsY           = 90

	tpmRightButton = 0x0002
	tpmReturnCmd   = 0x0100
	mfString       = 0x0000
	mfSeparator    = 0x0800

	// DrawText 与背景模式
	dtLeft        = 0x0000
	dtCenter      = 0x0001
	dtRight       = 0x0002
	dtVCenter     = 0x0004
	dtWordBreak   = 0x0010
	dtSingleLine  = 0x0020
	dtNoPrefix    = 0x0800
	dtEndEllipsis = 0x8000
	bkTransparent = 1

	// 标题栏明暗（DWMWA_USE_IMMERSIVE_DARK_MODE，新属性号与旧属性号都试一遍）
	dwmwaUseImmersiveDarkMode    = 20
	dwmwaUseImmersiveDarkModeOld = 19
)

// WM_POWERBROADCAST 的电源事件（wParam）。
const (
	pbtAPMResumeCritical  = 0x0006 // 从严重休眠恢复
	pbtAPMResumeSuspend   = 0x0007 // 用户触发从睡眠恢复
	pbtAPMResumeAutomatic = 0x0012 // 自动从睡眠恢复
)

// windowMaxBytes 限制日志文本长度：超出后只保留尾部，避免长期运行无限增长。
const windowMaxBytes = 256 << 10

// 日志控件的富文本能力：用 msftedit.dll 的 RICHEDIT50W 才能按级别给文字上色。
// 取不到就退回普通 EDIT（见 ensureRichEdit）——不影响功能，只是没有分级配色。
var (
	richEditOnce  sync.Once
	richEditOK    bool
	msfteditDLL   windows.Handle
	richEditClass = utf16Ptr("RICHEDIT50W")
)

// plainEditClass 是普通单行编辑框的类名（过滤输入框用；富文本能力对它没有意义）。
var plainEditClass = utf16Ptr("EDIT")

// richEditActive 报告日志控件是否具备富文本能力。
func richEditActive() bool { return richEditOK }

// richEditModule 返回 msftedit.dll 的模块句柄（0 表示没加载成功）。
// 句柄被保留下来：一是让「富文本可用」与「动态库已加载」这两个状态可以被核对，
// 二是将来若要显式 FreeLibrary 时不用再找一遍。
func richEditModule() windows.Handle { return msfteditDLL }

// ensureRichEdit 加载 msftedit.dll 并选定控件类名（失败时回退到普通 EDIT，不报错）。
func ensureRichEdit() {
	richEditOnce.Do(func() {
		h, err := windows.LoadLibrary("Msftedit.dll")
		if err != nil {
			richEditClass = utf16Ptr("EDIT")
			return
		}
		msfteditDLL, richEditOK = h, true
	})
}

// charFormat2T 是 CHARFORMAT2W（RichEdit 的字符格式）。只用到颜色与加粗两项，
// 但 RichEdit 4.1+ 要求至少传这个大小，因此按完整结构体声明、由 Go 保证偏移与 C 一致。
type charFormat2T struct {
	CBSize        uint32
	Mask          uint32
	Effects       uint32
	Height        int32
	Offset        int32
	TextColor     uint32
	CharSet       byte
	PitchFamily   byte
	FaceName      [32]uint16
	Weight        uint16
	Spacing       int16
	BackColor     uint32
	Lcid          uint32
	Reserved      uint32
	Style         int16
	Kerning       uint16
	UnderlineType byte
	Animation     byte
	RevAuthor     byte
	Reserved1     byte
}

const (
	cfmBold      = 0x0001
	cfmColor     = 0x40000000
	cfeBold      = 0x0001
	scfSelection = 0x0001
	scfAll       = 0x0004

	emSetCharFormat = 0x0444 // EM_SETCHARFORMAT
	emSetBkColor    = 0x0443 // EM_SETBKGNDCOLOR
	emAutoURLDetect = 0x045A // EM_AUTOURLDETECT
)

// 换行、线条与描边、界面度量
const (
	// 线条与描边
	psSolid     = 0 // CreatePen 的实线样式
	nullBrushId = 5 // GetStockObject(NULL_BRUSH)：只要描边不要填充
	nullPenId   = 8 // GetStockObject(NULL_PEN)：只要填充不要描边

	uiFaceName = "Microsoft YaHei UI"
	uiFontPT   = 10
	uiTitlePT  = 11

	// 顶部状态条与卡片工具条的度量（DIP，绘制与命中判定共用，见 ui_layout_windows.go）
	uiRow1DIP      = 36 // 第一行：小图标 / 标题 / 状态词 / 开关胶囊
	uiRow2DIP      = 26 // 第二行：详情（或轻量提示）/ 动作按钮
	uiTabRowDIP    = 32 // 第三行：视图标签（概览 / 日志 / 站点 / 诊断）
	uiHeaderDIP    = uiRow1DIP + uiRow2DIP + uiTabRowDIP
	uiToolbarDIP   = 30  // 日志卡片内的工具条：过滤框 + 只看警告
	uiControlDIP   = 22  // 胶囊与按钮的高度
	uiGapDIP       = 8   // 控件之间的水平间距
	uiChipPadDIP   = 10  // 胶囊的左右内边距
	uiBtnPadDIP    = 9   // 幽灵按钮的左右内边距
	uiIconDIP      = 16  // 标题前小图标的边长
	uiIconGapDIP   = 8   // 图标与标题的间距
	uiTitleGapDIP  = 10  // 标题与状态词的间距
	uiDotDIP       = 4   // 胶囊里状态点的半径
	uiFilterDIP    = 170 // 过滤输入框的宽度上限
	uiFilterMinDIP = 80  // 过滤输入框窄于这个宽度就不显示（窗口太窄时）
	// 站点面板：输入框窄于这个宽度时优先保住输入框宽度（「添加」按钮仍然保留）。
	uiSiteInputMinDIP = 160
	uiSiteHintDIP     = 18 // 面板底部说明行的高度
	// 诊断面板：固定 6 行数据 + 一段建议。行长不随结果变化，避免面板跳动。
	uiProbeRowDIP      = 24
	uiProbeRowGapDIP   = 4
	uiProbeLabelGapDIP = 12  // 标签列与值之间的间距
	uiProbeAdviceDIP   = 40  // 「下一步」建议区的高度（约两行）
	uiMinWDIP          = 620 // 窗口最小宽度
	uiMinHDIP          = 320 // 窗口最小高度

	uiPadDIP     = 12 // 客户区四周留白
	uiCardPadDIP = 8  // 卡片的内边距（内容相对卡片内缩的距离）
	uiRadiusDIP  = 16 // 主卡片圆角半径（Liquid Glass：大圆角）
	// 概览（Dashboard）：统计块 / 图表 / 列表 / 最近活动的度量。
	// 用固定高度保证切换视图时上半部分不跳动，窄窗口再按可用空间收敛。
	uiStatDIP         = 92
	uiTileRadiusDIP   = 13
	uiDashGapDIP      = 10
	uiDashActivityDIP = 96
	uiChartTitleDIP   = 30
	uiTrafficPoints   = 28 // 实时吞吐图保留的采样点数（每次状态轮询一个点）
	uiFontStatPT      = 18

	// 轻量提示与过滤防抖
	uiToastMS       = 3200 // 轻量提示显示时长（毫秒）
	uiFilterWaitMS  = 180  // 过滤输入防抖（毫秒）
	uiTimerToast    = 1    // SetTimer 的提示定时器 id
	uiTimerFilter   = 2    // SetTimer 的过滤防抖定时器 id
	uiToastEllipsis = "…"
)

// 窗口类名、窗口标题（常驻，避免被 GC 回收）。
var (
	classNamePtr   = utf16Ptr("TongtuLogWindow")
	windowTitlePtr = utf16Ptr("通途 Tongtu")
)

// gdi32 提供字体与画刷相关 API（HICON/画刷/字体都在 gdi32）。
var gdi32 = windows.NewLazySystemDLL("gdi32.dll")

var (
	procCreateWindowExW               = user32.NewProc("CreateWindowExW")
	procDefWindowProcW                = user32.NewProc("DefWindowProcW")
	procRegisterClassExW              = user32.NewProc("RegisterClassExW")
	procGetMessageW                   = user32.NewProc("GetMessageW")
	procTranslateMessage              = user32.NewProc("TranslateMessage")
	procDispatchMessageW              = user32.NewProc("DispatchMessageW")
	procSendMessageW                  = user32.NewProc("SendMessageW")
	procPostMessageW                  = user32.NewProc("PostMessageW")
	procIsWindowVisible               = user32.NewProc("IsWindowVisible")
	procIsIconic                      = user32.NewProc("IsIconic")
	procGetClientRect                 = user32.NewProc("GetClientRect")
	procMoveWindow                    = user32.NewProc("MoveWindow")
	procSetWindowPos                  = user32.NewProc("SetWindowPos")
	procGetWindowPlacement            = user32.NewProc("GetWindowPlacement")
	procLoadCursorW                   = user32.NewProc("LoadCursorW")
	procSetWindowTextW                = user32.NewProc("SetWindowTextW")
	procSetForegroundWindow           = user32.NewProc("SetForegroundWindow")
	procSetFocus                      = user32.NewProc("SetFocus")
	procGetKeyState                   = user32.NewProc("GetKeyState")
	procGetParent                     = user32.NewProc("GetParent")
	procSetProcessDpiAwarenessContext = user32.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware            = user32.NewProc("SetProcessDPIAware")
	procGetDpiForWindow               = user32.NewProc("GetDpiForWindow")
	procGetDpiForSystem               = user32.NewProc("GetDpiForSystem")
	procGetSystemMetrics              = user32.NewProc("GetSystemMetrics")
	procCreateIconFromResourceEx      = user32.NewProc("CreateIconFromResourceEx")
	procMonitorFromRect               = user32.NewProc("MonitorFromRect")
	procGetDC                         = user32.NewProc("GetDC")
	procReleaseDC                     = user32.NewProc("ReleaseDC")
	procInvalidateRect                = user32.NewProc("InvalidateRect")
	procUpdateWindow                  = user32.NewProc("UpdateWindow")
	procGetCursorPos                  = user32.NewProc("GetCursorPos")
	procCreatePopupMenu               = user32.NewProc("CreatePopupMenu")
	procDestroyMenu                   = user32.NewProc("DestroyMenu")
	procTrackPopupMenu                = user32.NewProc("TrackPopupMenu")
	procAppendMenuW                   = user32.NewProc("AppendMenuW")

	procGetStockObject   = gdi32.NewProc("GetStockObject")
	procCreatePen        = gdi32.NewProc("CreatePen")
	procRoundRect        = gdi32.NewProc("RoundRect")
	procGetModuleHandleW = kernel32.NewProc("GetModuleHandleW")
	procCreateFontW      = gdi32.NewProc("CreateFontW")
	procCreateSolidBrush = gdi32.NewProc("CreateSolidBrush")
	procSelectObject     = gdi32.NewProc("SelectObject")
	procGetTextMetricsW  = gdi32.NewProc("GetTextMetricsW")
	procSetTextColor     = gdi32.NewProc("SetTextColor")
	procSetBkColor       = gdi32.NewProc("SetBkColor")
	procSetBkMode        = gdi32.NewProc("SetBkMode")
	procGetDeviceCaps    = gdi32.NewProc("GetDeviceCaps")
	procEllipse          = gdi32.NewProc("Ellipse")
	procTextExtent       = gdi32.NewProc("GetTextExtentPoint32W")

	procBeginPaint = user32.NewProc("BeginPaint")
	procEndPaint   = user32.NewProc("EndPaint")
	procFillRect   = user32.NewProc("FillRect")
	procDrawTextW  = user32.NewProc("DrawTextW")

	// Liquid Glass：圆角裁剪 + 线性渐变 + 软光斑。GDI 不做真透明，
	// 这里用「预混色 + 分层填充」实现同样的视觉层次（见 fillRoundGradient / paintAurora）。
	procCreateRoundRectRgn = gdi32.NewProc("CreateRoundRectRgn")
	procSelectClipRgn      = gdi32.NewProc("SelectClipRgn")
	procSaveDC             = gdi32.NewProc("SaveDC")
	procRestoreDC          = gdi32.NewProc("RestoreDC")
	procDeleteGDIObject    = gdi32.NewProc("DeleteObject")
	procGradientFill       = windows.NewLazySystemDLL("msimg32.dll").NewProc("GradientFill")

	procShcoreDpiAwareness    = windows.NewLazySystemDLL("shcore.dll").NewProc("SetProcessDpiAwareness")
	procDwmSetWindowAttr      = windows.NewLazySystemDLL("dwmapi.dll").NewProc("DwmSetWindowAttribute")
	procUxthemeSetWindowTheme = windows.NewLazySystemDLL("uxtheme.dll").NewProc("SetWindowTheme")
)

// —— 以下 Win32 结构体 x/sys/windows 未提供，按 MSDN 定义 ——

type wndClassExT struct {
	Size       uint32
	Style      uint32
	WndProc    uintptr
	ClsExtra   int32
	WndExtra   int32
	Instance   windows.Handle
	Icon       windows.Handle
	Cursor     windows.Handle
	Background windows.Handle
	MenuName   *uint16
	ClassName  *uint16
	IconSm     windows.Handle
}

type pointT struct{ X, Y int32 }

// msgT 对应 MSG（x64 下 48 字节）。
type msgT struct {
	Wnd     windows.Handle
	Message uint32
	WParam  uintptr
	LParam  uintptr
	Time    uint32
	Pt      pointT
	Private uint32
}

type rectT struct{ Left, Top, Right, Bottom int32 }

// paintStructT 对应 PAINTSTRUCT（BeginPaint/EndPaint 需要）。
type paintStructT struct {
	Hdc       windows.Handle
	Erase     int32
	Paint     rectT
	Restore   int32
	IncUpdate int32
	Reserved  [32]byte
}

type minMaxInfoT struct {
	Reserved     pointT
	MaxSize      pointT
	MaxPosition  pointT
	MinTrackSize pointT
	MaxTrackSize pointT
}

// windowPlacementT 对应 WINDOWPLACEMENT（取位置、尺寸与最大化状态）。
type windowPlacementT struct {
	Length         uint32
	Flags          uint32
	ShowCmd        uint32
	MinPosition    pointT
	MaxPosition    pointT
	NormalPosition rectT
}

// windowPos 是窗口初始位置与大小。
// 注意不要用 rect 的 Right-Left 计算宽高：默认位置用的是 CW_USEDEFAULT
// （一个很大的负数），相减会溢出 int32，窗口就会退化成最小尺寸。
type windowPos struct{ X, Y, W, H int32 }

type windowState struct {
	X         int32 `json:"x"`
	Y         int32 `json:"y"`
	W         int32 `json:"w"`
	H         int32 `json:"h"`
	Maximized bool  `json:"maximized"`
}

// —— 主题 ——

// uiTheme 是一套配色。
//
// 颜色为 COLORREF（0x00BBGGRR）；画刷/画笔在窗口创建时按主题生成。
//
// 设计规则（保证「色调搭配合理」且可度量，见 TestPaletteContrast / TestPaletteHueHarmony）：
//
//  1. 中性色（表面、线条、三级文字）全部取同一色相（冷灰 H≈240°）：深浅两套只改明度、
//     不改色相，因此看起来是同一个设计的两种明度，而不是两种风格。
//  2. 语义色（强调蓝 / 正常绿 / 降级橙）深浅两套同样共用色相，只在明度上分层——
//     浅色压深一档（压在亮底上足黑），深色用「提升层」高亮度变体（压在暗底上足亮）。
//  3. 每个颜色职责唯一：状态点只负责「开关状态」，文字只用文字色阶；
//     强调蓝给品牌标题、当前标签与下行曲线，绿色同时表示「开 / 正常 / 上行」。
//     避免同一个颜色既表状态又表强调的配色噪音。
//  4. 对比度按 WCAG 校准：正文 ≥7:1，次要文字 ≥4.5:1，弱化文字与状态点（图形）≥3:1。
type uiTheme struct {
	dark bool

	// 表面与线条
	bg       uint32 // 窗口底色（系统模糊不可用时的回退填充）
	cardBG   uint32 // 主卡片底色
	elevated uint32 // 主卡片里再抬一层的子卡片（统计块 / 图表 / 列表）
	hairline uint32 // 发丝线：状态条分隔线、卡片描边

	// 文字三级（对比度依次递减）
	text  uint32 // 一级：日志正文、已开启的开关名
	muted uint32 // 二级：运行状态词、右侧详情
	faint uint32 // 三级：未开启的开关名（弱化但仍可读）

	// 语义色
	accent uint32 // 品牌色：标题（systemBlue）
	ok     uint32 // 正常：状态点、状态词（systemGreen）
	warn   uint32 // 降级：有开关没生效、警告级日志（systemOrange）
	danger uint32 // 失败：错误级日志（systemRed）
	off    uint32 // 关闭：状态点（中性灰）

	// 交互反馈：中性叠加色，由底色与文字色按比例混合而来（见 resolveTheme）。
	// 保持中性灰、不引入新色相，因此不会和语义色抢「谁在表达状态」。
	//
	// 注意：交互底色只在悬停/按下/选中时出现；开关胶囊常态铺一层极淡的玻璃材质
	// （glass），状态点仍画在它上面，文字对比度按 glass 而不是 bg 校准。
	hover uint32 // 悬停 / 按下底色（胶囊与幽灵按钮共用）
	input uint32 // 输入框（过滤框）的常态底色

	// Liquid Glass 材质：玻璃胶囊的常态底色，以及卡片的 1 像素上沿高光 / 下沿暗边。
	// 三者都由底色与文字色混出来，不引入新色相；只负责「这是一块玻璃」，
	// 不参与状态表达（状态仍由状态点与语义文字色承担）。
	glass uint32
	rim   uint32
	shade uint32

	// GDI 对象（每个主题一套：切换主题时整套替换，不新建也不删除）
	bgBrush       uintptr // bg
	cardBrush     uintptr // cardBG
	elevatedBrush uintptr // elevated
	accentBrush   uintptr // accent（图表 / 进度条）
	okBrush       uintptr // ok
	warnBrush     uintptr // warn（降级状态的进度条）
	offBrush      uintptr // off
	hoverBrush    uintptr // hover
	inputBrush    uintptr // input
	glassBrush    uintptr // glass
	rimBrush      uintptr // rim
	shadeBrush    uintptr // shade
	hairlineBrush uintptr // hairline（分隔线用 FillRect）
	hairlinePen   uintptr // hairline（描边用 RoundRect）
	textPen       uintptr // text（键盘焦点环用：中性高对比，不占用语义色）
	nullPen       uintptr // 无描边（胶囊填充用）
	nullBrush     uintptr // 无填充（焦点环描边用）
}

func rgb(r, g, b uint8) uint32 {
	return uint32(r) | uint32(g)<<8 | uint32(b)<<16
}

// stateColor 返回运行状态词该用的颜色：正常用绿、降级用橙、未运行用次要灰。
// 状态词本身就写明了「运行中 / 部分生效 / 已停止」，颜色只是强化，不依赖颜色单通道。
func (t uiTheme) stateColor(l windowStateLevel) uint32 {
	switch l {
	case stateOK:
		return t.ok
	case stateDegraded:
		return t.warn
	default:
		return t.muted
	}
}

// styleColor 把日志显示样式映射到当前主题的颜色（见 logview.go 的 logStyle）。
//
// 与状态条同一套语义：绿=正常/已生效、橙=降级或警告、红=失败、蓝=标题、
// 三级文字色阶负责内容层次——同一个颜色在界面里只表达一件事。
func (t uiTheme) styleColor(s logStyle) uint32 {
	switch s {
	case styleMuted:
		return t.muted
	case styleFaint:
		return t.faint
	case styleAccent:
		return t.accent
	case styleOK:
		return t.ok
	case styleWarn:
		return t.warn
	case styleDanger:
		return t.danger
	default:
		return t.text
	}
}

// 配色取 iOS 系统色：深浅各一套、共用色相、只分亮度；Liquid Glass 的高光/暗边也由
// 这些颜色预混出来——界面靠配色与明暗层次区分区域，不依赖系统模糊材质。
var (
	themeDark = resolveTheme(uiTheme{
		dark:     true,
		bg:       rgb(8, 8, 12),      // #08080C 近黑底，让卡片浮起来
		cardBG:   rgb(23, 23, 31),    // #17171F 主卡片
		elevated: rgb(31, 31, 41),    // #1F1F29 子卡片（统计 / 图表 / 列表）
		hairline: rgb(44, 44, 57),    // #2C2C39 描边与网格
		text:     rgb(244, 244, 250), // #F4F4FA（对卡片 16.7:1）
		muted:    rgb(166, 166, 184), // #A6A6B8（7.7:1）
		faint:    rgb(126, 126, 143), // #7E7E8F（4.6:1）
		accent:   rgb(139, 150, 255), // #8B96FF 靛蓝强调色（6.9:1）
		ok:       rgb(69, 224, 160),  // #45E0A0
		warn:     rgb(255, 180, 84),  // #FFB454
		danger:   rgb(255, 111, 125), // #FF6F7D
		off:      rgb(142, 142, 156), // #8E8E9C
	})
	themeLight = resolveTheme(uiTheme{
		dark:     false,
		bg:       rgb(243, 243, 248), // #F3F3F8
		cardBG:   rgb(255, 255, 255), // #FFFFFF
		elevated: rgb(250, 250, 253), // #FAFAFD
		hairline: rgb(214, 214, 224), // #D6D6E0
		text:     rgb(24, 24, 32),    // #181820（对卡片 17.6:1）
		muted:    rgb(96, 96, 110),   // #60606E（6.2:1）
		faint:    rgb(122, 122, 138), // #7A7A8A（4.2:1）
		accent:   rgb(76, 87, 200),   // #4C57C8（同色相 H≈235°，6.0:1）
		ok:       rgb(30, 143, 98),   // #1E8F62（同色相 H≈156°）
		warn:     rgb(178, 98, 0),    // #B26200（同色相 H≈33°）
		danger:   rgb(194, 47, 63),   // #C22F3F（同色相 H≈354°）
		off:      rgb(123, 123, 138), // #7B7B8A
	})
)

// 交互反馈色的混合比例（相对底色）：深色主题要略强一点才看得出层次。
//
// 悬停色同时用于「按下」与「选中」：按下只多一瞬，选中靠文字色（正文色）区分，
// 因此不必再压深一档——压得太深会让状态点与文字的可读性变差。
const (
	hoverAlphaDark  = 0.16
	hoverAlphaLight = 0.10
	inputAlphaDark  = 0.10
	inputAlphaLight = 0.05
)

// resolveTheme 补齐由底色与文字色推导出来的中性色（悬停底色 / 输入框底色）。
//
// 为什么推导而不是再挑几个颜色：这几个色只承担「这里可以点 / 现在被按住」，
// 与色相无关；从底色往文字色混一步，天然保证是同一个中性灰阶梯。
func resolveTheme(t uiTheme) uiTheme {
	hoverA, inputA := hoverAlphaLight, inputAlphaLight
	if t.dark {
		hoverA, inputA = hoverAlphaDark, inputAlphaDark
	}
	t.hover = blend(t.bg, t.text, hoverA)
	t.input = blend(t.cardBG, t.text, inputA)
	// 玻璃材质：深色在卡片色上抬一档，浅色在白色与窗口底之间取中——
	// 都用同一套底色混出来，因此深浅两套仍是同一个设计的两种明度。
	if t.dark {
		t.glass = blend(t.cardBG, rgb(255, 255, 255), 0.05)
		t.rim = blend(t.glass, rgb(255, 255, 255), 0.16)
		t.shade = blend(t.glass, rgb(0, 0, 0), 0.24)
	} else {
		t.glass = blend(t.cardBG, t.bg, 0.55)
		t.rim = blend(t.glass, rgb(255, 255, 255), 0.85)
		t.shade = blend(t.glass, t.text, 0.07)
	}
	return t
}

// blend 把 src 按 alpha（0~1）混到 dst 上，返回新的 COLORREF。
func blend(dst, src uint32, alpha float64) uint32 {
	mix := func(shift uint) uint32 {
		d := float64((dst >> shift) & 0xFF)
		s := float64((src >> shift) & 0xFF)
		v := d + (s-d)*alpha
		if v < 0 {
			v = 0
		} else if v > 255 {
			v = 255
		}
		return uint32(v+0.5) << shift
	}
	return mix(0) | mix(8) | mix(16)
}

// systemThemeDark 读取系统的「应用模式」：深色返回 true。
func systemThemeDark() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER,
		`Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	v, _, err := k.GetIntegerValue("AppsUseLightTheme")
	if err != nil {
		return false
	}
	return v == 0
}

// —— 通用小工具 ——

func utf16Ptr(s string) *uint16 {
	p, err := windows.UTF16PtrFromString(s)
	if err != nil {
		return nil
	}
	return p
}

// setDPIAware 声明进程 DPI 感知，避免高分屏下字体发虚。必须在创建窗口之前调用。
// 依次尝试 per-monitor v2 → per-monitor → system aware，都不支持时保持不变。
func setDPIAware() {
	const (
		perMonitorV2 = ^uintptr(3) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = -4
		perMonitor   = 2           // PROCESS_PER_MONITOR_DPI_AWARE
	)
	if procSetProcessDpiAwarenessContext.Find() == nil {
		if r, _, _ := procSetProcessDpiAwarenessContext.Call(perMonitorV2); r != 0 {
			return
		}
	}
	if procShcoreDpiAwareness.Find() == nil {
		if _, _, err := procShcoreDpiAwareness.Call(perMonitor); err == nil {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		procSetProcessDPIAware.Call()
	}
}

// windowDPI 返回窗口所在显示器的 DPI（取不到时按 96）。
func windowDPI(hwnd windows.Handle) uint32 {
	if procGetDpiForWindow.Find() == nil && hwnd != 0 {
		if r, _, _ := procGetDpiForWindow.Call(uintptr(hwnd)); r >= 72 {
			return uint32(r)
		}
	}
	// 窗口还没创建时用系统 DPI（主显示器）
	if procGetDpiForSystem.Find() == nil {
		if r, _, _ := procGetDpiForSystem.Call(); r >= 72 {
			return uint32(r)
		}
	}
	if hdc, _, _ := procGetDC.Call(0); hdc != 0 {
		r, _, _ := procGetDeviceCaps.Call(hdc, logPixelsY)
		procReleaseDC.Call(0, hdc)
		if r >= 72 {
			return uint32(r)
		}
	}
	return 96
}

func scaleDPI(v int32, dpi uint32) int32 {
	return v * int32(dpi) / 96
}

// —— 日志窗口 ——

// uiView 是卡片区当前显示的视图。
//
// 用一个枚举而不是三个互斥布尔：切换时只改一处，也不会出现「概览和站点同时打开」
// 这种无效状态；绘制、命中与快照都从这里取同一个答案。
type uiView int

const (
	uiViewLog      uiView = iota // 运行日志：过滤框 + 日志区
	uiViewOverview               // 概览（Dashboard，默认视图）
	uiViewSites                  // 自定义站点面板
	uiViewProbe                  // 域名诊断面板
)

// windowStatus 是顶部状态条要展示的内容。
//
// 状态条由窗口自己绘制（不是 STATIC 控件）：状态点与状态词要按健康度变色，
// 自绘才能精确控制颜色与对齐。
type logWindow struct {
	once  sync.Once
	ready chan struct{}

	mu        sync.Mutex
	lines     []logLine // 完整日志（带样式）：窗口创建前先攒着，创建后按样式回填
	lineBytes int       // lines 的字节数，用于限制总长度
	status    windowStatus
	hwnd      windows.Handle
	edit      windows.Handle // 日志控件
	filter    windows.Handle // 过滤输入框
	siteEdit  windows.Handle // 自定义站点面板的域名输入框
	probeEdit windows.Handle // 域名诊断面板的域名输入框
	tooltip   windows.Handle // 悬浮提示
	icon      windows.Handle // 标题前的小图标
	uiLayout  uiLayout       // 当前几何（绘制与命中共用同一份）
	layoutW   int32          // 几何对应的客户区尺寸 / 状态项 / DPI
	layoutH   int32
	layoutKey string
	onlyWarn  bool    // 「只看警告」是否开启
	emptyHint bool    // 日志控件里当前只有「暂无日志」提示（第一条真实日志来了要整体重画）
	toastMsg  uiToast // 当前轻量反馈（零值 = 没有）
	// view 是卡片区当前显示的视图（概览 / 日志 / 站点 / 诊断）。
	// 以前用三个互斥布尔表达，切换时要记得同时清另外两个；现在只有一个值，
	// 不可能出现「两个面板同时打开」这种无效状态。
	view uiView
	// —— 概览的实时吞吐图 ——
	// 每次状态轮询（约 3 秒）按流量差值算一个采样点，保留最近 uiTrafficPoints 个。
	traffic        []uiTrafficSample
	lastTrafficIn  int64
	lastTrafficOut int64
	lastTrafficAt  time.Time
	// sites 是站点面板里的行；与 view 一起参与几何计算（见 panelSnapshot）。
	sites []uiSite
	// sitesBusy 表示站点增删正在后台执行（改配置 + 重建规则可能要拉一次 hosts）。
	sitesBusy bool
	// —— 域名诊断面板 ——
	// probeBusy 表示后台诊断还没回来；probeTarget 是这次诊断的域名，
	// probeResult / probeErr 是结果。
	probeBusy   bool
	probeTarget string
	probeResult *selfcheck.Row
	probeErr    string
	// selfTesting 表示自检正在后台跑：按钮保持选中态，重复点击只提示「正在进行」。
	selfTesting bool
	// pendingMode 是正在后台切换的开关 id（空 = 没有）。
	// 切换在别的 goroutine 上做（见 toggleMode），窗口线程只负责给反馈。
	pendingMode string
	// pauseBusy 表示「暂停 / 恢复」正在后台执行（同样可能耗时几秒）。
	pauseBusy bool
	font      uintptr
	fontTitle uintptr
	fontStat  uintptr // 概览统计块的数字（比正文大，用于一眼读数）
	theme     uiTheme
	// 深/浅两套配色在创建窗口时就把画刷准备好：切换主题时整套替换，
	// 不新建也不删除 GDI 对象（因此反复切换也不会泄漏）。
	themeDarkSet  uiTheme
	themeLightSet uiTheme
	dpi           uint32
	wantMax       bool
	err           error

	// 仅窗口线程访问：悬停/按下/键盘焦点状态与整帧双缓冲用的 GDI 对象
	hoverID string
	pressID string
	// focusID 是持有键盘焦点的自绘控件（空 = 焦点不在自绘控件上，例如在输入框里）。
	// keyFocus 表示窗口本身是否有键盘焦点：失焦时不画焦点环，但记住位置，回来时还在原处。
	focusID  string
	keyFocus bool
	memDC    uintptr
	memBmp   uintptr
	memW     int32
	memH     int32
}

// uiToast 是一条轻量反馈：显示在状态条第二行，几秒后自动消失。
type uiToast struct {
	Text  string
	Style logStyle
	Until time.Time
}

var lw = &logWindow{ready: make(chan struct{}), view: uiViewOverview}

// logDisplay 返回日志窗口的显示层（没有界面的平台返回 nil，见 window_other.go）。
func logDisplay() logSink { return lw }

// Write 实现 io.Writer：把裸文本按行塞进日志窗口。
// 日志与启动摘要现在都走带样式的结构化入口（windowHandler / addSummary），
// 这里只作为兜底通道保留。
func (w *logWindow) Write(p []byte) (int, error) {
	text := strings.ReplaceAll(string(p), "\r\n", "\n")
	var lines []logLine
	for _, s := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		lines = append(lines, logLine{Spans: []logSpan{{Style: styleText, Text: s}}})
	}
	w.addLines(lines)
	return len(p), nil
}

// addSummary 追加一段带样式的启动摘要：前后各留一个空行，把摘要和日志流分开。
func (w *logWindow) addSummary(title string, rows []summaryRow) {
	lines := renderSummary(title, rows)
	if len(lines) == 0 {
		return
	}
	w.addLines(append([]logLine{{}}, lines...))
}

// recentText 返回最近 n 行的纯文本（「复制诊断」用；n <= 0 表示全部）。
func (w *logWindow) recentText(n int) string {
	w.mu.Lock()
	lines := append([]logLine(nil), w.lines...)
	w.mu.Unlock()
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

// recentLines 返回最近 n 行（概览的「最近活动」用）；n <= 0 表示全部。
func (w *logWindow) recentLines(n int) []logLine {
	w.mu.Lock()
	lines := append([]logLine(nil), w.lines...)
	w.mu.Unlock()
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return lines
}

// addLines 追加显示行，并维持总长度上限（超出后从头丢弃，按整行丢弃）。
// 窗口还没创建时只攒在缓冲里，创建后由 renderAll 按样式回填。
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
		rest := make([]logLine, len(w.lines)-cut)
		copy(rest, w.lines[cut:])
		w.lines = rest
	}
	edit, theme, emptyHint := w.edit, w.theme, w.emptyHint
	overview, hwnd := w.view == uiViewOverview, w.hwnd
	w.mu.Unlock()

	if overview && hwnd != 0 {
		// 概览的「最近活动」直接读日志缓冲：新日志到了要重画一次。
		procInvalidateRect.Call(uintptr(hwnd), 0, 0)
	}
	if edit == 0 {
		return // 窗口还没起来：内容已在缓冲里，创建后回填
	}
	if w.filterActive() {
		// 过滤生效中：新日志不一定满足条件，不能直接追加——请求一次（防抖的）整体重画
		w.scheduleFilter()
		return
	}
	if cut > 0 || emptyHint {
		// 裁剪过（样式会错位）或当前显示的是「暂无日志」提示：都要整体重画。
		// 后者不整体重画的话，提示行会留在第一条真实日志上面。
		w.renderAll()
		return
	}
	appendLines(edit, theme, lines)
}

// renderAll 用缓冲区里的行整体重画日志控件（窗口创建回填 / 裁剪后 / 主题切换换色）。
func (w *logWindow) renderAll() {
	w.mu.Lock()
	lines := make([]logLine, len(w.lines))
	copy(lines, w.lines)
	w.mu.Unlock()
	w.renderLines(lines)
}

// renderLines 用给定的行整体重画日志控件（过滤后的子集也走这里）。
//
// 没有任何行时补一行空状态提示：否则清空日志 / 刚打开窗口时日志区就是一块空白，
// 用户分不清「没有日志」和「界面没画出来」。
func (w *logWindow) renderLines(lines []logLine) {
	empty := len(lines) == 0
	if empty {
		lines = []logLine{{Spans: []logSpan{{Style: styleMuted, Text: uiEmptyHint}}}}
	}
	w.mu.Lock()
	edit, theme := w.edit, w.theme
	w.emptyHint = empty
	w.mu.Unlock()
	if edit == 0 || theme.cardBrush == 0 {
		return
	}
	setEditText(edit, "") // 清空（连同旧样式）
	initEditColors(edit, theme)
	appendLines(edit, theme, lines)
	scrollEditToBottom(edit)
}

// appendLines 把行追加到日志控件末尾，同时尽量不打断用户：
//   - 正在划选文本（准备复制）时保留选区；
//   - 已经往上翻看历史时保持当前视野，不把视图拽回末尾；
//   - 停在末尾时跟随最新日志（像 tail -f）。
func appendLines(edit windows.Handle, theme uiTheme, lines []logLine) {
	if edit == 0 || len(lines) == 0 {
		return
	}
	var selStart, selEnd uint32
	procSendMessageW.Call(uintptr(edit), emGetSel,
		uintptr(unsafe.Pointer(&selStart)), uintptr(unsafe.Pointer(&selEnd)))
	hadSel := selStart != selEnd
	follow := !hadSel && editAtBottom(edit)
	first := editFirstVisibleLine(edit)

	procSendMessageW.Call(uintptr(edit), wmSetRedraw, 0, 0)
	for _, l := range lines {
		insertLine(edit, theme, l)
	}
	procSendMessageW.Call(uintptr(edit), wmSetRedraw, 1, 0)

	// 滚动放在「恢复重画」之后。
	//
	// 为什么：WM_SETREDRAW(FALSE) 期间控件只会把滚动「记账」、不重画，恢复重画后它再
	// 用 ScrollWindow 搬动屏幕像素——被露出来的那一条没人重画，于是旧的文字会和新画的
	// 文字重叠（日志刷得快时肉眼可见）。放在恢复重画之后，控件自己会把露出的部分补上。
	if hadSel {
		procSendMessageW.Call(uintptr(edit), emSetSel, uintptr(selStart), uintptr(selEnd))
	} else if follow {
		scrollEditToBottom(edit)
	} else if d := first - editFirstVisibleLine(edit); d != 0 {
		procSendMessageW.Call(uintptr(edit), emLineScroll, 0, uintptr(d))
	}

	procInvalidateRect.Call(uintptr(edit), 0, 1) // 1 = bErase：字数变化后整块重画
	// 再立刻把这一帧画出来（UpdateWindow 直接触发 WM_PAINT，不排队等下一次消息循环），
	// 保证本次追加在返回前就已经完整落到屏幕上。
	procUpdateWindow.Call(uintptr(edit))
}

// insertLine 把一行追加到末尾：逐段上色（RichEdit），再补上换行。
func insertLine(edit windows.Handle, theme uiTheme, l logLine) {
	if edit == 0 {
		return
	}
	n, _, _ := procSendMessageW.Call(uintptr(edit), wmGetTextLen, 0, 0)
	procSendMessageW.Call(uintptr(edit), emSetSel, n, n) // 插入点移到末尾
	for _, sp := range l.Spans {
		setEditCharFormat(edit, theme.styleColor(sp.Style), sp.Bold)
		insertEditText(edit, sp.Text)
	}
	setEditCharFormat(edit, theme.styleColor(styleText), false) // 行尾回到正文色
	insertEditText(edit, "\r\n")
}

func insertEditText(edit windows.Handle, text string) {
	if edit == 0 || text == "" {
		return
	}
	if p := utf16Ptr(text); p != nil {
		procSendMessageW.Call(uintptr(edit), emReplaceSel, 0, uintptr(unsafe.Pointer(p)))
	}
}

// setEditCharFormat 设定「接下来插入的文本」的颜色与粗细（仅 RichEdit 有效）。
func setEditCharFormat(edit windows.Handle, color uint32, bold bool) {
	if edit == 0 || !richEditActive() {
		return
	}
	cf := charFormat2T{
		CBSize:    uint32(unsafe.Sizeof(charFormat2T{})),
		Mask:      cfmColor,
		TextColor: color,
	}
	if bold {
		cf.Mask |= cfmBold
		cf.Effects = cfeBold
	}
	procSendMessageW.Call(uintptr(edit), emSetCharFormat, scfSelection, uintptr(unsafe.Pointer(&cf)))
}

// initEditColors 设定日志控件的底色与默认字色（RichEdit 需要显式设置，否则是白底黑字）。
func initEditColors(edit windows.Handle, theme uiTheme) {
	if edit == 0 || !richEditActive() {
		return
	}
	procSendMessageW.Call(uintptr(edit), emSetBkColor, 0, uintptr(theme.cardBG))
	cf := charFormat2T{
		CBSize:    uint32(unsafe.Sizeof(charFormat2T{})),
		Mask:      cfmColor,
		TextColor: theme.text,
	}
	procSendMessageW.Call(uintptr(edit), emSetCharFormat, scfAll, uintptr(unsafe.Pointer(&cf)))
	// 关掉「自动把 URL 变成蓝色下划线链接」：日志里的链接保持正文色，免得和配色打架
	procSendMessageW.Call(uintptr(edit), emAutoURLDetect, 0, 0)
}

// setStatus 更新顶部状态条（窗口未就绪时先记下，创建后回填）。
func (w *logWindow) setStatus(st windowStatus) {
	now := time.Now()
	w.mu.Lock()
	// 采样与「状态是否变化」解耦：即使展示文本没变，也要按固定间隔推进吞吐图。
	// 第一次只记基线（差值没有意义）；之后按实际经过的秒数折算成字节/秒。
	if !w.lastTrafficAt.IsZero() {
		if sec := now.Sub(w.lastTrafficAt).Seconds(); sec >= 0.5 {
			down := st.BytesIn - w.lastTrafficIn
			up := st.BytesOut - w.lastTrafficOut
			if down < 0 {
				down = 0 // 进程重启或计数复位：不要把负数画进图里
			}
			if up < 0 {
				up = 0
			}
			w.traffic = append(w.traffic, uiTrafficSample{
				Down: int64(float64(down) / sec),
				Up:   int64(float64(up) / sec),
			})
			if extra := len(w.traffic) - uiTrafficPoints; extra > 0 {
				w.traffic = append([]uiTrafficSample(nil), w.traffic[extra:]...)
			}
		}
	}
	w.lastTrafficIn, w.lastTrafficOut, w.lastTrafficAt = st.BytesIn, st.BytesOut, now

	if w.status.key() == st.key() {
		w.mu.Unlock()
		return
	}
	w.status = st
	hwnd := w.hwnd
	w.mu.Unlock()
	if hwnd != 0 {
		procInvalidateRect.Call(uintptr(hwnd), 0, 0)
	}
}

// statusSnapshot 取当前状态条内容的副本。
func (w *logWindow) statusSnapshot() windowStatus {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.status
}

// trafficSnapshot 取实时吞吐采样的副本（绘制在锁外进行，避免拉长窗口锁的持有时间）。
func (w *logWindow) trafficSnapshot() []uiTrafficSample {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]uiTrafficSample(nil), w.traffic...)
}

func (w *logWindow) handle() windows.Handle {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hwnd
}

func (w *logWindow) editHandle() windows.Handle {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.edit
}

// ensure 创建窗口（只尝试一次）并等待其就绪。
func (w *logWindow) ensure() error {
	w.once.Do(func() { go w.loop() })
	<-w.ready
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}

// show 显示窗口（必要时创建），并把它带到前台。
func (w *logWindow) show() error {
	if err := w.ensure(); err != nil {
		return err
	}
	h := w.handle()
	if h == 0 {
		return fmt.Errorf("日志窗口不可用")
	}
	w.mu.Lock()
	wantMax := w.wantMax
	w.mu.Unlock()
	// SW_SHOW 只激活、不还原；最小化的窗口要再补一次 SW_RESTORE。
	// 不直接用 SW_RESTORE：它会把用户手动最大化的窗口还原成普通大小。
	cmd := uintptr(swShow)
	if wantMax {
		cmd = swShowMaximize
	}
	procShowWindow.Call(uintptr(h), cmd)
	if iconic, _, _ := procIsIconic.Call(uintptr(h)); iconic != 0 {
		procShowWindow.Call(uintptr(h), swRestore)
	}
	procSetForegroundWindow.Call(uintptr(h))
	return nil
}

// hide 隐藏窗口（窗口尚未创建时是空操作）。
func (w *logWindow) hide() {
	if h := w.handle(); h != 0 {
		procShowWindow.Call(uintptr(h), swHide)
	}
}

func (w *logWindow) visible() bool {
	h := w.handle()
	if h == 0 {
		return false
	}
	r, _, _ := procIsWindowVisible.Call(uintptr(h))
	return r != 0
}

// toggle 显示/隐藏窗口。
func (w *logWindow) toggle() error {
	if w.visible() {
		w.hide()
		return nil
	}
	return w.show()
}

// loop 是窗口线程：创建窗口 + 跑消息循环。
// 消息循环必须始终在同一个 OS 线程上，因此用 LockOSThread 钉住。
func (w *logWindow) loop() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	hwnd, edit, err := w.create()

	w.mu.Lock()
	w.hwnd, w.edit, w.err = hwnd, edit, err
	dpi := w.dpi
	w.mu.Unlock()

	if err == nil {
		// 字体与布局依赖控件句柄，必须在句柄落到结构体之后再套用
		w.applyFont(dpi)
		w.layout()
		w.renderAll() // 回填窗口创建前产生的日志（按样式重画）
	}
	close(w.ready)

	if err != nil {
		return
	}

	var msg msgT
	for {
		r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&msg)), 0, 0, 0)
		if int32(r) <= 0 { // 0 = WM_QUIT，-1 = 出错
			return
		}
		procTranslateMessage.Call(uintptr(unsafe.Pointer(&msg)))
		procDispatchMessageW.Call(uintptr(unsafe.Pointer(&msg)))
	}
}

func (w *logWindow) create() (windows.Handle, windows.Handle, error) {
	// GetModuleHandleW(NULL) → 本进程 exe 的模块句柄（注册窗口类需要）
	hInst, _, callErr := procGetModuleHandleW.Call(0)
	if hInst == 0 {
		return 0, 0, fmt.Errorf("获取模块句柄失败: %v", callErr)
	}

	// 深浅两套配色的画刷都在这里建好：切换系统主题时整套替换，见 applySystemTheme
	darkSet, lightSet := buildBrushes(themeDark), buildBrushes(themeLight)
	theme := lightSet
	if systemThemeDark() {
		theme = darkSet
	}

	dpi := windowDPI(0)
	cursor, _, _ := procLoadCursorW.Call(0, 32512) // IDC_ARROW
	bigIcon := iconHandle(icon.ICO, int32(procGetSystemMetricsInt(smCXIcon)), int32(procGetSystemMetricsInt(smCYIcon)), dpi)
	smallIcon := iconHandle(icon.ICO, int32(procGetSystemMetricsInt(smCXSmIcon)), int32(procGetSystemMetricsInt(smCYSmIcon)), dpi)

	cls := wndClassExT{
		WndProc:  syscall.NewCallback(wndProc),
		Instance: windows.Handle(hInst),
		Icon:     bigIcon,
		Cursor:   windows.Handle(cursor),
		// 背景画刷留空：客户区由 WM_PAINT 自己画（顶部状态条要能半透明地压在
		// 模糊材质上），同时避免系统先擦一遍背景带来的闪烁。
		Background: 0,
		ClassName:  classNamePtr,
		IconSm:     smallIcon,
	}
	cls.Size = uint32(unsafe.Sizeof(cls))
	if r, _, callErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&cls))); r == 0 {
		return 0, 0, fmt.Errorf("注册窗口类失败: %v", callErr)
	}

	// 位置与大小：优先用上次记住的（并确认还落在某个显示器上）
	pos, wantMax := savedWindowPos(dpi)
	if wantMax {
		w.mu.Lock()
		w.wantMax = true
		w.mu.Unlock()
	}

	// 注意参数顺序：CreateWindowExW(exStyle, 类名, 窗口标题, style, ...)
	hwnd, _, callErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(classNamePtr)),
		uintptr(unsafe.Pointer(windowTitlePtr)),
		wsOverlappedWindow|wsClipChildren|wsClipSiblings,
		uintptr(uint32(pos.X)), uintptr(uint32(pos.Y)),
		uintptr(uint32(pos.W)), uintptr(uint32(pos.H)),
		0, 0, hInst, 0,
	)
	if hwnd == 0 {
		return 0, 0, fmt.Errorf("创建窗口失败: %v", callErr)
	}

	// 日志卡片：只读多行编辑框，负责划选/复制/滚动等交互（保留系统行为）。
	// 优先用 msftedit 的富文本控件（可按级别上色），拿不到就退回普通 EDIT。
	ensureRichEdit()
	edit, _, callErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(richEditClass)),
		0,
		wsChild|wsVisible|wsVScroll|esMultiline|esAutoVScroll|esReadOnly,
		0, 0, 100, 100,
		hwnd, 0, hInst, 0,
	)
	if edit == 0 {
		return 0, 0, fmt.Errorf("创建日志控件失败: %v", callErr)
	}

	// 过滤输入框：单行 EDIT，摆在卡片工具条左侧（几何见 computeUILayout）。
	filter, _, callErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(plainEditClass)),
		0,
		wsChild|wsVisible|esLeft|esAutoHScroll,
		0, 0, 10, 10,
		hwnd, 0, hInst, 0,
	)
	if filter == 0 {
		return 0, 0, fmt.Errorf("创建过滤输入框失败: %v", callErr)
	}
	if cue := utf16Ptr("过滤日志…"); cue != nil {
		procSendMessageW.Call(uintptr(filter), emSetCueBanner, ecbTrue, uintptr(unsafe.Pointer(cue)))
	}

	// 站点面板的域名输入框：与过滤框同一种单行 EDIT，只是只在面板打开时显示。
	siteEdit, _, callErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(plainEditClass)),
		0,
		wsChild|esLeft|esAutoHScroll,
		0, 0, 10, 10,
		hwnd, 0, hInst, 0,
	)
	if siteEdit == 0 {
		return 0, 0, fmt.Errorf("创建站点输入框失败: %v", callErr)
	}
	if cue := utf16Ptr("输入域名，例如 huggingface.co"); cue != nil {
		procSendMessageW.Call(uintptr(siteEdit), emSetCueBanner, ecbTrue, uintptr(unsafe.Pointer(cue)))
	}

	// 诊断面板的域名输入框：与站点输入框同一种单行 EDIT，只在诊断面板打开时显示。
	probeEdit, _, callErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(plainEditClass)),
		0,
		wsChild|esLeft|esAutoHScroll,
		0, 0, 10, 10,
		hwnd, 0, hInst, 0,
	)
	if probeEdit == 0 {
		return 0, 0, fmt.Errorf("创建诊断输入框失败: %v", callErr)
	}
	if cue := utf16Ptr(uiProbeInputCue); cue != nil {
		procSendMessageW.Call(uintptr(probeEdit), emSetCueBanner, ecbTrue, uintptr(unsafe.Pointer(cue)))
	}

	// 键盘：让 Tab / Esc 能从真控件回到窗口的焦点顺序（见 editSubclassProc）
	installEditSubclass(windows.Handle(edit), subclassLogEdit)
	installEditSubclass(windows.Handle(filter), subclassFilter)
	installEditSubclass(windows.Handle(siteEdit), subclassSiteInput)
	installEditSubclass(windows.Handle(probeEdit), subclassProbeInput)

	w.mu.Lock()
	w.theme, w.themeDarkSet, w.themeLightSet, w.dpi = theme, darkSet, lightSet, dpi
	w.filter, w.siteEdit, w.probeEdit, w.icon = windows.Handle(filter), windows.Handle(siteEdit), windows.Handle(probeEdit), smallIcon
	w.mu.Unlock()

	// 常规窗口样式：只把标题栏的明暗交给系统（跟随系统深浅色设置）。
	applyWindowChrome(windows.Handle(hwnd), theme)

	applyEditTheme(windows.Handle(edit), theme.dark)
	initEditColors(windows.Handle(edit), theme)

	// 悬浮提示：贴在窗口上，鼠标移到胶囊/按钮上时显示说明（建不出来也不影响其他功能）
	w.createTooltip(windows.Handle(hwnd))

	return windows.Handle(hwnd), windows.Handle(edit), nil
}

// —— 子控件的键盘接管 ——
//
// 日志区、过滤框、站点输入框都是真控件：焦点在它们身上时，Tab / Esc 默认不会回到
// 父窗口，键盘用户会困在输入框里。这里用 SetWindowSubclass 把这三个键转成窗口消息
// （wmAppTab / wmAppEscape / wmAppSiteEnter），父窗口再按自己的焦点顺序处理。
// 拿不到 comctl32 的 SetWindowSubclass 时静默退化：鼠标操作与其余键盘行为不受影响。

const (
	subclassLogEdit    = 0 // 日志区：Tab 从「第一个 / 最后一个停靠点」继续
	subclassFilter     = 1 // 过滤框
	subclassSiteInput  = 2 // 站点输入框
	subclassProbeInput = 3 // 诊断输入框
)

var (
	comctl32              = windows.NewLazySystemDLL("comctl32.dll")
	procSetWindowSubclass = comctl32.NewProc("SetWindowSubclass")
	procDefSubclassProc   = comctl32.NewProc("DefSubclassProc")
	subclassProcPtr       = syscall.NewCallback(editSubclassProc)

	// subclassReady 表示至少有一个子控件成功装上了子类过程（测试据此决定是否跳过）。
	subclassReady bool
)

// editSubclassProc 是子控件的窗口过程：只接管键盘，其余原样交回。
func editSubclassProc(hwnd, msg, wparam, lparam, id, ref uintptr) uintptr {
	if msg == wmKeyDown {
		parent, _, _ := procGetParent.Call(hwnd)
		switch wparam {
		case vkTab:
			// 低两位：1 = Shift+Tab，其余位放「从哪个控件来」（见 subclass* 常量）
			flags := ref << 1
			if keyShiftDown() {
				flags |= 1
			}
			procSendMessageW.Call(parent, wmAppTab, flags, 0)
			return 0
		case vkEscape:
			procSendMessageW.Call(parent, wmAppEscape, 0, 0)
			return 0
		case vkReturn:
			if ref == subclassSiteInput {
				procSendMessageW.Call(parent, wmAppSiteEnter, 0, 0)
				return 0
			}
			if ref == subclassProbeInput {
				procSendMessageW.Call(parent, wmAppProbeEnter, 0, 0)
				return 0
			}
		}
	}
	ret, _, _ := procDefSubclassProc.Call(hwnd, msg, wparam, lparam)
	return ret
}

// installEditSubclass 给子控件装子类过程（失败就算了：Tab 会退化成原来的行为）。
func installEditSubclass(h windows.Handle, role uintptr) {
	if h == 0 || procSetWindowSubclass.Find() != nil {
		return
	}
	if r, _, _ := procSetWindowSubclass.Call(uintptr(h), subclassProcPtr, 1, role); r != 0 {
		subclassReady = true
	}
}

// applyEditTheme 让日志卡片的滚动条跟随深浅色（uxtheme 的两套现成类名）。
func applyEditTheme(edit windows.Handle, dark bool) {
	if edit == 0 {
		return
	}
	name := "Explorer"
	if dark {
		name = "DarkMode_Explorer"
	}
	setWindowTheme(edit, name)
}

// newSolidBrush 创建一个实心画刷（hollow 表示创建失败）。
func newSolidBrush(color uint32) uintptr {
	b, _, _ := procCreateSolidBrush.Call(uintptr(color))
	return b
}

// buildBrushes 复制一份配色并备好 GDI 对象（颜色是纯数值，只有画刷/画笔需要创建）。
//
// 发丝线用 1 物理像素：不随 DPI 放大（高 DPI 下细线更精致），因此不需要随 DPI 重建。
func buildBrushes(t uiTheme) uiTheme {
	t.bgBrush = newSolidBrush(t.bg)
	t.cardBrush = newSolidBrush(t.cardBG)
	t.elevatedBrush = newSolidBrush(t.elevated)
	t.accentBrush = newSolidBrush(t.accent)
	t.okBrush = newSolidBrush(t.ok)
	t.warnBrush = newSolidBrush(t.warn)
	t.offBrush = newSolidBrush(t.off)
	t.hoverBrush = newSolidBrush(t.hover)
	t.inputBrush = newSolidBrush(t.input)
	t.glassBrush = newSolidBrush(t.glass)
	t.rimBrush = newSolidBrush(t.rim)
	t.shadeBrush = newSolidBrush(t.shade)
	t.hairlineBrush = newSolidBrush(t.hairline)
	t.hairlinePen = newPen(t.hairline)
	t.textPen = newPen(t.text)
	// NULL_PEN / NULL_BRUSH：胶囊只要填充、焦点环只要描边（RoundRect 必须各选入一支）
	t.nullPen, _, _ = procGetStockObject.Call(nullPenId)
	t.nullBrush, _, _ = procGetStockObject.Call(nullBrushId)
	return t
}

// newPen 创建 1 像素实线画笔，失败返回 0。
func newPen(color uint32) uintptr {
	pen, _, _ := procCreatePen.Call(psSolid, 1, uintptr(color))
	return pen
}

// applySystemTheme 在系统于浅色/深色之间切换时（WM_THEMECHANGED）重建界面外观：
// 换整套配色与画刷（不新建、不删除任何 GDI 对象）＋ 标题栏与日志卡片主题 ＋
// 让系统绘制的菜单（托盘右键、窗口右键）立刻换肤，然后重绘。无需重启通途。
func (w *logWindow) applySystemTheme(hwnd windows.Handle) {
	w.mu.Lock()
	theme, edit := w.themeLightSet, w.edit
	if systemThemeDark() {
		theme = w.themeDarkSet
	}
	if theme.bgBrush == 0 && theme.cardBrush == 0 {
		w.mu.Unlock()
		return // 画刷还没建好（窗口创建中）：保持现状
	}
	w.theme = theme
	w.mu.Unlock()

	// 常规窗口样式：标题栏的明暗跟着主题走。
	applyWindowChrome(hwnd, theme)
	applyEditTheme(windows.Handle(edit), theme.dark)
	enableDarkMenus() // FlushMenuThemes：菜单立即换肤

	w.layout()
	procInvalidateRect.Call(uintptr(hwnd), 0, 1)
	if edit != 0 {
		// 日志是逐段上色的：换主题要整体重画，颜色才会跟着换（不是只刷一次背景）
		initEditColors(windows.Handle(edit), theme)
		w.renderAll()
	}
	if filter := w.filterHandle(); filter != 0 {
		procInvalidateRect.Call(uintptr(filter), 0, 1) // 过滤框底色跟着主题走
	}
}

// applyWindowChrome 套用常规窗口样式：只把标题栏的明暗交给 DWM，让窗口跟随系统的深浅色。
//
// 这里刻意**不做**「液态玻璃」/系统背景材质，原因（真机实测，Windows 11 24H2 + GDI 自绘）：
//
//   - DwmExtendFrameIntoClientArea(-1) 会把整块客户区变成 DWM 的「玻璃」，我们 GDI 画上去的
//     像素会被按材质的不透明度重新合成——实色被冲淡到 60%~80%，深色主题下浅色文字直接糊到
//     看不见；壁纸偏亮时材质本身还会发白，等于给窗口蒙一层白纱。
//   - 不伸框只设 DWMWA_SYSTEMBACKDROP_TYPE（云母）虽然客户区安全，但也只是标题栏多一层磨砂，
//     与「常规窗口」的观感差别很小。
//   - 未公开的 SetWindowCompositionAttribute（亚克力）在本机（以及新款 Windows 上）返回成功
//     却不生效，同样会把客户区冲淡。
//
// 结论：GDI 自绘的窗口就老老实实用系统默认外观——标题栏跟随主题、圆角交给系统默认处理，
// 客户区由我们铺不透明底色，颜色才落得准、文字才够清楚。
func applyWindowChrome(hwnd windows.Handle, theme uiTheme) {
	setTitleBarTheme(hwnd, theme.dark)
}

// applyFont 按 DPI 创建 UI 字体并套用到日志控件。
// 状态条是自绘的，因此两份字体（正文 / 标题）都要留在结构体里供绘制使用。
func (w *logWindow) applyFont(dpi uint32) {
	body := createUIFont(uiFontPT, fwNormal, dpi)
	title := createUIFont(uiTitlePT, fwSemiBold, dpi)
	stat := createUIFont(uiFontStatPT, fwSemiBold, dpi)
	if body == 0 {
		return
	}
	if title == 0 {
		title = body
	}
	if stat == 0 {
		stat = title
	}
	w.mu.Lock()
	w.font, w.fontTitle, w.fontStat, w.dpi = body, title, stat, dpi
	edit, filter, theme := w.edit, w.filter, w.theme
	w.mu.Unlock()
	if edit != 0 {
		procSendMessageW.Call(uintptr(edit), wmSetFont, body, 1)
		initEditColors(edit, theme) // 换字体重设一次默认字色，避免落在系统默认的黑字上
	}
	if filter != 0 {
		procSendMessageW.Call(uintptr(filter), wmSetFont, body, 1)
	}
}

// createUIFont 按磅值与字重创建 UI 字体（DPI 缩放），失败返回 0。
func createUIFont(pt, weight int32, dpi uint32) uintptr {
	px := pt * int32(dpi) / 72 // 磅 → 像素
	face := utf16Ptr(uiFaceName)
	font, _, _ := procCreateFontW.Call(
		uintptr(-px), 0, 0, 0, uintptr(weight), 0, 0, 0,
		defaultCharset, 0, 0, cleartypeQuality, 0,
		uintptr(unsafe.Pointer(face)),
	)
	return font
}

// layout 摆放子控件并刷新几何缓存。
//
// 几何全部由 computeUILayout 算出（绘制、命中判定、子控件摆放共用同一份，见
// ui_layout_windows.go），这里只负责把过滤框与日志控件挪到算好的位置。
func (w *logWindow) layout() {
	hwnd := w.handle()
	edit, filter, siteEdit, probeEdit := w.editHandle(), w.filterHandle(), w.siteEditHandle(), w.probeEditHandle()
	if hwnd == 0 || edit == 0 {
		return
	}
	l := w.ensureLayout()
	if panel := w.panelSnapshot(); panel.Open {
		// 面板打开：日志与过滤框让位，只摆当前面板自己的输入框。
		procShowWindow.Call(uintptr(edit), swHide)
		if filter != 0 {
			procShowWindow.Call(uintptr(filter), swHide)
		}
		if panel.Kind == uiPanelProbe {
			if siteEdit != 0 {
				procShowWindow.Call(uintptr(siteEdit), swHide)
			}
			if probeEdit != 0 && l.ProbeInput.Right > l.ProbeInput.Left {
				moveWindow(probeEdit, l.ProbeInput)
				procShowWindow.Call(uintptr(probeEdit), swShow)
			} else if probeEdit != 0 {
				procShowWindow.Call(uintptr(probeEdit), swHide)
			}
			return
		}
		if probeEdit != 0 {
			procShowWindow.Call(uintptr(probeEdit), swHide)
		}
		if siteEdit != 0 && l.SiteInput.Right > l.SiteInput.Left {
			moveWindow(siteEdit, l.SiteInput)
			procShowWindow.Call(uintptr(siteEdit), swShow)
		} else if siteEdit != 0 {
			procShowWindow.Call(uintptr(siteEdit), swHide)
		}
		return
	}
	if siteEdit != 0 {
		procShowWindow.Call(uintptr(siteEdit), swHide)
	}
	if probeEdit != 0 {
		procShowWindow.Call(uintptr(probeEdit), swHide)
	}
	if l.Edit.Right <= l.Edit.Left || l.Edit.Bottom <= l.Edit.Top {
		return
	}
	// 日志控件在 WM_SIZE 之后会把视图拉回开头（RichEdit 的行为），
	// 因此先记下用户的阅读位置，缩放后再补回来。
	atBottom, first := editAtBottom(edit), editFirstVisibleLine(edit)
	moveWindow(edit, l.Edit)
	procShowWindow.Call(uintptr(edit), swShow)
	if filter != 0 {
		if l.Filter.Right > l.Filter.Left {
			moveWindow(filter, l.Filter)
			procShowWindow.Call(uintptr(filter), swShow)
		} else {
			procShowWindow.Call(uintptr(filter), swHide) // 窗口太窄：先藏起过滤框
		}
	}
	preserveEditView(edit, atBottom, first)
}

// siteEditHandle 返回站点面板的输入框句柄。
func (w *logWindow) siteEditHandle() windows.Handle {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.siteEdit
}

// probeEditHandle 返回诊断面板的输入框句柄。
func (w *logWindow) probeEditHandle() windows.Handle {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.probeEdit
}

// panelSnapshot 取卡片区面板的当前状态（打开与否、哪种面板、列表 / 诊断目标）。
// 视图由单一的 uiView 决定，因此不可能同时出现站点与诊断面板；日志视图返回零值。
func (w *logWindow) panelSnapshot() uiPanelState {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch w.view {
	case uiViewProbe:
		p := uiPanelState{
			Open: true, Kind: uiPanelProbe, ProbeHost: w.probeTarget, ProbeBusy: w.probeBusy,
			ProbeActions: uiProbeActions(w.probeResult, w.probeBusy, w.probeErr, w.status.TodoN),
		}
		if w.probeResult != nil {
			p.ProbeVerdict = w.probeResult.Verdict.Word()
		}
		return p
	case uiViewSites:
		return uiPanelState{Open: true, Kind: uiPanelSites, Sites: append([]uiSite(nil), w.sites...)}
	case uiViewOverview:
		return uiPanelState{Open: true, Kind: uiPanelOverview}
	default:
		return uiPanelState{}
	}
}

// ensureLayout 返回当前几何；客户区尺寸、DPI 或状态项一变就重算。
// 只在窗口线程调用（绘制与鼠标消息都走这里，因此不会出现两个线程同时算几何）。
func (w *logWindow) ensureLayout() uiLayout {
	hwnd := w.handle()
	if hwnd == 0 {
		return uiLayout{}
	}
	var r rectT
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&r)))
	w.mu.Lock()
	cur, dpi, okW, okH, okKey := w.uiLayout, w.dpi, w.layoutW, w.layoutH, w.layoutKey
	w.mu.Unlock()

	// 几何依赖：客户区尺寸 + DPI + 状态项的标签 + 标题与状态词（它们的宽度决定第一行怎么分）。
	// 任何一项变了就重算——否则会拿旧几何画新内容（例如标题被当成空串而不画）。
	st := w.statusSnapshot()
	panel := w.panelSnapshot()
	key := strconv.FormatUint(uint64(dpi), 10) + "|" + st.Title + "|" + st.State + "|" +
		itemFingerprint(modeItems(st.Items)) + "|" + strconv.Itoa(st.TodoN) + "|" +
		strconv.FormatBool(st.Paused) + // 暂停 / 恢复的标签不同，几何（按钮宽度）随之变
		"|" + panelFingerprint(panel) // 站点面板：打开与否、有哪些行都影响几何
	if okW == r.Right && okH == r.Bottom && okKey == key && cur.Regions != nil {
		return cur
	}
	l := computeUILayout(r.Right, r.Bottom, dpi, st, panel, w.measureText, w.measureTitle)
	// 焦点所在的控件可能已经不在这一帧里（例如站点面板被关掉）：清掉，避免按回车
	// 去激活一个已经看不见的按钮。
	if id := w.focusIDValue(); id != "" && !l.hasRegion(id) {
		w.setFocusID("")
	}
	w.mu.Lock()
	w.uiLayout, w.layoutW, w.layoutH, w.layoutKey = l, r.Right, r.Bottom, key
	w.mu.Unlock()
	// 把几何同步给控制端口（真机脚本按控件 ID 精确点击用，见 ui_snapshot_windows.go）。
	recordUILayout(l, r.Right, r.Bottom, st)
	return l
}

// itemFingerprint 把状态项（动作 + 标签）拼成短串：几何只依赖它，内容变了就重算。
func itemFingerprint(items []windowStatusItem) string {
	var b strings.Builder
	for _, it := range items {
		b.WriteString(it.Action)
		b.WriteByte(':')
		b.WriteString(it.Label)
		b.WriteByte('|')
	}
	return b.String()
}

// panelFingerprint 把站点面板状态拼成短串（打开与否 + 每一行的域名与反代开关）。
// 行数变化会改变几何，因此必须进 ensureLayout 的缓存键。
func panelFingerprint(p uiPanelState) string {
	var b strings.Builder
	if p.Open {
		if p.Kind == uiPanelProbe {
			b.WriteByte('p')
			b.WriteByte('|')
			b.WriteString(p.ProbeHost) // 目标域名进快照，也让布局缓存在目标变化时重算
			// 进度与结论不改变几何，但必须让缓存失效一次，快照才能跟着更新：
			// 真机脚本靠它在「诊断中 → 完成」这一刻改变主意。
			if p.ProbeBusy {
				b.WriteByte('|')
				b.WriteByte('b')
			}
			b.WriteByte('|')
			b.WriteString(p.ProbeVerdict)
			// 动作按钮的有无也改变几何（多一行按钮会顶起建议区），必须进缓存键。
			for _, a := range p.ProbeActions {
				b.WriteByte('|')
				b.WriteString(a.ID)
				if a.Dim {
					b.WriteByte('!')
				}
			}
		} else if p.Kind == uiPanelOverview {
			b.WriteByte('o')
		} else {
			b.WriteByte('s')
		}
	} else {
		b.WriteByte('0')
	}
	for _, s := range p.Sites {
		b.WriteByte('|')
		b.WriteString(s.Pattern)
		if s.MITM {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
	}
	return b.String()
}

// measureText 用正文字体量一段文本的像素宽度（注入给几何计算用）。
func (w *logWindow) measureText(s string) int32 {
	w.mu.Lock()
	font, title, dpi := w.font, w.fontTitle, w.dpi
	w.mu.Unlock()
	if font == 0 {
		font = title
	}
	return measureWith(w.handle(), s, font, dpi)
}

// measureTitle 用标题字体量一段文本的宽度（标题字号更大，必须单独量）。
func (w *logWindow) measureTitle(s string) int32 {
	w.mu.Lock()
	font, dpi := w.fontTitle, w.dpi
	w.mu.Unlock()
	return measureWith(w.handle(), s, font, dpi)
}

// measureWith 用给定字体量一段文本的宽度（内部借还一次窗口 DC）。
//
// 字体不可用时按字号粗估：宁可位置略偏，也不要算出 0 宽导致内容叠在一起。
func measureWith(hwnd windows.Handle, s string, font uintptr, dpi uint32) int32 {
	fallback := func() int32 { return int32(len([]rune(s))) * scaleDPI(uiFontPT+3, dpi) }
	if s == "" {
		return 0
	}
	if font == 0 {
		return fallback()
	}
	hdc, _, _ := procGetDC.Call(uintptr(hwnd))
	if hdc == 0 {
		return fallback()
	}
	old, _, _ := procSelectObject.Call(hdc, font)
	width := textWidth(hdc, s)
	procSelectObject.Call(hdc, old)
	procReleaseDC.Call(uintptr(hwnd), hdc)
	return width
}

// moveWindow 把子控件摆到算好的矩形上（bRepaint=1：位置变了就重画）。
func moveWindow(hwnd windows.Handle, r rectT) {
	if hwnd == 0 || r.Right <= r.Left || r.Bottom <= r.Top {
		return
	}
	procMoveWindow.Call(uintptr(hwnd), uintptr(r.Left), uintptr(r.Top),
		uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), 1)
}

func (w *logWindow) filterHandle() windows.Handle {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.filter
}

// preserveEditView 在控件尺寸变化后把阅读位置放回原处：
// 原本停在末尾的就继续停在末尾（日志仍跟随最新），往上翻看的就留在原来那一行附近。
func preserveEditView(edit windows.Handle, atBottom bool, first int32) {
	if edit == 0 {
		return
	}
	if atBottom {
		scrollEditToBottom(edit)
		return
	}
	if d := first - editFirstVisibleLine(edit); d != 0 {
		procSendMessageW.Call(uintptr(edit), emLineScroll, 0, uintptr(d))
	}
}

// paint 处理 WM_PAINT：整帧先画到内存 DC，再一次性 BitBlt 上屏。
//
// 双缓冲把「铺底色 → 画卡片 → 画状态条」合成一次可见更新，缩放窗口或状态刷新时
// 不会再看到中间态（闪烁）。内存 DC 按客户区尺寸缓存，尺寸不变就复用。
func (w *logWindow) paint(hwnd windows.Handle) {
	var ps paintStructT
	hdc, _, _ := procBeginPaint.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))
	if hdc == 0 {
		return
	}
	defer procEndPaint.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&ps)))

	var r rectT
	procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&r)))
	if back := w.beginFrame(hdc, r); back != 0 {
		w.paintClient(back, r)
		procBitBlt.Call(hdc, 0, 0, uintptr(r.Right), uintptr(r.Bottom), back, 0, 0, srcCopy)
		return
	}
	w.paintClient(hdc, r) // 内存 DC 建不出来时直接画（能用比完美重要）
}

// beginFrame 准备整帧离屏 DC（按客户区尺寸缓存；尺寸变了才重建）。
func (w *logWindow) beginFrame(hdc uintptr, r rectT) uintptr {
	if r.Right <= 0 || r.Bottom <= 0 {
		return 0
	}
	if w.memDC != 0 && w.memW == r.Right && w.memH == r.Bottom {
		return w.memDC
	}
	w.releaseFrame()
	mem, _, _ := procNewMemDC.Call(hdc)
	if mem == 0 {
		return 0
	}
	bmp, _, _ := procNewMemBmp.Call(hdc, uintptr(r.Right), uintptr(r.Bottom))
	if bmp == 0 {
		procFreeDC.Call(mem)
		return 0
	}
	procSelectObject.Call(mem, bmp)
	w.memDC, w.memBmp, w.memW, w.memH = mem, bmp, r.Right, r.Bottom
	return mem
}

// releaseFrame 释放离屏 DC 与位图（窗口销毁 / 尺寸变化时）。
func (w *logWindow) releaseFrame() {
	if w.memDC != 0 {
		procFreeDC.Call(w.memDC)
		w.memDC = 0
	}
	if w.memBmp != 0 {
		procFreeObject.Call(w.memBmp)
		w.memBmp = 0
	}
	w.memW, w.memH = 0, 0
}

// paintClient 把客户区里「不属于子控件」的部分画到任意 DC：顶部状态条 + 日志卡片。
// （日志控件与过滤框嵌在卡片里，卡片本身在控件外侧，这里负责它。）
//
// WM_PAINT 与 WM_PRINTCLIENT 共用这里，因此截图/打印工具（PrintWindow / PowerToys /
// 共享软件）也能拿到完整画面，而不是一片空白。
func (w *logWindow) paintClient(hdc uintptr, client rectT) {
	w.mu.Lock()
	theme := w.theme
	w.mu.Unlock()
	if theme.bgBrush != 0 {
		// 客户区始终铺一层主题底色：自绘内容必须落在不透明像素上，颜色才可控、文字才清晰
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&client)), theme.bgBrush)
		// 底色之上再铺极淡的彩色光斑：玻璃卡片的半透明感来自「后面的底色不纯」。
		paintAurora(hdc, theme, client)
	}
	w.paintContent(hdc, w.ensureLayout())
}

// paintContent 按固定顺序画一帧的全部自绘内容：卡片底 → 面板行反馈 → 状态条与控件。
//
// 顺序是语义的一部分：站点行的整行悬停底色必须铺在「反代」胶囊与「删除」按钮之前，
// 否则会把它们盖住；而状态条文字在卡片之上，任何面板内容都不会压到它。
func (w *logWindow) paintContent(hdc uintptr, l uiLayout) {
	w.paintCard(hdc, l)
	if l.PanelOpen && l.PanelKind == uiPanelOverview {
		w.paintOverview(hdc, l)
	} else {
		w.paintPanel(hdc, l)
	}
	w.paintHeader(hdc, l)
}

// paintCard 画日志卡片本体：圆角底色 + 一圈 1 像素发丝线描边 + 工具条下的分隔线。
//
// 之所以由父窗口来铺这张卡片的底：日志控件与过滤框都是方形子控件，它们的四角会盖住
// 圆角；把它们缩进卡片内部（见 layout），卡片的圆角与内边距就完全由这里决定，
// 文字不会贴着边框。外扩 1 像素是因为描边要落在子控件外侧（子控件区域被 WS_CLIPCHILDREN 挖掉）。
func (w *logWindow) paintCard(hdc uintptr, l uiLayout) {
	w.mu.Lock()
	theme, dpi := w.theme, w.dpi
	w.mu.Unlock()
	if theme.hairlinePen == 0 || theme.cardBrush == 0 {
		return
	}
	card := l.Card
	if card.Right <= card.Left || card.Bottom <= card.Top {
		return
	}
	radius := scaleDPI(uiRadiusDIP, dpi)
	// 主卡片也是玻璃：顶亮底暗 + 上沿高光 / 下沿暗边 + 发丝描边。
	// RoundRect 的描边在子控件外侧（子控件区域被 WS_CLIPCHILDREN 挖掉），
	// 圆角与内边距完全由这里的几何决定。
	paintGlassCard(hdc, theme, card, radius, theme.cardBG, theme.cardBrush, false)

	// 工具条与日志区之间的发丝线：让「过滤」和「内容」在视觉上分开
	if sep := l.FilterSep; sep.Right > sep.Left && theme.hairlineBrush != 0 {
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&sep)), theme.hairlineBrush)
	}

	// 输入框的 1 像素描边：只靠底色差不够「像输入框」，加一圈发丝线把边界定出来
	// （画在子控件矩形之外，因此不会被它自己遮住）。日志模式与两种面板各有一个输入框。
	for _, f := range []rectT{l.Filter, l.SiteInput, l.ProbeInput} {
		if f.Right > f.Left {
			drawRectOutline(hdc, rectT{Left: f.Left - 1, Top: f.Top - 1, Right: f.Right + 1, Bottom: f.Bottom + 1}, theme.hairlineBrush)
		}
	}
}

// drawRectOutline 用给定画刷画一个 1 像素矩形描边（四条细边）。
func drawRectOutline(hdc uintptr, r rectT, brush uintptr) {
	if hdc == 0 || brush == 0 || r.Right <= r.Left || r.Bottom <= r.Top {
		return
	}
	edges := [4]rectT{
		{Left: r.Left, Top: r.Top, Right: r.Right, Bottom: r.Top + 1},
		{Left: r.Left, Top: r.Bottom - 1, Right: r.Right, Bottom: r.Bottom},
		{Left: r.Left, Top: r.Top, Right: r.Left + 1, Bottom: r.Bottom},
		{Left: r.Right - 1, Top: r.Top, Right: r.Right, Bottom: r.Bottom},
	}
	for i := range edges {
		procFillRect.Call(hdc, uintptr(unsafe.Pointer(&edges[i])), brush)
	}
}

// fillRoundRect 用给定画刷填一块圆角矩形；pen 为 0 表示不描边。
func fillRoundRect(hdc uintptr, r rectT, radius int32, brush, pen uintptr) {
	if hdc == 0 || brush == 0 || r.Right <= r.Left || r.Bottom <= r.Top {
		return
	}
	if pen == 0 {
		pen, _, _ = procGetStockObject.Call(nullPenId)
	}
	if radius < 0 {
		radius = 0
	}
	oldBrush, _, _ := procSelectObject.Call(hdc, brush)
	oldPen, _, _ := procSelectObject.Call(hdc, pen)
	procRoundRect.Call(hdc, uintptr(r.Left), uintptr(r.Top),
		uintptr(r.Right), uintptr(r.Bottom),
		uintptr(2*radius+2), uintptr(2*radius+2))
	procSelectObject.Call(hdc, oldPen)
	procSelectObject.Call(hdc, oldBrush)
}

// —— Liquid Glass 材质 ——
//
// GDI 没有真正的半透明合成（AlphaBlend 只能整块贴图，逐像素做代价太高），
// 这里用两个廉价但稳定的办法模拟玻璃：
//
//  1. 线性渐变：顶亮底暗，圆角裁剪用 Region，单次 GradientFill 完成；
//  2. 软光斑：同一色相的低透明度圆一层层套起来，远看就是模糊的光晕。
//
// 所有颜色都由主题底色预混出来，不在绘制时做 alpha，因此文字对比度仍可精确预测。

const gradientFillRectV = 1 // GRADIENT_FILL_RECT_V

type triVertexT struct {
	X, Y             int32
	Red, Green, Blue uint16
	Alpha            uint16
}

type gradientMeshT struct{ UpperLeft, LowerRight uint16 }

func vertexColor(c uint32) (uint16, uint16, uint16) {
	return uint16(c&0xFF) * 257, uint16((c>>8)&0xFF) * 257, uint16((c>>16)&0xFF) * 257
}

// fillRoundGradient 在圆角矩形内铺一层「顶→底」线性渐变。
// 渐变不可用（极老系统）时直接返回：调用方已经用纯色铺过底，界面不会缺块。
func fillRoundGradient(hdc uintptr, r rectT, radius int32, top, bottom uint32) {
	if hdc == 0 || r.Right <= r.Left || r.Bottom <= r.Top || procGradientFill.Find() != nil {
		return
	}
	if radius < 0 {
		radius = 0
	}
	saved, _, _ := procSaveDC.Call(hdc)
	rgn, _, _ := procCreateRoundRectRgn.Call(
		uintptr(r.Left), uintptr(r.Top), uintptr(r.Right+1), uintptr(r.Bottom+1),
		uintptr(2*radius+2), uintptr(2*radius+2))
	if rgn == 0 {
		procRestoreDC.Call(hdc, saved)
		return // 切不出圆角就保留纯色底，不画方角的渐变
	}
	procSelectClipRgn.Call(hdc, rgn)
	tr, tg, tb := vertexColor(top)
	br, bg, bb := vertexColor(bottom)
	verts := [2]triVertexT{
		{X: r.Left, Y: r.Top, Red: tr, Green: tg, Blue: tb, Alpha: 0xFF00},
		{X: r.Right, Y: r.Bottom, Red: br, Green: bg, Blue: bb, Alpha: 0xFF00},
	}
	mesh := gradientMeshT{UpperLeft: 0, LowerRight: 1}
	procGradientFill.Call(hdc, uintptr(unsafe.Pointer(&verts[0])), 2,
		uintptr(unsafe.Pointer(&mesh)), 1, gradientFillRectV)
	// 先还原 DC 再删 Region：Region 仍被 DC 选中时删除属于未定义行为。
	// SaveDC 失败（几乎不会）时不删，宁可留下一个句柄也不能动正在用的对象。
	if restored, _, _ := procRestoreDC.Call(hdc, saved); restored != 0 {
		procDeleteGDIObject.Call(rgn)
	}
}

// fillGradient 是矩形版的线性渐变（顶部状态条用）。
// 不改变 DC 的裁剪区与画笔，因此不需要 SaveDC/RestoreDC。
func fillGradient(hdc uintptr, r rectT, top, bottom uint32) {
	if hdc == 0 || r.Right <= r.Left || r.Bottom <= r.Top || procGradientFill.Find() != nil {
		return
	}
	tr, tg, tb := vertexColor(top)
	br, bg, bb := vertexColor(bottom)
	verts := [2]triVertexT{
		{X: r.Left, Y: r.Top, Red: tr, Green: tg, Blue: tb, Alpha: 0xFF00},
		{X: r.Right, Y: r.Bottom, Red: br, Green: bg, Blue: bb, Alpha: 0xFF00},
	}
	mesh := gradientMeshT{UpperLeft: 0, LowerRight: 1}
	procGradientFill.Call(hdc, uintptr(unsafe.Pointer(&verts[0])), 2,
		uintptr(unsafe.Pointer(&mesh)), 1, gradientFillRectV)
}

// paintGlassCard 画一块玻璃卡片：纯色打底（渐变不可用时仍是完整卡片）→
// 顶亮底暗的渐变 → 发丝描边 → 上沿高光与下沿暗边。
//
// hovered 为 true 时底色换成交互色，但高光/暗边保持同一套材质，
// 因此悬停只是「亮了一点」，不会变成另一种控件。
func paintGlassCard(hdc uintptr, theme uiTheme, r rectT, radius int32, base uint32, baseBrush uintptr, hovered bool) {
	if hdc == 0 || r.Right <= r.Left || r.Bottom <= r.Top || baseBrush == 0 {
		return
	}
	if hovered && theme.hoverBrush != 0 {
		base, baseBrush = theme.hover, theme.hoverBrush
	}
	fillRoundRect(hdc, r, radius, baseBrush, 0)

	// 渐变只铺在描边内侧 1 像素，避免把边框颜色盖掉。
	inner := rectT{Left: r.Left + 1, Top: r.Top + 1, Right: r.Right - 1, Bottom: r.Bottom - 1}
	if inner.Right > inner.Left && inner.Bottom > inner.Top {
		top := blend(base, rgb(255, 255, 255), 0.07)
		bottomA := 0.10
		if !theme.dark {
			// 浅色：顶部保持卡片本色（白上加白看不出来），只往下收一点点灰。
			// 收得太多会让白卡片显脏，也会把弱化文字压到 3.5:1 以下。
			top = base
			bottomA = 0.05
		}
		bottom := blend(base, rgb(0, 0, 0), bottomA)
		fillRoundGradient(hdc, inner, radius-1, top, bottom)
	}

	// 发丝描边：只在渐变的上面画 1 像素，边缘因此始终清楚。
	if theme.hairlinePen != 0 && theme.nullBrush != 0 {
		oldBrush, _, _ := procSelectObject.Call(hdc, theme.nullBrush)
		oldPen, _, _ := procSelectObject.Call(hdc, theme.hairlinePen)
		procRoundRect.Call(hdc, uintptr(r.Left), uintptr(r.Top),
			uintptr(r.Right), uintptr(r.Bottom),
			uintptr(2*radius+2), uintptr(2*radius+2))
		procSelectObject.Call(hdc, oldPen)
		procSelectObject.Call(hdc, oldBrush)
	}

	// 上沿高光 / 下沿暗边：两端缩进一个圆角，避免在弧线上出现硬头。
	inset := radius
	if inset*2 >= r.Right-r.Left {
		inset = (r.Right - r.Left) / 4
	}
	if theme.rimBrush != 0 {
		line := rectT{Left: r.Left + inset, Top: r.Top + 1, Right: r.Right - inset, Bottom: r.Top + 2}
		if line.Right > line.Left {
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&line)), theme.rimBrush)
		}
	}
	if theme.shadeBrush != 0 {
		line := rectT{Left: r.Left + inset, Top: r.Bottom - 2, Right: r.Right - inset, Bottom: r.Bottom - 1}
		if line.Right > line.Left {
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&line)), theme.shadeBrush)
		}
	}
}

// paintAurora 在窗口底上铺三团很淡的彩色光斑。玻璃卡片压在它上面，
// 半透明感就来自「底色不是纯色」——没有光斑时，深色玻璃和普通深灰没有区别。
//
// 每团光用 rings 层同心椭圆模拟模糊：外层几乎等于底色，越往里混入越多强调色。
func paintAurora(hdc uintptr, theme uiTheme, client rectT) {
	if hdc == 0 || client.Right <= client.Left || client.Bottom <= client.Top {
		return
	}
	w, h := client.Right-client.Left, client.Bottom-client.Top
	strength := 0.10
	if !theme.dark {
		strength = 0.06
	}
	blobs := []struct {
		cx, cy, rx, ry int32
		tint           uint32
		a              float64
	}{
		{client.Left + w/7, client.Top + h/6, w * 55 / 100, h * 70 / 100, theme.accent, strength},
		{client.Left + w*6/7, client.Top + h*4/5, w * 60 / 100, h * 75 / 100, theme.ok, strength * 0.7},
		{client.Left + w/2, client.Top + h/2, w * 45 / 100, h * 55 / 100, theme.accent, strength * 0.45},
	}
	oldBrush, _, _ := procSelectObject.Call(hdc, theme.bgBrush)
	oldPen, _, _ := procSelectObject.Call(hdc, theme.nullPen)
	defer func() {
		procSelectObject.Call(hdc, oldPen)
		procSelectObject.Call(hdc, oldBrush)
	}()

	const rings = 9
	for _, b := range blobs {
		if b.rx <= 0 || b.ry <= 0 {
			continue
		}
		for i := rings; i >= 1; i-- {
			// 外层 (i=rings) 几乎透明，内层 (i=1) 达到设定强度。
			a := b.a * float64(rings-i+1) / float64(rings)
			brush := newSolidBrush(blend(theme.bg, b.tint, a))
			if brush == 0 {
				continue
			}
			rx, ry := b.rx*int32(i)/rings, b.ry*int32(i)/rings
			procSelectObject.Call(hdc, brush)
			procEllipse.Call(hdc, uintptr(b.cx-rx), uintptr(b.cy-ry),
				uintptr(b.cx+rx), uintptr(b.cy+ry))
			procSelectObject.Call(hdc, oldBrush)
			procDeleteGDIObject.Call(brush)
		}
	}
}

// serviceLabel 把服务组 id 变成界面上的名字；未知 id 原样显示（配置里可能有新组）。
func serviceLabel(id string) string {
	switch id {
	case "steam":
		return "Steam"
	case "github":
		return "GitHub"
	default:
		return id
	}
}

// paintOverview 画概览（Dashboard）：四块统计卡 + 实时吞吐图 + 服务列表 + 最近活动。
//
// 数据都从当前状态/日志缓冲现取，几何只提供矩形——数值每秒都在变，不能缓存进布局。
func (w *logWindow) paintOverview(hdc uintptr, l uiLayout) {
	if hdc == 0 {
		return
	}
	w.mu.Lock()
	theme, font, titleFont, statFont, dpi := w.theme, w.font, w.fontTitle, w.fontStat, w.dpi
	status, hoverID := w.status, w.hoverID
	w.mu.Unlock()
	if font == 0 || len(l.Stats) == 0 {
		return
	}
	if titleFont == 0 {
		titleFont = font
	}
	if statFont == 0 {
		statFont = titleFont
	}
	procSetBkMode.Call(hdc, bkTransparent)

	radius := scaleDPI(uiTileRadiusDIP, dpi)
	pad := scaleDPI(12, dpi)
	smallH := scaleDPI(16, dpi)

	// —— 统计卡 ——
	total := status.BytesIn + status.BytesOut
	if total <= 0 {
		total = 1
	}
	activeFrac := float64(status.ActiveTunnels) / 20
	if activeFrac > 1 {
		activeFrac = 1
	}
	levelFrac := 0.0
	switch status.Level {
	case stateOK:
		levelFrac = 1
	case stateDegraded:
		levelFrac = 0.55
	}
	runSub := "服务未启动"
	if status.State != "" {
		runSub = status.State
	}
	if status.UptimeSec > 0 {
		runSub = "已运行 " + humanUptime(status.UptimeSec)
	}
	listen := status.Listen
	if listen == "" {
		listen = "本地代理未就绪"
	}
	values := []struct {
		label string
		value string
		sub   string
		color uint32
		frac  float64
	}{
		{"运行状态", status.State, runSub, theme.stateColor(status.Level), levelFrac},
		{"活跃隧道", strconv.FormatInt(status.ActiveTunnels, 10), listen, theme.text, activeFrac},
		{"总下行", humanBytes(status.BytesIn), "本次运行", theme.accent, float64(status.BytesIn) / float64(total)},
		{"总上行", humanBytes(status.BytesOut), "本次运行", theme.ok, float64(status.BytesOut) / float64(total)},
	}
	for i, r := range l.Stats {
		if i >= len(values) {
			break
		}
		v := values[i]
		// 每块统计卡都是一片小玻璃：顶亮底暗 + 发丝描边，深处也能看出独立层次。
		paintGlassCard(hdc, theme, r, radius, theme.elevated, theme.elevatedBrush, false)

		// 矮卡片先保数字：说明与进度条是锦上添花，不能挤到数字。
		h := r.Bottom - r.Top
		showSub := h >= scaleDPI(78, dpi)
		showBar := h >= scaleDPI(72, dpi)

		procSelectObject.Call(hdc, font)
		procSetTextColor.Call(hdc, uintptr(theme.faint))
		labelY := r.Top + pad + smallH/2
		drawTextLine(hdc, v.label, r.Left+pad, labelY, r.Right-r.Left-2*pad, dtLeft)

		valueBottom := r.Bottom - pad
		if showSub {
			valueBottom -= smallH
		}
		if showBar {
			valueBottom -= scaleDPI(10, dpi)
		}
		valueCY := (labelY + smallH/2 + valueBottom) / 2
		procSelectObject.Call(hdc, statFont)
		procSetTextColor.Call(hdc, uintptr(v.color))
		drawTextLine(hdc, v.value, r.Left+pad, valueCY, r.Right-r.Left-2*pad, dtLeft)

		procSelectObject.Call(hdc, font)
		if showSub {
			procSetTextColor.Call(hdc, uintptr(theme.muted))
			drawTextLine(hdc, v.sub, r.Left+pad, r.Bottom-pad-smallH/2,
				r.Right-r.Left-2*pad, dtLeft)
		}
		if !showBar {
			continue
		}
		// 进度条：只表达比例，不承担文字；轨道用发丝线，填充按卡片语义取色。
		bar := rectT{Left: r.Left + pad, Top: r.Bottom - scaleDPI(10, dpi),
			Right: r.Right - pad, Bottom: r.Bottom - scaleDPI(6, dpi)}
		fillRoundRect(hdc, bar, scaleDPI(2, dpi), theme.hairlineBrush, 0)
		if v.frac > 0 && v.frac <= 1 && bar.Right > bar.Left {
			fill := bar
			fill.Right = bar.Left + int32(float64(bar.Right-bar.Left)*v.frac)
			brush := theme.accentBrush
			if i == 0 {
				switch status.Level {
				case stateOK:
					brush = theme.okBrush
				case stateDegraded:
					brush = theme.warnBrush
				default:
					brush = theme.offBrush
				}
			}
			if i == 3 {
				brush = theme.okBrush
			}
			fillRoundRect(hdc, fill, scaleDPI(2, dpi), brush, 0)
		}
	}

	// —— 实时吞吐图 ——
	titleH := scaleDPI(uiChartTitleDIP, dpi)
	if l.Chart.Right > l.Chart.Left {
		chartHover := hoverID == uiIDChartCard
		paintGlassCard(hdc, theme, l.Chart, radius, theme.elevated, theme.elevatedBrush, chartHover)
		procSelectObject.Call(hdc, titleFont)
		procSetTextColor.Call(hdc, uintptr(theme.text))
		drawTextLine(hdc, "实时吞吐", l.Chart.Left+pad, l.Chart.Top+titleH/2,
			l.Chart.Right-l.Chart.Left-2*pad, dtLeft)
		// 图例靠右：↓ 下行（强调色）/ ↑ 上行（绿）。
		procSelectObject.Call(hdc, font)
		legend := "↓ 下行   ↑ 上行"
		lw := textWidth(hdc, legend)
		if lw > 0 {
			procSetTextColor.Call(hdc, uintptr(theme.faint))
			drawTextLine(hdc, legend, l.Chart.Right-pad-lw, l.Chart.Top+titleH/2, lw, dtLeft)
		}
		plot := l.ChartPlot
		if plot.Right > plot.Left && plot.Bottom > plot.Top {
			// 三条水平网格：只做刻度感，不画坐标轴文字（数值看统计卡）。
			for i := 1; i <= 3; i++ {
				y := plot.Top + int32(float64(plot.Bottom-plot.Top)*float64(i)/4)
				line := rectT{Left: plot.Left, Top: y, Right: plot.Right, Bottom: y + 1}
				procFillRect.Call(hdc, uintptr(unsafe.Pointer(&line)), theme.hairlineBrush)
			}
			traffic := w.trafficSnapshot()
			if len(traffic) == 0 {
				procSetTextColor.Call(hdc, uintptr(theme.faint))
				drawTextInRect(hdc, "等待流量…", plot, dtCenter)
			} else {
				max := int64(1)
				for _, s := range traffic {
					if s.Down > max {
						max = s.Down
					}
					if s.Up > max {
						max = s.Up
					}
				}
				slot := (plot.Right - plot.Left) / int32(uiTrafficPoints)
				if slot < 3 {
					slot = 3
				}
				barW := slot/2 - 1
				if barW < 2 {
					barW = 2
				}
				start := int32(uiTrafficPoints) - int32(len(traffic))
				if start < 0 {
					start = 0
				}
				plotH := plot.Bottom - plot.Top
				for i, s := range traffic {
					x := plot.Left + (start+int32(i))*slot
					if x+2*barW+1 > plot.Right {
						break
					}
					dh := int32(float64(s.Down) / float64(max) * float64(plotH))
					uh := int32(float64(s.Up) / float64(max) * float64(plotH))
					if s.Down > 0 && dh < 1 {
						dh = 1
					}
					if s.Up > 0 && uh < 1 {
						uh = 1
					}
					if dh > 0 {
						bar := rectT{Left: x, Top: plot.Bottom - dh, Right: x + barW, Bottom: plot.Bottom}
						fillRoundRect(hdc, bar, scaleDPI(1, dpi), theme.accentBrush, 0)
					}
					if uh > 0 {
						bar := rectT{Left: x + barW + 1, Top: plot.Bottom - uh,
							Right: x + 2*barW + 1, Bottom: plot.Bottom}
						fillRoundRect(hdc, bar, scaleDPI(1, dpi), theme.okBrush, 0)
					}
				}
			}
		}
	}

	// —— 右侧：加速模式与服务组 ——
	if l.DashAside.Right > l.DashAside.Left {
		paintGlassCard(hdc, theme, l.DashAside, radius, theme.elevated, theme.elevatedBrush,
			hoverID == uiIDServiceCard)
		procSelectObject.Call(hdc, titleFont)
		procSetTextColor.Call(hdc, uintptr(theme.text))
		drawTextLine(hdc, "加速服务", l.DashAside.Left+pad, l.DashAside.Top+titleH/2,
			l.DashAside.Right-l.DashAside.Left-2*pad, dtLeft)

		rowH := scaleDPI(22, dpi)
		cy := l.DashAside.Top + titleH + rowH/2
		dot := scaleDPI(4, dpi)
		drawRow := func(label string, on bool) {
			if cy+rowH/2 > l.DashAside.Bottom {
				return
			}
			brush := theme.offBrush
			if on {
				brush = theme.okBrush
			}
			procSelectObject.Call(hdc, brush)
			procEllipse.Call(hdc, uintptr(l.DashAside.Left+pad), uintptr(cy-dot),
				uintptr(l.DashAside.Left+pad+2*dot), uintptr(cy+dot))
			procSelectObject.Call(hdc, font)
			procSetTextColor.Call(hdc, uintptr(theme.text))
			tx := l.DashAside.Left + pad + 2*dot + scaleDPI(8, dpi)
			drawTextLine(hdc, label, tx, cy, l.DashAside.Right-tx-pad, dtLeft)
			cy += rowH
		}
		for _, it := range modeItems(status.Items) {
			drawRow(it.Label, it.On)
		}
		// 分隔线 + 服务组标题
		if cy+rowH <= l.DashAside.Bottom {
			line := rectT{Left: l.DashAside.Left + pad, Top: cy - rowH/2,
				Right: l.DashAside.Right - pad, Bottom: cy - rowH/2 + 1}
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&line)), theme.hairlineBrush)
			cy += scaleDPI(4, dpi)
			procSelectObject.Call(hdc, font)
			procSetTextColor.Call(hdc, uintptr(theme.faint))
			drawTextLine(hdc, "服务组", l.DashAside.Left+pad, cy, l.DashAside.Right-l.DashAside.Left-2*pad, dtLeft)
			cy += scaleDPI(20, dpi)
		}
		if len(status.Services) == 0 {
			procSelectObject.Call(hdc, font)
			procSetTextColor.Call(hdc, uintptr(theme.faint))
			drawTextLine(hdc, "暂无启用服务", l.DashAside.Left+pad, cy,
				l.DashAside.Right-l.DashAside.Left-2*pad, dtLeft)
		} else {
			for _, id := range status.Services {
				drawRow(serviceLabel(id), true)
			}
		}
	}

	// —— 底部：最近活动 ——
	if l.DashActivity.Right > l.DashActivity.Left {
		paintGlassCard(hdc, theme, l.DashActivity, radius, theme.elevated, theme.elevatedBrush,
			hoverID == uiIDActivityCard)
		procSelectObject.Call(hdc, titleFont)
		procSetTextColor.Call(hdc, uintptr(theme.text))
		drawTextLine(hdc, "最近活动", l.DashActivity.Left+pad, l.DashActivity.Top+titleH/2,
			l.DashActivity.Right-l.DashActivity.Left-2*pad, dtLeft)
		procSelectObject.Call(hdc, font)
		more := "查看日志 →"
		if mw := textWidth(hdc, more); mw > 0 {
			procSetTextColor.Call(hdc, uintptr(theme.faint))
			drawTextLine(hdc, more, l.DashActivity.Right-pad-mw, l.DashActivity.Top+titleH/2, mw, dtLeft)
		}
		lines := w.recentLines(3)
		if len(lines) == 0 {
			procSetTextColor.Call(hdc, uintptr(theme.faint))
			drawTextLine(hdc, "暂无日志", l.DashActivity.Left+pad, l.DashActivity.Top+titleH+scaleDPI(12, dpi),
				l.DashActivity.Right-l.DashActivity.Left-2*pad, dtLeft)
		} else {
			y := l.DashActivity.Top + titleH + scaleDPI(12, dpi)
			step := scaleDPI(20, dpi)
			for _, ln := range lines {
				if y+step/2 > l.DashActivity.Bottom {
					break
				}
				text, style := ln.plain(), styleText
				if len(ln.Spans) > 0 {
					style = ln.Spans[0].Style
				}
				if strings.TrimSpace(text) == "" {
					y += step
					continue
				}
				procSetTextColor.Call(hdc, uintptr(theme.styleColor(style)))
				drawTextLine(hdc, text, l.DashActivity.Left+pad, y,
					l.DashActivity.Right-l.DashActivity.Left-2*pad, dtLeft)
				y += step
			}
		}
	}
}

// paintHeader 在任意 DC 上绘制顶部状态条与自绘控件（几何来自 uiLayout，与命中判定同源）。
// 与窗口无关（只用 hdc 与几何），因此单测可以画到内存 DC 上逐像素检查。
//
// 配色分工：标题=强调色，状态词=按健康度取语义色，胶囊状态点=开关语义色（开绿/关灰），
// 文字=文字色阶，交互底色只表达「悬停/按下」。
func (w *logWindow) paintHeader(hdc uintptr, l uiLayout) {
	w.mu.Lock()
	theme, dpi := w.theme, w.dpi
	font, titleFont := w.font, w.fontTitle
	status, icon := w.status, w.icon
	onlyWarn, selfTesting := w.onlyWarn, w.selfTesting
	view, probeBusy := w.view, w.probeBusy
	focusID, keyFocus := w.focusID, w.keyFocus
	w.mu.Unlock()
	toast := w.activeToast() // 已过期/被清掉的提示按「没有」处理

	if hdc == 0 || font == 0 || titleFont == 0 {
		return
	}
	procSetBkMode.Call(hdc, bkTransparent)

	// 顶部是一条极薄的玻璃条：上沿略亮，向下融进窗口底。它不抢文字，
	// 只是让状态区与下面的卡片属于同一套材质语言。
	pad := scaleDPI(uiPadDIP, dpi)
	headH := scaleDPI(uiHeaderDIP, dpi)
	if l.Card.Right > pad {
		strip := rectT{Left: pad, Top: 0, Right: l.Card.Right, Bottom: headH}
		fillGradient(hdc, strip, blend(theme.bg, theme.cardBG, 0.45), theme.bg)
	}

	// 品牌区：小图标 + 标题
	if icon != 0 {
		side := l.Icon.Right - l.Icon.Left
		procDrawIconEx.Call(hdc, uintptr(l.Icon.Left), uintptr(l.Icon.Top), uintptr(icon),
			uintptr(side), uintptr(side), 0, 0, diNormal)
	}
	if status.Title != "" && l.Title.Right > l.Title.Left {
		procSelectObject.Call(hdc, titleFont)
		procSetTextColor.Call(hdc, uintptr(theme.accent))
		drawTextInRect(hdc, status.Title, l.Title, dtLeft)
	}

	// 运行状态词：颜色与健康度同源（绿=正常、橙=降级、灰=未运行）
	if status.State != "" && l.State.Right > l.State.Left {
		procSelectObject.Call(hdc, font)
		procSetTextColor.Call(hdc, uintptr(theme.stateColor(status.Level)))
		drawTextInRect(hdc, status.State, l.State, dtLeft)
	}

	// 自绘控件：开关胶囊 + 动作按钮 + 只看警告（绘制顺序即 Regions 顺序）
	procSelectObject.Call(hdc, font)
	// 站点面板的「添加」在输入框为空时只是「不可用」：弱化显示，点了仍会说明原因。
	addDim := view == uiViewSites && w.siteInputText() == ""
	// 诊断面板同理：输入框为空时不把「诊断」藏起来，只是弱化；诊断中也不可重复点。
	runDim := view == uiViewProbe && (probeBusy || w.probeInputText() == "")
	for _, r := range l.Regions {
		// 站点面板每行的「反代」胶囊自带状态（几何层已经算好）；其余胶囊看状态条。
		on := r.On
		switch {
		case r.ID == uiIDOnlyWarn:
			on = onlyWarn
		case r.ID == uiIDSelfTest:
			on = selfTesting // 自检进行中：让按钮保持「按下」的样子
		case r.ID == uiIDOverview:
			on = view == uiViewOverview
		case r.ID == uiIDLogView:
			on = view == uiViewLog
		case r.ID == uiIDSites:
			on = view == uiViewSites // 标签在对应视图里保持选中态（再点一次回到日志）
		case r.ID == uiIDProbe:
			on = view == uiViewProbe
		case r.Kind == uiChip && !strings.HasPrefix(r.ID, uiSiteMITMPrefix):
			on = status.onOf(r.ID)
		}
		drawRegion(hdc, theme, font, r, dpi, on, w.hoverID == r.ID, w.pressID == r.ID,
			r.Dim || (r.ID == uiIDSiteAdd && addDim) || (r.ID == uiIDProbeRun && runDim),
			keyFocus && focusID == r.ID)
	}

	// 第二行：轻量提示优先（那是刚发生的事），否则显示详情
	procSelectObject.Call(hdc, font)
	if toast.Text != "" {
		procSetTextColor.Call(hdc, uintptr(theme.styleColor(toast.Style)))
		drawTextInRect(hdc, toast.Text, l.Detail, dtLeft)
	} else if avail := l.Detail.Right - l.Detail.Left; avail > 0 {
		if text := fitDetail(func(s string) int32 { return textWidth(hdc, s) }, status.Detail, avail); text != "" {
			procSetTextColor.Call(hdc, uintptr(theme.muted))
			drawTextInRect(hdc, text, l.Detail, dtLeft)
		}
	}

	// 状态条与卡片之间的发丝分隔线：左右与日志卡片对齐，形成统一的栅格
	if theme.hairlineBrush != 0 {
		line := rectT{Left: pad, Top: headH - 1, Right: l.Card.Right - 1, Bottom: headH}
		if line.Right > line.Left {
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&line)), theme.hairlineBrush)
		}
	}
}

// paintPanel 画「自定义站点」面板的背景与文字：行悬停底色、行间分隔线、
// 每行的域名、空状态提示与底部说明。
//
// 行内的「反代」胶囊与「删除」按钮属于自绘控件，由 paintHeader 的 Regions 循环绘制；
// 这里只画它们左边那一段域名文字，避免两处重复画同一个像素。
func (w *logWindow) paintPanel(hdc uintptr, l uiLayout) {
	panel := w.panelSnapshot()
	if !panel.Open || hdc == 0 {
		return
	}
	if panel.Kind == uiPanelProbe {
		w.paintProbePanel(hdc, l)
		return
	}
	w.mu.Lock()
	theme, font, dpi, hoverID := w.theme, w.font, w.dpi, w.hoverID
	w.mu.Unlock()
	if font == 0 {
		return
	}
	procSetBkMode.Call(hdc, bkTransparent)

	// 行反馈：鼠标停在这一行的「反代」或「删除」上时，整行铺一层交互底色——
	// 让人看出这两个控件属于同一行，而不是悬空在文字右边。底色在胶囊与按钮之前画
	// （见 paintContent 的顺序），因此不会盖住它们自己的悬停态。
	// 用圆角而不是直角：与胶囊、卡片同一套 Liquid Glass 形状语言。
	if theme.hoverBrush != 0 {
		rowRadius := scaleDPI(8, dpi)
		for _, row := range l.SiteRows {
			if hoverID == uiSiteDelID(row.Pattern) || hoverID == uiSiteMITMID(row.Pattern) {
				r := row.Rect
				r.Left += 2
				r.Right -= 2
				r.Top++
				r.Bottom--
				fillRoundRect(hdc, r, rowRadius, theme.hoverBrush, 0)
			}
		}
	}

	// 行间发丝线：把列表读成「一条一条」。它常驻但很轻，与悬停底色分工明确——
	// 线说明结构，底色说明鼠标在哪。
	if theme.hairlineBrush != 0 {
		for i := 0; i+1 < len(l.SiteRows); i++ {
			y := (l.SiteRows[i].Rect.Bottom + l.SiteRows[i+1].Rect.Top) / 2
			line := rectT{Left: l.SiteRows[i].Rect.Left, Top: y, Right: l.SiteRows[i].Rect.Right, Bottom: y + 1}
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&line)), theme.hairlineBrush)
		}
		// 底部说明讲的是「写法规则」，不属于列表：在它上方也画一条，把两段分开。
		// （y 落在列表与说明之间的留白里；窗口极矮时留白不足就跳过，避免压到文字。）
		if y := l.SiteHint.Top - scaleDPI(3, dpi); y > l.SiteList.Top {
			line := rectT{Left: l.SiteList.Left, Top: y, Right: l.SiteList.Right, Bottom: y + 1}
			procFillRect.Call(hdc, uintptr(unsafe.Pointer(&line)), theme.hairlineBrush)
		}
	}

	procSelectObject.Call(hdc, font)
	if len(l.SiteRows) == 0 {
		// 空列表不能只留一片空白：把「下一步做什么」直接写在卡片里。
		procSetTextColor.Call(hdc, uintptr(theme.muted))
		drawTextBlock(hdc, uiSitesEmptyHint, l.SiteList)
	}
	for _, row := range l.SiteRows {
		procSetTextColor.Call(hdc, uintptr(theme.text))
		cy := (row.Rect.Top + row.Rect.Bottom) / 2
		drawTextLine(hdc, row.Pattern, row.Rect.Left, cy, row.TextRight-row.Rect.Left, dtLeft)
	}

	// 底部说明：写法边界（通配 / 粘贴网址）与「立即生效」。
	procSetTextColor.Call(hdc, uintptr(theme.faint))
	drawTextInRect(hdc, uiSitesHint, l.SiteHint, dtLeft)
}

// drawTextBlock 在一个矩形里画多行文字（垂直居中、按宽度换行）。
// 与 drawTextInRect 的区别：允许换行，用于空状态提示这种两三行的说明。
func drawTextBlock(hdc uintptr, text string, r rectT) {
	if hdc == 0 || text == "" || r.Right <= r.Left || r.Bottom <= r.Top {
		return
	}
	p := utf16Ptr(text)
	if p == nil {
		return
	}
	rc := r
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(p)), ^uintptr(0),
		uintptr(unsafe.Pointer(&rc)),
		dtCenter|dtVCenter|dtWordBreak|dtNoPrefix)
}

// drawTextInRect 在一个矩形里画一行文字（垂直居中、超长省略），返回实际绘制宽度。
func drawTextInRect(hdc uintptr, text string, r rectT, flags uintptr) int32 {
	if hdc == 0 || text == "" || r.Right <= r.Left || r.Bottom <= r.Top {
		return 0
	}
	p := utf16Ptr(text)
	if p == nil {
		return 0
	}
	rc := r
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(p)), ^uintptr(0),
		uintptr(unsafe.Pointer(&rc)),
		flags|dtVCenter|dtSingleLine|dtNoPrefix|dtEndEllipsis)
	return rc.Right - rc.Left
}

// detailSep 是状态条第二行各段之间的分隔符（比全角竖线轻，一眼能分段又不抢眼）。
const detailSep = "  ·  "

// fitDetail 在可用宽度内挑选状态条第二行要显示的片段：全部放得下就全显示；
// 放不下则从尾部逐段丢弃（能多放一个「…」就补上，提示还有内容没显示）；
// 连第一段都放不下时返回空串（整条不画，宁可少显示也不和别的内容挤在一起）。
//
// 度量方式由调用方注入（真实绘制时是 GDI 的 textWidth），因此本函数可直接单测。
func fitDetail(measure func(string) int32, segs []string, avail int32) string {
	if avail <= 0 || len(segs) == 0 {
		return ""
	}
	for n := len(segs); n >= 1; n-- {
		head := strings.Join(segs[:n], detailSep)
		if n == len(segs) {
			if measure(head) <= avail {
				return head
			}
			continue
		}
		// 先试带省略号的版本（更诚实地告诉用户「这里被截断了」），再退回不带省略号的。
		for _, cand := range []string{head + "…", head} {
			if measure(cand) <= avail {
				return cand
			}
		}
	}
	return ""
}

// drawTextLine 在水平范围 [x, x+width) 内画一行垂直居中的文字（超长省略），返回实际宽度。
func drawTextLine(hdc uintptr, text string, x, cy, width int32, flags uintptr) int32 {
	p := utf16Ptr(text)
	if p == nil || width <= 0 {
		return 0
	}
	const lineH = 40 // 给足高度，让 DrawTextW 自己做垂直居中
	rect := rectT{Left: x, Top: cy - lineH/2, Right: x + width, Bottom: cy + lineH/2}
	procDrawTextW.Call(hdc, uintptr(unsafe.Pointer(p)), ^uintptr(0),
		uintptr(unsafe.Pointer(&rect)),
		flags|dtVCenter|dtSingleLine|dtNoPrefix|dtEndEllipsis)
	return width
}

// textWidth 测量文本在当前 DC 字体下的像素宽度（调用前需先选入字体）。
func textWidth(hdc uintptr, text string) int32 {
	p := utf16Ptr(text)
	if p == nil || text == "" {
		return 0
	}
	var size struct{ CX, CY int32 }
	procTextExtent.Call(hdc, uintptr(unsafe.Pointer(p)), uintptr(len([]rune(text))),
		uintptr(unsafe.Pointer(&size)))
	return size.CX
}

// wndProc 是窗口过程。关键在 WM_CLOSE：**只隐藏、不销毁**，
// 于是「点 X = 关窗口」不会连带结束程序。
//
// lparam 用 unsafe.Pointer 而不是 uintptr：回调参数必须是指针大小，
// 而结构体参数（WM_GETMINMAXINFO / WM_DPICHANGED）要按指针解释。
func wndProc(hwnd windows.Handle, msg uint32, wparam uintptr, lparam unsafe.Pointer) uintptr {
	switch msg {
	case wmSize:
		lw.layout()
		return 0

	case wmSetFocus:
		lw.onFocusChanged(hwnd, true)
		return 0

	case wmKillFocus:
		lw.onFocusChanged(hwnd, false)
		return 0

	case wmKeyDown:
		// Tab 循环焦点、回车 / 空格激活、Esc 退出：自绘控件的键盘可达性都在这条路上。
		if lw.onKeyDown(hwnd, wparam) {
			return 0
		}

	case wmPaint:
		lw.paint(hwnd)
		return 0

	case wmPrint, wmPrintClient:
		// 截图 / 打印工具走这条路（wparam 是目标 DC）。不处理的话，它们抓到的
		// 客户区会是空白——因为状态条是我们自绘的，DefWindowProc 并不知道要画什么。
		var r rectT
		procGetClientRect.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&r)))
		lw.paintClient(uintptr(wparam), r)
		return 0

	case wmEraseBkgnd:
		// 背景由 WM_PAINT 负责（模糊材质要能透出来），这里不再擦一遍，顺带避免闪烁。
		return 1

	case wmExitSizeMove:
		lw.saveState()
		return 0

	case wmClose:
		lw.saveState()
		// 只关窗口，不关程序 —— 服务继续在托盘里运行，之后还能再显示回来。
		procShowWindow.Call(uintptr(hwnd), swHide)
		return 0

	case wmQueryEndSession:
		// 注销 / 关机：先把系统代理与 hosts 还原掉再放行（返回 1 = 同意结束会话）。
		runSessionEnd()
		return 1

	case wmEndSession:
		// 会话正在结束（wParam 为 0 表示本次注销/关机被取消）
		if wparam != 0 {
			runSessionEnd()
		}
		return 0

	case wmPowerBroadcast:
		// 睡眠/休眠恢复：网络接口往往还没完全就绪，交给 app 做防抖恢复
		// （清 DNS/优选缓存、重写 hosts、重新预热）。消息处理必须尽快返回，
		// 因此回调里只投递事件，不在这里做网络操作。
		switch wparam {
		case pbtAPMResumeAutomatic, pbtAPMResumeSuspend, pbtAPMResumeCritical:
			runPowerResume()
		}
		return 1

	case wmGetMinMaxInfo:
		if lparam != nil {
			mmi := (*minMaxInfoT)(lparam)
			dpi := windowDPI(hwnd)
			// 最小尺寸由界面决定：状态条两行 + 卡片工具条（过滤框 + 按钮）都要放得下
			mmi.MinTrackSize = pointT{X: scaleDPI(uiMinWDIP, dpi), Y: scaleDPI(uiMinHDIP, dpi)}
		}
		return 0

	case wmMouseMove:
		lw.onMouseMove(hwnd, uintptr(lparam))
		return 0

	case wmMouseLeave:
		lw.onMouseLeave(hwnd)
		return 0

	case wmSetCursor:
		if lw.onSetCursor(hwnd, uintptr(lparam)) {
			return 1 // TRUE：光标已由我们设定（手型）
		}
		// 其余情况交回系统处理（默认箭头）

	case wmLButtonDown:
		lw.onLButtonDown(hwnd, uintptr(lparam))
		return 0

	case wmLButtonUp:
		lw.onLButtonUp(hwnd, uintptr(lparam))
		return 0

	case wmCommand:
		// 过滤框内容变化（EN_CHANGE）：重置防抖定时器，停手后再整体重画
		if child := uint32(wparam >> 16); child == enChange && uintptr(lparam) == uintptr(lw.filterHandle()) {
			lw.onFilterChanged(hwnd)
			return 0
		}
		// 站点输入框内容变化（EN_CHANGE）：只影响「添加」按钮的可用外观，
		// 输入框宽度不随内容变，因此重画即可，不必重排几何。
		if child := uint32(wparam >> 16); child == enChange && uintptr(lparam) == uintptr(lw.siteEditHandle()) {
			procInvalidateRect.Call(uintptr(hwnd), 0, 0)
			return 0
		}
		// 诊断输入框内容变化：同理，只影响「诊断」按钮的可用外观。
		if child := uint32(wparam >> 16); child == enChange && uintptr(lparam) == uintptr(lw.probeEditHandle()) {
			procInvalidateRect.Call(uintptr(hwnd), 0, 0)
			return 0
		}

	case wmAppSitesChanged:
		// 后台线程完成了站点增删：控件与几何只能在窗口线程上动，这里统一刷新面板。
		// wparam=1 表示这次要清空输入框（添加成功），删除 / 切换反代时保留用户输入。
		lw.onSitesChanged(wparam != 0)
		return 0

	case wmAppTab:
		// 子控件把 Tab 交回窗口：wparam 低位 1 = Shift+Tab，其余位 = 来自哪个控件。
		from := ""
		switch wparam >> 1 {
		case subclassFilter:
			from = focusStopFilter
		case subclassSiteInput:
			from = focusStopSiteInput
		case subclassProbeInput:
			from = focusStopProbeInput
		}
		lw.moveKeyboardFocus(hwnd, from, wparam&1 != 0)
		return 0

	case wmAppEscape:
		// 输入框里的 Esc：焦点回到窗口（并收起焦点环），不关闭窗口。
		lw.setFocusID("")
		procSetFocus.Call(uintptr(hwnd))
		procInvalidateRect.Call(uintptr(hwnd), 0, 0)
		return 0

	case wmAppSiteEnter:
		// 站点输入框里按回车 = 点「添加」：表单的主要动作不必再摸鼠标。
		lw.invokeAction(hwnd, uiIDSiteAdd)
		return 0

	case wmAppProbeEnter:
		// 诊断输入框里按回车 = 点「诊断」。
		lw.invokeAction(hwnd, uiIDProbeRun)
		return 0

	case wmAppProbeDone:
		lw.onProbeDone()
		return 0

	case wmTimer:
		lw.onTimer(hwnd, wparam)
		return 0

	case wmDestroy:
		lw.releaseFrame() // 释放双缓冲用的 GDI 对象

	case wmDpiChanged:
		// wParam 低 16 位是新 DPI；lParam 指向系统建议的新窗口矩形
		newDPI := uint32(wparam & 0xFFFF)
		if lparam != nil {
			r := (*rectT)(lparam)
			procSetWindowPos.Call(uintptr(hwnd), 0,
				uintptr(uint32(r.Left)), uintptr(uint32(r.Top)),
				uintptr(uint32(r.Right-r.Left)), uintptr(uint32(r.Bottom-r.Top)),
				swpNoZOrder|swpNoActivate)
		}
		lw.applyFont(newDPI)
		lw.layout()
		procInvalidateRect.Call(uintptr(hwnd), 0, 0)
		return 0

	case wmCtlColorStatic, wmCtlColorEdit:
		return lw.ctlColor(hwnd, msg, wparam, uintptr(lparam))

	case wmThemeChanged:
		// 系统切了浅色/深色：界面与菜单当场跟着换，无需重启
		lw.applySystemTheme(hwnd)
		return 0

	case wmContextMenu:
		// WM_CONTEXTMENU 的参数容易搞反：wParam 是「被右键的那个窗口」（这里应等于日志控件），
		// lParam 是屏幕坐标（键盘唤起时为 -1）。0.2.0 曾把 lParam 当子窗口句柄比，
		// 于是日志区右键永远弹不出菜单——真机点一次就露馅。
		lw.showContextMenu(hwnd, uintptr(wparam), uintptr(lparam))
		return 0
	}
	ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), wparam, uintptr(lparam))
	return ret
}

// ctlColor 给卡片里的子控件上色（过滤框是普通 EDIT，走 WM_CTLCOLOREDIT；
// 日志控件是 RichEdit，自带底色，这里只是让回退路径也有正确配色）。
// 返回 0 会让子控件用空画刷绘制，因此不认识的控件交回默认处理。
func (w *logWindow) ctlColor(hwnd windows.Handle, msg uint32, hdc, child uintptr) uintptr {
	w.mu.Lock()
	theme, edit, filter, siteEdit, probeEdit := w.theme, w.edit, w.filter, w.siteEdit, w.probeEdit
	w.mu.Unlock()

	if hdc == 0 || (child != uintptr(edit) && child != uintptr(filter) && child != uintptr(siteEdit) && child != uintptr(probeEdit)) {
		ret, _, _ := procDefWindowProcW.Call(uintptr(hwnd), uintptr(msg), hdc, child)
		return ret
	}
	if child == uintptr(filter) || child == uintptr(siteEdit) || child == uintptr(probeEdit) {
		// 输入框压在卡片底上：比卡片底再深/浅一档，看得出是输入框
		procSetTextColor.Call(hdc, uintptr(theme.text))
		procSetBkColor.Call(hdc, uintptr(theme.input))
		return theme.inputBrush
	}
	// 日志区底色比窗口底略亮/略暗一层，用来把日志区从窗口底上「抬」起来
	procSetTextColor.Call(hdc, uintptr(theme.text))
	procSetBkColor.Call(hdc, uintptr(theme.cardBG))
	return theme.cardBrush
}

// showContextMenu 在日志区右键时给出「复制 / 全选 / 复制代理地址 / 打开配置 / 清空日志」。
//
// child 是 WM_CONTEXTMENU 的 wParam（被右键的子窗口）；screenPos 是 lParam（屏幕坐标，
// 键盘唤起时为 -1，此时退回鼠标位置）。
func (w *logWindow) showContextMenu(hwnd windows.Handle, child, screenPos uintptr) {
	if !w.isLogEdit(child) {
		return
	}
	menu, _, _ := procCreatePopupMenu.Call()
	if menu == 0 {
		return
	}
	defer procDestroyMenu.Call(menu)

	const (
		idCopy      = 1
		idSelAll    = 2
		idClear     = 3
		idConfig    = 4
		idProxyAddr = 5
	)
	appendMenuItem(menu, mfString, idCopy, "复制")
	appendMenuItem(menu, mfString, idSelAll, "全选")
	appendMenuItem(menu, mfSeparator, 0, "")
	appendMenuItem(menu, mfString, idProxyAddr, "复制代理地址")
	appendMenuItem(menu, mfString, idConfig, "打开配置文件")
	appendMenuItem(menu, mfString, idClear, "清空日志")

	var pt pointT
	if screenPos != ^uintptr(0) {
		// lParam 的低/高 16 位是屏幕坐标（各自按有符号 short 解释，多显示器下可能是负数）。
		pos := uint32(screenPos)
		pt.X = int32(int16(pos & 0xFFFF))
		pt.Y = int32(int16((pos >> 16) & 0xFFFF))
	} else {
		// 键盘唤起（Shift+F10 / 菜单键）：没有坐标，用鼠标位置。
		procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))
	}
	cmd, _, _ := procTrackPopupMenu.Call(menu, tpmRightButton|tpmReturnCmd,
		uintptr(pt.X), uintptr(pt.Y), 0, uintptr(hwnd), 0)
	w.mu.Lock()
	edit := w.edit
	w.mu.Unlock()
	switch int32(cmd) {
	case idCopy:
		procSendMessageW.Call(uintptr(edit), wmCopy, 0, 0)
	case idSelAll:
		procSendMessageW.Call(uintptr(edit), emSetSel, 0, ^uintptr(0))
	case idProxyAddr:
		w.invokeAction(hwnd, uiIDCopyProxy)
	case idConfig:
		w.invokeAction(hwnd, uiIDConfig)
	case idClear:
		w.invokeAction(hwnd, uiIDClear)
	}
}

// isLogEdit 判断右键是否发生在日志控件上（WM_CONTEXTMENU 的 wParam 才是被点的子窗口）。
func (w *logWindow) isLogEdit(child uintptr) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.edit != 0 && child == uintptr(w.edit)
}

// saveState 记住窗口位置与大小（最大化状态也一起记）。
func (w *logWindow) saveState() {
	hwnd := w.handle()
	if hwnd == 0 {
		return
	}
	var wp windowPlacementT
	wp.Length = uint32(unsafe.Sizeof(wp))
	if r, _, _ := procGetWindowPlacement.Call(uintptr(hwnd), uintptr(unsafe.Pointer(&wp))); r == 0 {
		return
	}
	r := wp.NormalPosition
	st := windowState{
		X: r.Left, Y: r.Top,
		W: r.Right - r.Left, H: r.Bottom - r.Top,
		Maximized: wp.ShowCmd == swShowMaximize,
	}
	if st.W <= 0 || st.H <= 0 {
		return
	}
	data, err := json.Marshal(st)
	if err != nil {
		return
	}
	_ = config.EnsureDir()
	_ = os.WriteFile(windowStatePath(), data, 0o644)
}

// savedWindowPos 返回窗口初始位置大小与是否最大化：优先用上次记住的
// （前提是这块位置仍落在某个显示器上，换过显示器就退回默认值）。
func savedWindowPos(dpi uint32) (windowPos, bool) {
	scale := func(v int32) int32 { return scaleDPI(v, dpi) }
	def := windowPos{X: cwUseDefault, Y: cwUseDefault, W: scale(860), H: scale(520)}

	data, err := os.ReadFile(windowStatePath())
	if err != nil {
		return def, false
	}
	var st windowState
	if err := json.Unmarshal(data, &st); err != nil || st.W < 200 || st.H < 150 {
		return def, false
	}
	probe := rectT{Left: st.X, Top: st.Y, Right: st.X + st.W, Bottom: st.Y + st.H}
	if r, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&probe)), monitorDefaultToNull); r == 0 {
		return def, false // 记录的位置已经不在任何显示器上
	}
	return windowPos{X: st.X, Y: st.Y, W: st.W, H: st.H}, st.Maximized
}

func windowStatePath() string { return filepath.Join(config.Dir(), "window.json") }

// —— 文本与外观小工具 ——

func setWindowText(hwnd windows.Handle, text string) {
	if p := utf16Ptr(text); p != nil {
		procSetWindowTextW.Call(uintptr(hwnd), uintptr(unsafe.Pointer(p)))
	}
}

func setEditText(edit windows.Handle, text string) {
	if edit == 0 {
		return
	}
	setWindowText(edit, toCRLF(text))
	// WM_SETTEXT 之后插入符停在开头，要先把插入符移到末尾再滚动，
	// 否则视图会留在最上面（日志应该显示最新的尾部）。
	n, _, _ := procSendMessageW.Call(uintptr(edit), wmGetTextLen, 0, 0)
	procSendMessageW.Call(uintptr(edit), emSetSel, n, n)
	scrollEditToBottom(edit)
}

// scrollEditToBottom 把日志视图拉到末尾。
//
// 单独用 EM_SCROLLCARET 不够：RichEdit（RICHEDIT50W）在插入符已就位时并不滚动，
// 必须再补一次 WM_VSCROLL(SB_BOTTOM)。两者在普通 EDIT 上也安全。
func scrollEditToBottom(edit windows.Handle) {
	if edit == 0 {
		return
	}
	procSendMessageW.Call(uintptr(edit), emScrollCaret, 0, 0)
	procSendMessageW.Call(uintptr(edit), wmVScroll, sbBottom, 0)
}

func editFirstVisibleLine(edit windows.Handle) int32 {
	n, _, _ := procSendMessageW.Call(uintptr(edit), emGetFirstVisibleLine, 0, 0)
	return int32(n)
}

// editAtBottom 报告日志控件是否停在末尾（用户没往上翻）。
func editAtBottom(edit windows.Handle) bool {
	lines := int32(mustSend(edit, emGetLineCount))
	lh := editLineHeight(edit)
	if lh <= 0 {
		return true
	}
	var r rectT
	procGetClientRect.Call(uintptr(edit), uintptr(unsafe.Pointer(&r)))
	visible := r.Bottom / lh
	return editFirstVisibleLine(edit)+visible >= lines
}

func mustSend(hwnd windows.Handle, msg uint32) uintptr {
	r, _, _ := procSendMessageW.Call(uintptr(hwnd), uintptr(msg), 0, 0)
	return r
}

// editLineHeight 返回日志控件的行高（像素）。
func editLineHeight(edit windows.Handle) int32 {
	hdc, _, _ := procGetDC.Call(uintptr(edit))
	if hdc == 0 {
		return 0
	}
	defer procReleaseDC.Call(uintptr(edit), hdc)
	font, _, _ := procSendMessageW.Call(uintptr(edit), wmGetFont, 0, 0)
	if font == 0 {
		font, _, _ = procGetStockObject.Call(17) // DEFAULT_GUI_FONT
	}
	old, _, _ := procSelectObject.Call(hdc, font)
	// TEXTMETRICW 第一项是 tmHeight；后面还有很多字段，给足缓冲区即可。
	var tm [96]byte
	procGetTextMetricsW.Call(hdc, uintptr(unsafe.Pointer(&tm[0])))
	procSelectObject.Call(hdc, old)
	h := *(*int32)(unsafe.Pointer(&tm[0]))
	if h < 0 {
		h = -h
	}
	return h
}

// toCRLF 把 \n 统一成 \r\n：多行 EDIT 控件按 CRLF 换行。
func toCRLF(s string) string {
	if !strings.ContainsRune(s, '\n') {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}

// setTitleBarTheme 设置标题栏的浅色/深色（DWMWA_USE_IMMERSIVE_DARK_MODE，取不到就静默跳过）。
func setTitleBarTheme(hwnd windows.Handle, dark bool) {
	if procDwmSetWindowAttr.Find() != nil {
		return
	}
	var v int32
	if dark {
		v = 1
	}
	for _, attr := range []uintptr{dwmwaUseImmersiveDarkMode, dwmwaUseImmersiveDarkModeOld} {
		if r, _, _ := procDwmSetWindowAttr.Call(uintptr(hwnd), attr,
			uintptr(unsafe.Pointer(&v)), unsafe.Sizeof(v)); r == 0 {
			return
		}
	}
}

func setWindowTheme(hwnd windows.Handle, theme string) {
	if procUxthemeSetWindowTheme.Find() != nil {
		return
	}
	if name := utf16Ptr(theme); name != nil {
		procUxthemeSetWindowTheme.Call(uintptr(hwnd), uintptr(unsafe.Pointer(name)), 0)
	}
}

func appendMenuItem(menu uintptr, flags, id uintptr, text string) {
	label := uintptr(0)
	if text != "" {
		label = uintptr(unsafe.Pointer(utf16Ptr(text)))
	}
	procAppendMenuW.Call(menu, flags, id, label)
}

func procGetSystemMetricsInt(index int) int {
	r, _, _ := procGetSystemMetrics.Call(uintptr(index))
	return int(int32(r))
}

// iconHandle 从 ICO 字节里挑一张最接近目标尺寸的图，生成 HICON。
func iconHandle(ico []byte, cx, cy int32, dpi uint32) windows.Handle {
	if cx <= 0 {
		cx = scaleDPI(32, dpi)
	}
	if cy <= 0 {
		cy = cx
	}
	if len(ico) < 6 {
		return 0
	}
	count := int(binary.LittleEndian.Uint16(ico[4:6]))
	best, bestDiff := -1, int32(1<<30)
	for i := 0; i < count; i++ {
		off := 6 + i*16
		if off+16 > len(ico) {
			break
		}
		w := int32(ico[off])
		if w == 0 {
			w = 256
		}
		diff := w - cx
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff {
			best, bestDiff = i, diff
		}
	}
	if best < 0 {
		return 0
	}
	off := 6 + best*16
	size := binary.LittleEndian.Uint32(ico[off+8 : off+12])
	imgOff := binary.LittleEndian.Uint32(ico[off+12 : off+16])
	if int(imgOff)+int(size) > len(ico) || size == 0 {
		return 0
	}
	h, _, _ := procCreateIconFromResourceEx.Call(
		uintptr(unsafe.Pointer(&ico[imgOff])), uintptr(size), 1 /* fIcon */, 0x00030000,
		uintptr(cx), uintptr(cy), 0)
	return windows.Handle(h)
}

// showLogWindow 显示日志窗口（首次调用时创建）。
func showLogWindow() error { return lw.show() }

// prepareLogWindow 只创建窗口、不显示。
//
// --hidden（开机自启）用它换一个「看不见但存在」的窗口：注销 / 关机时系统会给它发
// WM_QUERYENDSESSION，通途因此能在会话结束前把系统代理与 hosts 还原干净。
func prepareLogWindow() error { return lw.ensure() }

// toggleLogWindow 显示/隐藏日志窗口（供托盘菜单与左键点击使用）。
func toggleLogWindow() error { return lw.toggle() }

// setWindowStatus 更新窗口顶部状态条（窗口未创建时先记下，创建后回填并重绘）。
func setWindowStatus(st windowStatus) { lw.setStatus(st) }

// —— 注销 / 关机时的优雅还原 ——

var (
	sessionEndMu   sync.Mutex
	sessionEndFn   func()
	sessionEndLast time.Time
)

// setSessionEndHandler 注册「注销 / 关机」时的清理回调。
//
// 窗口线程收到 WM_QUERYENDSESSION / WM_ENDSESSION 时调用它，用来在系统会话结束、
// 进程被强制结束之前，把系统代理与 hosts 还原成原来的样子。这是「无论怎么退出都
// 不留错配置」的一环：正常退出靠主流程、崩溃靠监护进程、关机靠这里。
func setSessionEndHandler(fn func()) {
	sessionEndMu.Lock()
	sessionEndFn = fn
	sessionEndMu.Unlock()
}

// runSessionEnd 触发一次会话结束清理（同一次关机只跑一遍：QUERYENDSESSION 之后
// 紧接着就是 ENDSESSION，两次都做一遍纯属浪费，还原本身要几百毫秒）。
func runSessionEnd() {
	sessionEndMu.Lock()
	fn := sessionEndFn
	if fn == nil || time.Since(sessionEndLast) < 3*time.Second {
		sessionEndMu.Unlock()
		return
	}
	sessionEndLast = time.Now()
	sessionEndMu.Unlock()
	fn()
}

// —— 睡眠 / 休眠恢复 ——

var (
	powerResumeMu   sync.Mutex
	powerResumeFn   func(string)
	powerResumeLast time.Time
)

// setPowerResumeHandler 注册「系统从睡眠/休眠恢复」时的回调。
//
// 窗口线程收到 WM_POWERBROADCAST 的恢复事件时调用它。真正的网络恢复要清缓存、
// 重写 hosts、重新预热，可能耗时，因此回调只负责投递（见 start.go）。
func setPowerResumeHandler(fn func(string)) {
	powerResumeMu.Lock()
	powerResumeFn = fn
	powerResumeMu.Unlock()
}

// runPowerResume 触发一次睡眠恢复（同一轮恢复的多个事件只跑一遍）。
func runPowerResume() {
	powerResumeMu.Lock()
	fn := powerResumeFn
	if fn == nil || time.Since(powerResumeLast) < 2*time.Second {
		powerResumeMu.Unlock()
		return
	}
	powerResumeLast = time.Now()
	powerResumeMu.Unlock()
	fn("系统从睡眠恢复")
}
