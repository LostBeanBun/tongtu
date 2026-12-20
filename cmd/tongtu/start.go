package main

import (
	"bufio"
	"context"
	"fmt"
	"github.com/spf13/cobra"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
	"tongtu/internal/app"
	"tongtu/internal/clipboard"
	"tongtu/internal/config"
	"tongtu/internal/control"
	"tongtu/internal/mitm"
	"tongtu/internal/rules"
	"tongtu/internal/selfcheck"
	"tongtu/internal/tray"
	"tongtu/internal/units"
)

var (
	flagNoTray     bool
	flagNoSysProxy bool
	flagNoMITM     bool
	flagHidden     bool
)

var startCmd = &cobra.Command{
	Use:   "start",
	Short: "启动网络加速服务",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		if cfg.UpgradedFrom > 0 {
			fmt.Printf("提示: 配置已从 v%d 升级到 v%d（用户设置已保留），旧文件备份为 %s.v%d.bak\n",
				cfg.UpgradedFrom, config.CurrentVersion, configPath(), cfg.UpgradedFrom)
		}
		log := newLogger(cfg)
		rs, err := rules.Load(cfg.Services)
		if err != nil {
			return err
		}
		switch control.ProbeControlState(cfg.Control) {
		case control.PortTongtu:
			return fmt.Errorf("tongtu 已在运行（如需重启请先执行 tongtu stop）")
		case control.PortForeignHTTP:
			if addr, ok := control.FreeLoopbackAddr(cfg.Control); ok {
				log.Warn("控制端口已被其他程序占用，改用空闲端口", "配置", cfg.Control, "实际", addr)
				cfg.Control = addr
				if err := config.Save(configPath(), cfg); err != nil {
					log.Warn("写回控制端口配置失败（tongtu status / stop 可能连不上本实例）", "err", err)
				}
			}
		case control.PortUnknown:
			return fmt.Errorf("控制端口 %s 上有程序监听，但响应无法识别（可能不是通途，也可能是通途卡顿未响应）；"+
				"为避免起出第二个实例暂不启动——可先执行 tongtu stop 试停，或修改配置里的 control 端口", cfg.Control)
		}
		foreignPID, foreignLive := foreignLiveSession()
		if shouldClaimGuard(foreignLive) {
			claimGuard()
			app.RecoverStale(log)
		} else {
			log.Warn("检测到另一个通途实例仍在运行，已跳过遗留状态清理", "pid", foreignPID)
		}
		wantSys := cfg.SystemProxy && !flagNoSysProxy
		if wantSys && !foreignLive {
			armRunOnce(log)
			startGuard(log)
		}
		var mitmCA *mitm.CA
		mitmNote := ""
		switch {
		case flagNoMITM:
			if cfg.MITM.Enabled {
				mitmNote = "本次按 --no-mitm 跳过"
			}
		case cfg.MITM.Enabled:
			mitmCA, mitmNote = ensureMITMCert(cfg, log, !flagHidden)
		}
		a := app.New(app.Options{
			Config:     cfg,
			Rules:      rs,
			SysProxy:   wantSys,
			MITMCA:     mitmCA,
			MITMNote:   mitmNote,
			Warmup:     true,
			ConfigPath: flagConfig,
			Log:        log,
		})
		cleanupEarlyGuard := func() {
			releaseGuard()
			if shouldDisarmRunOnce() {
				disarmRunOnce(log)
			}
		}
		if err := a.Start(); err != nil {
			cleanupEarlyGuard()
			return err
		}
		if needLateClaim(wantSys, a.Status().SystemProxy) {
			claimGuard()
			startGuard(log)
		}
		quit := make(chan struct{}, 1)
		shutdownDone := make(chan struct{})
		signalQuit := func() {
			select {
			case quit <- struct{}{}:
			default:
			}
		}
		installConsoleCloseHandler(signalQuit)
		setSessionEndHandler(func() {
			signalQuit()
			select {
			case <-shutdownDone:
			case <-time.After(4 * time.Second):
			}
		})
		setPowerResumeHandler(func(reason string) {
			go func() {
				if err := a.RecoverNetwork(reason); err != nil {
					log.Warn("睡眠恢复未完全成功", "err", err)
				}
			}()
		})
		cs := control.New(cfg.Control, a, log)
		cs.OnShutdown = signalQuit
		cs.OnReload = func() (bool, error) {
			next, err := config.LoadReadOnly(configPath())
			if err != nil {
				return false, err
			}
			if err := next.Validate(); err != nil {
				return false, err
			}
			levelChanged := setLogLevel(next.Log.Level)
			rulesChanged, err := a.ReloadRules(next)
			if err != nil {
				return false, err
			}
			return rulesChanged || levelChanged, nil
		}
		if err := cs.Start(); err != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = a.Shutdown(ctx)
			cleanupEarlyGuard()
			return err
		}
		watchStop := make(chan struct{})
		defer close(watchStop)
		go watchGuard(a, log, watchStop)
		if guardNeeded(a) {
			armRunOnce(log)
			startGuard(log)
		}
		watchCtx, stopWatch := context.WithCancel(context.Background())
		defer stopWatch()
		go watchConfigFile(watchCtx, a, configPath(), log)
		st := a.Status()
		title := "通途已启动"
		mitm := modeRow("无SNI反代", cfg.MITM.Enabled, st.MITM, "已启用", "未启用", "未生效（详见日志）")
		if !st.MITM && mitmNote != "" {
			mitm.Mark = markWarn
			mitm.Value = mitmNote
		}
		rows := []summaryRow{
			{Mark: markInfo, Label: "代理监听", Value: st.Listen},
			modeRow("系统代理", wantSys, st.SystemProxy, "已接管", "未启用", "未接管（接管失败，详见日志）"),
			mitm,
		}
		if row, ok := guardRow(guardBreakawayFailed()); ok {
			rows = append(rows, row)
		}
		rows = append(rows, summaryRow{Mark: markInfo, Label: "服务组", Value: strings.Join(st.Services, "、")})
		if path := cfg.LogFilePath(); path != "" {
			rows = append(rows, summaryRow{Mark: markInfo, Label: "日志文件", Value: path})
		}
		fmt.Print(renderSummaryText(title, rows))
		if sink := logDisplay(); sink != nil {
			sink.addSummary(title, rows)
		}
		useUIWindow := hasLogWindow && !(runtime.GOOS == "darwin" && flagNoTray)
		if useUIWindow {
			setWindowStatus(windowStatusOf(a, cfg))
			wireWindowActions(a, cfg, log, signalQuit)
			go refreshWindowStatus(a, cfg, watchStop)
		}
		sig := make(chan os.Signal, 1)
		signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(sig)
		shutdown := func() error {
			if !flagNoTray {
				tray.Exit()
			}
			closeUIWindows()
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var errs []error
			if err := a.Shutdown(ctx); err != nil {
				errs = append(errs, err)
			} else {
				releaseGuard()
				if shouldDisarmRunOnce() {
					disarmRunOnce(log)
				}
			}
			if err := cs.Shutdown(ctx); err != nil {
				errs = append(errs, err)
			}
			close(shutdownDone)
			if len(errs) > 0 {
				return errs[0]
			}
			return nil
		}
		if !flagNoTray {
			var toggleWindow, showWindow func() error
			if hasLogWindow {
				toggleWindow = toggleLogWindow
				showWindow = trayLeftClick
			}
			ready := make(chan struct{}, 1)
			fmt.Println("  托盘图标已就绪（右键可退出并还原系统设置）")
			fmt.Println("  按 Ctrl+C 停止")
			go bringUpUI(ready, log, !flagHidden)
			shutdownErr := make(chan error, 1)
			go func() {
				select {
				case <-sig:
					fmt.Println("\n收到中断信号，正在停止…")
				case <-quit:
					fmt.Println("\n正在停止…")
				}
				shutdownErr <- shutdown()
			}()
			tray.Run(a, signalQuit, func() {
				select {
				case ready <- struct{}{}:
				default:
				}
			}, toggleWindow, showWindow, func() {
				checkUpdateDialog(log, a.ProxyAddr())
			})
			signalQuit()
			return <-shutdownErr
		}
		if useUIWindow && !flagHidden {
			if err := showLogWindow(); err != nil {
				log.Warn("无法创建界面窗口，保留控制台窗口以便查看日志", "err", err)
			} else {
				log.Info("窗口已打开：点 × 只隐藏窗口，服务继续运行（退出请执行 tongtu stop）")
			}
		}
		fmt.Println("  按 Ctrl+C 停止")
		select {
		case <-sig:
			fmt.Println("\n收到中断信号，正在停止…")
		case <-quit:
			fmt.Println("\n正在停止…")
		}
		return shutdown()
	},
}

