package tray

import (
	"errors"
	"fmt"
	"fyne.io/systray"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"tongtu/internal/app"
	"tongtu/internal/autostart"
	"tongtu/internal/clipboard"
	"tongtu/internal/icon"
	"tongtu/internal/units"
)

var errLastService = errors.New("至少要保留一个加速服务")

// Alert 让宿主界面接管托盘里的提示与确认框：macOS 面板把它换成原生 NSAlert，
// 与面板内的错误提示同一套外观；为 nil 时使用各平台默认实现。
type Alert interface {
	Notify(title, msg string)
	Confirm(title, msg string) bool
}

var HostAlert Alert

// Run 启动系统托盘（内部 goroutine 阻塞直至 Exit）。
func Run(a *app.App, onQuit func(), ready func(), onWindow func() error, onShow func() error, onCheckUpdate func()) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	done := make(chan struct{})
	systray.Run(func() {
		onReady(a, onQuit, done, onWindow, onShow, onCheckUpdate)
		if ready != nil {
			ready()
		}
	}, func() {
		close(done)
	})
}

// Exit 请求托盘退出（未启动托盘时调用是安全的 no-op）。
func Exit() {
	systray.Quit()
}

type menu struct {
	pause    *systray.MenuItem
	pauseAt  *systray.MenuItem
	timed    []pausePreset
	sys      *systray.MenuItem
	mitm     *systray.MenuItem
	steam    *systray.MenuItem
	github   *systray.MenuItem
	auto     *systray.MenuItem
	window   *systray.MenuItem
	copyAddr *systray.MenuItem
	openCfg  *systray.MenuItem
	openDir  *systray.MenuItem
	checkUpd *systray.MenuItem
	quit     *systray.MenuItem
}

type pausePreset struct {
	item *systray.MenuItem
	d    time.Duration
}