func bringUpUI(ready <-chan struct{}, log *slog.Logger, show bool) {
	select {
	case <-ready:
	case <-time.After(15 * time.Second):
		log.Warn("托盘未就绪（可能有另一个 tongtu 实例在运行）")
	}
	if hasLogWindow {
		if err := prepareLogWindow(); err != nil {
			log.Warn("无法创建界面窗口，保留控制台窗口以便查看日志", "err", err)
			return
		}
		// Windows 托盘模式下静默驻留托盘（不主动弹出日志窗口黑框），需要时左键或右键托盘打开快捷面板；
		// macOS 仍按原行为展示菜单栏玻璃面板。
		if show && runtime.GOOS != "windows" {
			if err := showLogWindow(); err != nil {
				log.Warn("显示界面窗口失败（可从托盘菜单重试）", "err", err)
			}
		}
	}
	if detachConsole() {
		log.Info("已从启动它的终端分离：关闭该终端窗口不再影响通途",
			"退出", "点击托盘图标 → 退出（或执行 tongtu stop）")
	} else if !consoleAttached() {
		log.Info("界面已就绪，通途不依赖终端运行",
			"说明", "关闭终端窗口不影响通途", "退出", "点击托盘图标 → 退出（或执行 tongtu stop）")
	} else {
		log.Debug("界面已就绪，但仍连接着启动它的控制台",
			"说明", "该控制台关闭时会一并结束通途（GUI 方式启动不会出现这种情况）")
	}
	log.Debug("界面窗口已就绪", "可见", show && runtime.GOOS != "windows")
}