func onReady(a *app.App, onQuit func(), done chan struct{}, onWindow func() error, onShow func() error, onCheckUpdate func()) {
	systray.SetTemplateIcon(icon.Template(), icon.Tray())
	if runtime.GOOS != "darwin" {
		systray.SetTitle("通途")
	}
	systray.SetTooltip(tooltipText(a.Status()))

	// Windows / macOS 使用原生快捷操作面板覆盖默认托盘菜单：
	// 左右键点击托盘图标均立即弹出同一个操作面板，不再构建系统默认右键菜单。
	show := onShow
	if show == nil {
		show = onWindow
	}
	if show != nil && shouldBindSecondaryTap(runtime.GOOS) {
		tap := func() {
			if err := show(); err != nil {
				go notifyError("通途", "显示界面失败：\n"+err.Error())
			}
		}
		systray.SetOnTapped(tap)
		systray.SetOnSecondaryTapped(tap)
		go func() {
			t := time.NewTicker(3 * time.Second)
			defer t.Stop()
			for {
				select {
				case <-done:
					return
				case <-t.C:
					systray.SetTooltip(tooltipText(a.Status()))
				}
			}
		}()
		return
	}

	title := systray.AddMenuItem("通途 网络加速", "右键开关；改动会保存到 config.yaml")
	title.Disable()
	systray.AddSeparator()
	pause := systray.AddMenuItem("暂停全部加速", "还原系统代理、关掉无 SNI 反代；进程继续运行，再点一次原样恢复")
	pauseAt := systray.AddMenuItem("暂停定时", "暂停一段时间后自动恢复（也可随时点「恢复全部加速」提前恢复）")
	systray.AddSeparator()
	m := &menu{
		pause:   pause,
		pauseAt: pauseAt,
		sys:     systray.AddMenuItemCheckbox("系统代理模式", "接管浏览器与系统流量（无需管理员）", false),
		mitm:    systray.AddMenuItemCheckbox("无 SNI 反代", "本地解密被封域名，出站剥离 SNI（需先安装根证书）", false),
	}
	for _, p := range []struct {
		label string
		d     time.Duration
	}{
		{"暂停 15 分钟", 15 * time.Minute},
		{"暂停 30 分钟", 30 * time.Minute},
		{"暂停 1 小时", time.Hour},
		{"暂停 2 小时", 2 * time.Hour},
	} {
		m.timed = append(m.timed, pausePreset{
			item: pauseAt.AddSubMenuItem(p.label, "到点自动恢复；也可以随时点「恢复全部加速」提前恢复"),
			d:    p.d,
		})
	}
	systray.AddSeparator()
	m.steam = systray.AddMenuItemCheckbox("加速 Steam", "steamcommunity.com、store.steampowered.com 等", false)
	m.github = systray.AddMenuItemCheckbox("加速 GitHub", "github.com、raw.githubusercontent.com 等", false)
	systray.AddSeparator()
	m.auto = systray.AddMenuItemCheckbox("开机自启", "登录时以当前用户身份自动启动（无需管理员）", false)
	systray.AddSeparator()
	if onWindow != nil {
		label, tip := "显示/隐藏窗口", "显示或隐藏通途界面（点窗口的 × 只隐藏窗口，不会退出程序）"
		if runtime.GOOS == "darwin" {
			label, tip = "显示/隐藏面板", "显示或隐藏菜单栏玻璃面板（点面板外面只会收起，不会退出程序）"
		}
		m.window = systray.AddMenuItem(label, tip)
		show := onWindow
		if onShow != nil {
			show = onShow
		}
		if show != nil {
			tap := func() {
				if err := show(); err != nil {
					go notifyError("通途", "显示界面失败：\n"+err.Error())
				}
			}
			systray.SetOnTapped(tap)
			if shouldBindSecondaryTap(runtime.GOOS) {
				systray.SetOnSecondaryTapped(tap)
			}
		}
	}
	m.openCfg = systray.AddMenuItem("打开配置文件", "用记事本打开 config.yaml")
	m.openDir = systray.AddMenuItem("打开配置目录", "在资源管理器中打开数据目录")
	m.copyAddr = systray.AddMenuItem("复制代理地址", "把本地代理地址复制到剪贴板，便于填到别的程序里")
	m.checkUpd = systray.AddMenuItem("检查更新", "联网查询 GitHub 最新发布版本（只检查，不自动下载）")
	systray.AddSeparator()
	m.quit = systray.AddMenuItem("退出", "停止加速并还原系统代理")
	setCheck := func(item *systray.MenuItem, on bool) {
		if on {
			item.Check()
		} else {
			item.Uncheck()
		}
	}
	pauseTitle := "" // 记住当前标题，只在真正变化时才 SetTitle（避免每 3 秒重建一次菜单）
	syncState := func() {
		st := a.Status()
		setCheck(m.sys, st.SystemProxy)
		setCheck(m.mitm, st.MITM)
		setCheck(m.steam, contains(st.Services, "steam"))
		setCheck(m.github, contains(st.Services, "github"))
		want := "暂停全部加速"
		if st.Paused {
			want = "恢复全部加速"
		}
		if want != pauseTitle {
			pauseTitle = want
			m.pause.SetTitle(want)
		}
		systray.SetTooltip(tooltipText(st))
	}
	refreshAuto := func() {
		setCheck(m.auto, AutostartOn())
	}
	syncAll := func() {
		syncState()
		refreshAuto()
	}
	fail := func(msg string) { go notifyError("通途", msg) }
	syncAll()
	syncReq := make(chan struct{}, 1)
	requestSync := func() {
		select {
		case syncReq <- struct{}{}:
		default:
		}
	}
	pauseReq := make(chan time.Duration, len(m.timed))
	go clickLoop(a, m, done, onQuit, onWindow, onCheckUpdate, syncReq, syncAll, refreshAuto, fail, pauseReq)
	for _, p := range m.timed {
		p := p
		go func() {
			for {
				select {
				case <-done:
					return
				case <-p.item.ClickedCh:
					select {
					case pauseReq <- p.d:
					default: // 上一拍还没处理完：丢掉这次点击，不排队堆积
					}
				}
			}
		}()
	}
	go func() {
		t := time.NewTicker(3 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				requestSync()
			}
		}
	}()
}

func clickLoop(a *app.App, m *menu, done chan struct{}, onQuit func(), onWindow func() error,
	onCheckUpdate func(), syncReq chan struct{}, syncState, refreshAuto func(), fail func(string),
	pauseReq <-chan time.Duration) {
	var windowCh chan struct{}
	if m.window != nil {
		windowCh = m.window.ClickedCh
	}
	for {
		select {
		case <-done:
			return
		case <-syncReq:
			syncState()
		case <-m.pause.ClickedCh:
			if a.Paused() {
				if err := a.Resume(); err != nil {
					fail("恢复加速失败：\n" + err.Error())
				}
			} else if err := a.StopAll(); err != nil {
				fail("暂停加速失败：\n" + err.Error())
			}
			syncState()
		case d := <-pauseReq:
			if err := a.PauseFor(d); err != nil {
				fail("暂停加速失败：\n" + err.Error())
			}
			syncState()
		case <-m.sys.ClickedCh:
			st := a.Status()
			if err := a.SetMode(!st.SystemProxy); err != nil {
				fail("切换系统代理模式失败：\n" + err.Error())
			}
			syncState()
		case <-m.mitm.ClickedCh:
			st := a.Status()
			if !st.MITM {
				ok, err := EnsureCert(a.DataDir())
				if err != nil {
					fail("安装根证书失败：\n" + err.Error())
					syncState()
					continue
				}
				if !ok {
					syncState()
					continue // 用户放弃安装：开关保持原样
				}
			}
			if err := a.SetMITM(!st.MITM); err != nil {
				fail("切换无 SNI 反代失败：\n" + err.Error())
			}
			syncState()
		case <-m.steam.ClickedCh:
			if err := SetService(a, "steam", !contains(a.Status().Services, "steam")); err != nil {
				fail("切换加速服务失败：\n" + err.Error())
			}
			syncState()
		case <-m.github.ClickedCh:
			if err := SetService(a, "github", !contains(a.Status().Services, "github")); err != nil {
				fail("切换加速服务失败：\n" + err.Error())
			}
			syncState()
		case <-m.auto.ClickedCh:
			if err := SetAutostart(!m.auto.Checked()); err != nil {
				fail("切换开机自启失败：\n" + err.Error())
			}
			refreshAuto()
		case <-windowCh:
			if err := onWindow(); err != nil {
				fail("显示/隐藏窗口失败：\n" + err.Error())
			}
		case <-m.copyAddr.ClickedCh:
			st := a.Status()
			if !st.Running || st.Listen == "" {
				fail("本地代理还没启动，暂时没有地址可复制")
				continue
			}
			if err := clipboard.Copy("http://" + st.Listen); err != nil {
				fail("复制代理地址失败：\n" + err.Error())
			}
		case <-m.openCfg.ClickedCh:
			if err := openInNotepad(a.ConfigPath()); err != nil {
				fail("打开配置文件失败：\n" + err.Error() + "\n路径：" + a.ConfigPath())
			}
		case <-m.openDir.ClickedCh:
			if err := openPath(a.DataDir()); err != nil {
				fail("打开配置目录失败：\n" + err.Error() + "\n路径：" + a.DataDir())
			}
		case <-m.checkUpd.ClickedCh:
			if onCheckUpdate != nil {
				go onCheckUpdate()
			}
		case <-m.quit.ClickedCh:
			onQuit()
			return
		}
	}
}

// SetService 打开 / 关闭一个加速服务组；至少要保留一个（否则等于全局暂停）。
// 窗口与托盘菜单共用这一份规则，on 是用户想要的目标状态而不是「切换」。
func SetService(a *app.App, id string, on bool) error {
	st := a.Status()
	if contains(st.Services, id) == on {
		return nil
	}
	var next []string
	for _, s := range st.Services {
		if s != id {
			next = append(next, s)
		}
	}
	if on {
		next = append(next, id)
	}
	if len(next) == 0 {
		return errLastService
	}
	return a.SetServices(next)
}

// AutostartOn 报告登录时是否会自动启动通途。
func AutostartOn() bool {
	info, _ := autostart.Query()
	return info.RunCmd != ""
}

// SetAutostart 打开 / 关闭登录自启；窗口与托盘共用。
func SetAutostart(on bool) error {
	if !on {
		return autostart.DisableRun()
	}
	return enableAutostart()
}

func enableAutostart() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if abs, err := filepath.Abs(exe); err == nil {
		exe = abs
	}
	return autostart.EnableRun(autostart.CommandLine(exe))
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func tooltipText(st app.Status) string {
	state := "已停止"
	switch {
	case st.Paused:
		state = "已暂停"
	case st.Running:
		state = "运行中"
	}
	if st.Paused && st.PauseRemainSec > 0 {
		state += "（" + units.PauseRemain(st.PauseRemainSec) + "后自动恢复）"
	}
	if st.Running && st.UptimeSec > 0 {
		state += "（已运行 " + units.Uptime(st.UptimeSec) + "）"
	}
	return fmt.Sprintf("通途 Tongtu · %s · 系统代理%s · 反代%s · ↓%s ↑%s",
		state, mark(st.SystemProxy), mark(st.MITM),
		units.ShortBytes(st.Proxy.BytesIn), units.ShortBytes(st.Proxy.BytesOut))
}

func mark(on bool) string {
	if on {
		return "✓"
	}
	return "✗"
}

func OpenPath(path string) error      { return openPath(path) }
func OpenInNotepad(path string) error { return openInNotepad(path) }

func shouldBindSecondaryTap(goos string) bool {
	return goos == "darwin" || goos == "windows"
}