func ensureMITMCert(cfg *config.Config, log *slog.Logger, interactive bool) (*mitm.CA, string) {
	ca, err := mitm.LoadOrCreate(config.Dir())
	if err != nil {
		log.Error("本地 CA 不可用，本次不启用无 SNI 反代", "err", err)
		return nil, "根证书加载失败，详见日志"
	}
	installed, _ := mitm.Installed(ca)
	if !installed && cfg.MITM.AutoCert && interactive {
		certPath, _ := mitm.CertPaths(config.Dir())
		if askInstallCert(certPath) {
			if err := mitm.Install(ca); err != nil {
				log.Error("安装根证书失败，本次不启用无 SNI 反代", "err", err)
				return nil, "根证书安装失败，详见日志"
			}
			installed = true
			log.Info("已安装本地根证书")
		}
	}
	if !installed {
		if !interactive {
			log.Warn("未安装本地根证书，本次不启用无 SNI 反代（非交互启动不会自动安装）",
				"修复", "执行 tongtu cert install 后重启通途")
		} else {
			log.Warn("未安装本地根证书，本次不启用无 SNI 反代（steamcommunity / raw 仍不可用；执行 tongtu cert install 可手动安装）")
		}
		return nil, "缺根证书，执行 tongtu cert install 后重启"
	}
	return ca, ""
}

func askInstallCert(certPath string) bool {
	desc := mitm.InstallPrompt(certPath)
	if !consoleAvailable() {
		return messageBox("通途 Tongtu — 安装根证书", desc+"\n\n是否现在安装？",
			mbYesNo|mbIconQuestion) == messageBoxYes
	}
	fmt.Println(desc)
	fmt.Print("是否安装? [y/N]: ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

func onOff(b bool) string {
	if b {
		return "开"
	}
	return "关"
}

func windowStatusOf(a *app.App, cfg *config.Config) windowStatus {
	st := a.Status()
	level := statusLevel(st.Running,
		modeWish{st.WantSystemProxy, st.SystemProxy},
		modeWish{st.WantMITM, st.MITM})
	state := "运行中"
	switch {
	case st.Paused:
		state, level = "已暂停", stateOff
	case level == stateDegraded:
		state = "部分生效"
	case level == stateOff:
		state = "已停止"
	}
	if level == stateOK && st.Health.State == app.HealthDegraded {
		level = stateDegraded
		state = "部分生效"
	}
	if st.Paused && st.PauseRemainSec > 0 {
		state += "，" + units.PauseRemain(st.PauseRemainSec) + "后自动恢复"
	}
	detail := []string{
		"服务组 " + strings.Join(st.Services, "、"),
		fmt.Sprintf("活跃隧道 %d", st.Proxy.Active),
		fmt.Sprintf("↓%s ↑%s", units.Bytes(st.Proxy.BytesIn), units.Bytes(st.Proxy.BytesOut)),
	}
	if st.Running {
		detail = append(detail, "已运行 "+units.Uptime(st.UptimeSec))
	}
	if st.ProxyNote != "" {
		detail = append(detail, "系统代理"+st.ProxyNote)
	}
	if st.Health.HealCount > 0 {
		detail = append(detail, fmt.Sprintf("自愈 %d 次", st.Health.HealCount))
	}
	if st.Health.State == app.HealthDegraded && st.Health.Reason != "" {
		detail = append(detail, st.Health.Reason)
	}
	return windowStatus{
		Title:     "通途 Tongtu " + Version,
		State:     state,
		Level:     level,
		Paused:    st.Paused,
		Autostart: tray.AutostartOn(),
		Items: []windowStatusItem{
			{Label: "系统代理", On: st.SystemProxy, Action: uiIDSys},
			{Label: "无SNI反代", On: st.MITM, Action: uiIDMITM},
		},
		Detail:        detail,
		UptimeSec:     st.UptimeSec,
		ActiveTunnels: st.Proxy.Active,
		BytesIn:       st.Proxy.BytesIn,
		BytesOut:      st.Proxy.BytesOut,
		Services:      append([]string(nil), st.Services...),
	}
}

func guardRow(breakawayFailed bool) (summaryRow, bool) {
	if !breakawayFailed {
		return summaryRow{}, false
	}
	return summaryRow{
		Mark:  markWarn,
		Label: "崩溃防护",
		Value: "受限（监护进程无法脱离当前启动方式；异常退出要等下次启动才还原）",
	}, true
}

func modeRow(label string, want, have bool, okText, offText, failText string) summaryRow {
	switch {
	case have:
		return summaryRow{Mark: markOK, Label: label, Value: okText}
	case want:
		return summaryRow{Mark: markWarn, Label: label, Value: failText}
	default:
		return summaryRow{Mark: markInfo, Label: label, Value: offText}
	}
}

func refreshWindowStatus(a *app.App, cfg *config.Config, quit <-chan struct{}) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-quit:
			return
		case <-t.C:
			setWindowStatus(windowStatusOf(a, cfg))
		}
	}
}

func wireWindowActions(a *app.App, cfg *config.Config, log *slog.Logger, quit func()) {
	setWindowActionsHook(func() windowActions {
		return windowActions{
			ToggleMode: func(id string, on bool) error {
				if id == uiIDSys {
					return a.SetMode(on)
				}
				if id == uiIDMITM {
					return a.SetMITM(on)
				}
				return fmt.Errorf("未知开关 %q", id)
			},
			ToggleService: func(id string, on bool) error { return tray.SetService(a, id, on) },
			SetAutostart:  tray.SetAutostart,
			OpenConfig:    func() error { return tray.OpenInNotepad(a.ConfigPath()) },
			CopyAddr: func() error {
				st := a.Status()
				if !st.Running || st.Listen == "" {
					return fmt.Errorf("本地代理还没启动，暂时没有地址可复制")
				}
				return clipboard.Copy("http://" + st.Listen)
			},
			Quit:       quit,
			Refresh:    func() { setWindowStatus(windowStatusOf(a, cfg)) },
			SelfTest:   func(ctx context.Context) []selfcheck.Row { return runSelfCheck(ctx, a) },
			EnsureCert: func() (bool, error) { return tray.EnsureCert(a.DataDir()) },
			StopAll:    a.StopAll,
			PauseFor:   a.PauseFor,
			Resume:     a.Resume,
			ProxyAddr: func() string {
				if st := a.Status(); st.Running {
					return st.Listen
				}
				return ""
			},
			CheckUpdate: func() { checkUpdateDialog(log, a.ProxyAddr()) },
		}
	})
}

func init() {
	rootCmd.RunE = startCmd.RunE
	rootCmd.Args = cobra.NoArgs
	rootCmd.AddCommand(startCmd)
	f := rootCmd.PersistentFlags()
	f.BoolVar(&flagNoTray, "no-tray", false, "不显示系统托盘图标")
	f.BoolVar(&flagNoSysProxy, "no-sysproxy", false, "本次启动不接管系统代理")
	f.BoolVar(&flagNoMITM, "no-mitm", false, "本次启动不启用无 SNI 反代")
	f.BoolVar(&flagHidden, "hidden", false, "不显示界面窗口（供开机自启使用）")
}
