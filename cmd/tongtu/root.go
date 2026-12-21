package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"tongtu/internal/app"
	"tongtu/internal/autostart"
	"tongtu/internal/config"
	"tongtu/internal/control"
	"tongtu/internal/mitm"
	"tongtu/internal/resolver"
	"tongtu/internal/selfcheck"
	"tongtu/internal/sysproxy"
	"tongtu/internal/tray"
	"tongtu/internal/units"
	"tongtu/internal/update"
)

var flagConfig string

var rootCmd = &cobra.Command{
	Use:   "tongtu",
	Short: "通途（Tongtu）— 轻量的 Steam / GitHub 网络加速",
	Long: `通途（Tongtu）只做一件事：在境内网络下稳定访问 Steam 社区与 GitHub 及其附属站点。
  - 本地正向代理：白名单域名经 DoH 干净解析后直连（绕过 DNS 污染）
  - 系统代理模式（默认开启）：接管浏览器流量（无需管理员权限、无需证书）
  - 无 SNI 反代（默认关闭）：本地解密被封域名、出站剥离 SNI（需先安装本地根证书）

不带任何子命令直接运行（例如双击 tongtu.exe）等同于执行 tongtu start。`,
	SilenceUsage:  true,
	SilenceErrors: true,
}

func init() {
	cobra.MousetrapHelpText = ""
	rootCmd.PersistentFlags().StringVar(&flagConfig, "config", "", "配置文件路径（默认 "+config.DefaultPath()+"）")
}

func main() { ensureConsole(); setDPIAware(); enableDarkMenus(); Execute() }

type silentError struct{ err error }

func (e silentError) Error() string { return e.err.Error() }
func (e silentError) Unwrap() error { return e.err }

// Execute 运行 CLI 并在失败时报告错误后退出。
func Execute() {
	if err := rootCmd.Execute(); err != nil {
		var se silentError
		if !errors.As(err, &se) {
			reportFatal(err)
		}
		os.Exit(1)
	}
}

func reportFatal(err error) {
	if consoleAvailable() {
		fmt.Fprintln(os.Stderr, "错误:", err.Error())
		return
	}
	messageBox("通途 Tongtu — 启动失败", err.Error(), mbOK|mbIconError)
}

func loadConfig() (*config.Config, error) { return config.Load(flagConfig) }
func configPath() string {
	if flagConfig != "" {
		return flagConfig
	}
	return config.DefaultPath()
}

// logLevel 是所有 handler 共用的运行时日志级别：配置文件里的 log.level 改动
// 保存后直接 Set，无需重建 logger 或重启进程。
var logLevel = new(slog.LevelVar)

func parseLogLevel(s string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// setLogLevel 应用新的日志级别，返回是否真的发生了变化。
func setLogLevel(s string) bool {
	lvl := parseLogLevel(s)
	if logLevel.Level() == lvl {
		return false
	}
	logLevel.Set(lvl)
	return true
}

var (
	logFileMu     sync.Mutex
	activeLogFile io.Closer
)

func closeLogFile() {
	logFileMu.Lock()
	f := activeLogFile
	activeLogFile = nil
	logFileMu.Unlock()
	if f != nil {
		_ = f.Close()
	}
}

func newLogger(cfg *config.Config) *slog.Logger {
	logLevel.Set(parseLogLevel(cfg.Log.Level))
	writers := []io.Writer{os.Stderr}
	closeLogFile()
	if path := cfg.LogFilePath(); path != "" {
		if f, err := openLogFile(path); err == nil {
			writers = append(writers, f)
			if c, ok := f.(io.Closer); ok {
				logFileMu.Lock()
				activeLogFile = c
				logFileMu.Unlock()
			}
		} else {
			fmt.Fprintln(os.Stderr, "警告: 日志文件打开失败:", err)
		}
	}
	opts := &slog.HandlerOptions{Level: logLevel}
	handlers := logHandlers{slog.NewTextHandler(logFanout(writers), opts)}
	if sink := logDisplay(); sink != nil {
		handlers = append(handlers, newWindowHandler(sink, logLevel))
	}
	return slog.New(handlers)
}

type logFanout []io.Writer

func (f logFanout) Write(p []byte) (int, error) {
	for _, w := range f {
		if w != nil {
			_, _ = w.Write(p)
		}
	}
	return len(p), nil
}

func openLogFile(path string) (io.Writer, error) {
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	return newRotatingLog(path, logMaxBytes, logKeepFiles)
}

const (
	logMaxBytes  = 5 << 20
	logKeepFiles = 3
)

type rotatingLog struct {
	path string
	max  int64
	keep int
	mu   sync.Mutex
	f    *os.File
	size int64
}

func newRotatingLog(path string, max int64, keep int) (*rotatingLog, error) {
	if max <= 0 {
		max = logMaxBytes
	}
	if keep < 0 {
		keep = 0
	}
	w := &rotatingLog{path: path, max: max, keep: keep}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	w.f = f
	if fi, err := f.Stat(); err == nil {
		w.size = fi.Size()
		if w.size >= w.max {
			w.rotate()
		}
	}
	return w, nil
}

func (w *rotatingLog) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return len(p), nil
	}
	if w.size > 0 && w.size+int64(len(p)) > w.max {
		w.rotate()
	}
	n, err := w.f.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingLog) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f == nil {
		return nil
	}
	err := w.f.Close()
	w.f = nil
	return err
}

func (w *rotatingLog) rotate() {
	if w.f != nil {
		_ = w.f.Close()
		w.f = nil
	}
	if w.keep > 0 {
		for i := w.keep - 1; i >= 1; i-- {
			_ = os.Rename(backupName(w.path, i), backupName(w.path, i+1))
		}
		_ = os.Rename(w.path, backupName(w.path, 1))
	} else {
		_ = os.Remove(w.path)
	}
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		f, err = os.OpenFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	}
	if err != nil {
		return
	}
	w.f, w.size = f, 0
	if fi, err := f.Stat(); err == nil {
		w.size = fi.Size()
	}
}

func backupName(path string, i int) string { return fmt.Sprintf("%s.%d", path, i) }

// Version 是发行版本号（由 VERSION 与构建参数保持一致）。
var Version = "1.4.1"

var (
	flagCheckUpdate bool
	flagStatusJSON  bool
)

var versionCmd = &cobra.Command{
	Use:   "version",
	Short: "显示版本号（--check 联网检查是否有新版本）",
	RunE: func(cmd *cobra.Command, args []string) error {
		fmt.Println("tongtu", Version)
		if !flagCheckUpdate {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		res, err := checkUpdateWithFallback(ctx, runningProxyAddr())
		switch {
		case errors.Is(err, update.ErrNoRelease):
			fmt.Println("仓库还没有发布版本")
		case err != nil:
			return fmt.Errorf("检查更新失败: %w", err)
		case res.Newer:
			fmt.Printf("发现新版本 v%s（当前 v%s）\n%s\n", res.Latest, res.Current, res.URL)
		default:
			fmt.Printf("已是最新版本（v%s）\n", res.Latest)
		}
		return nil
	},
}

var stopCmd = &cobra.Command{
	Use:   "stop",
	Short: "停止网络加速服务并还原系统代理",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		var sendErr error
		switch control.ProbeControlState(cfg.Control) {
		case control.PortTongtu:
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if _, err := control.Call(ctx, cfg.Control, "/shutdown", http.MethodPost); err != nil {
				sendErr = fmt.Errorf("发送停止指令失败: %w", err)
				fmt.Printf("警告: %v；继续检查遗留状态\n", sendErr)
			} else {
				for deadline := time.Now().Add(10 * time.Second); control.Running(cfg.Control) && time.Now().Before(deadline); {
					time.Sleep(200 * time.Millisecond)
				}
				cancel()
				if control.Running(cfg.Control) {
					return fmt.Errorf("已发送停止指令，但控制端口 %s 在 10 秒后仍在监听，请检查进程状态后重试", cfg.Control)
				}
				fmt.Println("tongtu 已停止，系统代理已还原（若期间系统代理被其他程序接管，则保留对方的设置）")
				return nil
			}
			cancel()
		case control.PortFree:
		default:
			fmt.Printf("提示: 控制端口 %s 被其他程序占用，未向其发送停止指令\n", cfg.Control)
		}
		if pid, busy := foreignLiveSession(); busy {
			fmt.Printf("另一个通途实例（pid=%d）仍在运行，已跳过遗留状态清理\n", pid)
			return sendErr
		}
		log := newLogger(cfg)
		app.RecoverStale(log)
		if !sysproxy.Active() {
			if err := autostart.ClearRunOnce(); err != nil {
				log.Warn("撤掉断电自愈项失败", "err", err)
			}
		}
		if sendErr != nil {
			fmt.Println("tongtu 可能仍在运行（停止指令未送达），已检查遗留的系统状态")
			return sendErr
		}
		fmt.Println("tongtu 未在运行，已检查并清理遗留的系统状态")
		return nil
	},
}

var statusCmd = &cobra.Command{
	Use:   "status",
	Short: "查看运行状态",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		switch control.ProbeControlState(cfg.Control) {
		case control.PortTongtu:
		case control.PortFree:
			return fmt.Errorf("tongtu 未在运行")
		case control.PortForeignHTTP:
			return fmt.Errorf("tongtu 未在运行（控制端口 %s 被其他 HTTP 程序占用）", cfg.Control)
		default:
			return fmt.Errorf("无法确认 tongtu 是否在运行：控制端口 %s 有程序监听，但响应无法识别", cfg.Control)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		body, err := control.Call(ctx, cfg.Control, "/status", "GET")
		if err != nil {
			return fmt.Errorf("获取状态失败: %w", err)
		}
		if flagStatusJSON {
			fmt.Println(string(body))
			return nil
		}
		var st app.Status
		if err := json.Unmarshal(body, &st); err != nil {
			return err
		}
		printStatus(&st)
		return nil
	},
}

func printStatus(st *app.Status) {
	fmt.Printf("状态:     %s\n", statusWord(st))
	if st.Paused && st.PauseRemainSec > 0 {
		fmt.Printf("自动恢复: %s后（%s）\n", units.PauseRemain(st.PauseRemainSec), time.Unix(st.PauseUntil, 0).Format("15:04"))
	}
	fmt.Printf("代理监听: %s（HTTP/HTTPS + SOCKS5）\n健康度:   %s", st.Listen, healthWord(st.Health))
	if st.Health.Reason != "" {
		fmt.Printf("（%s）", st.Health.Reason)
	}
	if st.Health.HealCount > 0 || st.Health.RecoverCount > 0 {
		fmt.Printf(" · 自愈 %d 次 · 网络恢复 %d 次", st.Health.HealCount, st.Health.RecoverCount)
	}
	sysTag, mitmTag := onOff(st.SystemProxy), onOff(st.MITM)
	if st.ProxyNote != "" {
		sysTag += "（" + st.ProxyNote + "）"
	}
	if !st.MITM && st.MITMNote != "" {
		mitmTag += "（" + st.MITMNote + "）"
	}
	fragLine := ""
	if st.Fragment {
		fragLine = "\nTLS分片:  开"
	}
	fmt.Printf("\n系统代理: %s\n无SNI反代: %s%s\n服务组:   %v\n流量:     请求 %d | 隧道 %d (活跃 %d) | 上传 %s 下载 %s\n",
		sysTag, mitmTag, fragLine, st.Services, st.Proxy.Requests, st.Proxy.Tunnels, st.Proxy.Active, units.Bytes(st.Proxy.BytesOut), units.Bytes(st.Proxy.BytesIn))
	if len(st.Proxy.Hosts) > 0 {
		fmt.Println("流量 Top:")
		for i, h := range st.Proxy.Hosts {
			if i >= 5 {
				break
			}
			fmt.Printf("  %-36s 请求 %d · 隧道 %d · ↓%s ↑%s\n",
				h.Host, h.Requests, h.Tunnels, units.Bytes(h.BytesIn), units.Bytes(h.BytesOut))
		}
	}
	fmt.Println("DNS 端点:")
	for _, h := range st.DNS {
		tag, extra := "[ok]  ", ""
		switch {
		case h.OK:
			if !h.LastOK.IsZero() {
				extra = " 上次成功 " + h.LastOK.Format("15:04:05")
			}
			if h.LatencyMs > 0 {
				extra += fmt.Sprintf(" · 平均 %dms", h.LatencyMs)
			}
		case h.LastError == "" && h.LastOK.IsZero():
			tag, extra = "[待测]", "（本次启动尚未使用）"
		default:
			tag, extra = "[fail]", " "+h.LastError
		}
		fmt.Printf("  %s %s%s\n", tag, h.Endpoint, extra)
	}
	if s := st.DNSStats; s.CacheHits+s.CacheMisses+s.NegativeHits+s.Coalesced+s.SystemFallbacks > 0 {
		fmt.Printf("DNS 统计: 缓存命中 %d · 未命中 %d · 负缓存命中 %d · 并发合并 %d · 回退系统解析 %d\n",
			s.CacheHits, s.CacheMisses, s.NegativeHits, s.Coalesced, s.SystemFallbacks)
	}
}

func statusWord(st *app.Status) string {
	switch {
	case st.Paused:
		return "已暂停 (" + formatUptime(st.UptimeSec) + "，可恢复：点窗口 / 面板的开关或托盘「恢复全部加速」)"
	case st.Running:
		return "运行中 (" + formatUptime(st.UptimeSec) + ")"
	}
	return "已停止"
}

var healthWords = map[string]string{app.HealthOK: "正常", app.HealthDegraded: "降级", app.HealthHealing: "恢复中", app.HealthPaused: "已暂停", app.HealthStopped: "已停止"}

func healthWord(h app.Health) string {
	if w, ok := healthWords[h.State]; ok {
		return w
	}
	return "未知"
}

func formatUptime(sec int64) string {
	d := time.Duration(sec) * time.Second
	if d < time.Minute {
		return fmt.Sprintf("%d 秒", int(d.Seconds()))
	}
	if d < time.Hour {
		return fmt.Sprintf("%d 分 %d 秒", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%d 时 %d 分", int(d.Hours()), int(d.Minutes())%60)
}

var testCmd = &cobra.Command{
	Use:   "test [域名...]",
	Short: "测试 DoH 解析与连通性（验证加速效果）",
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		hosts := args
		if len(hosts) == 0 {
			hosts = selfcheck.DefaultHosts
		}
		res := resolver.New(resolver.Config{
			Endpoints: cfg.DNS.Endpoints, Timeout: cfg.DNSTimeout(),
			CacheMin: time.Duration(cfg.DNS.CacheMinSec) * time.Second, CacheMax: time.Duration(cfg.DNS.CacheMaxSec) * time.Second,
			RemoteHosts: cfg.DNS.RemoteHosts, StaticHosts: cfg.DNS.StaticHosts,
		}, slog.New(slog.NewTextHandler(io.Discard, nil)))
		st := runningStatus(cfg)
		listen, mitmOn, patterns := probeTargets(cfg, st)
		proxyUp := st != nil && control.Running(listen)
		if proxyUp {
			fmt.Printf("检测到本地代理 %s，额外测试经代理的 HTTPS 访问\n\n", listen)
		} else {
			fmt.Print("本地代理未运行，仅测试解析与直连（可先执行 tongtu start 再测）\n\n")
		}
		p := &selfcheck.Prober{Res: res, Listen: listen, ProxyUp: proxyUp, MITMOn: mitmOn, MITMPatterns: patterns, Timeout: 20 * time.Second}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		rows := p.Run(ctx, hosts)
		w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(w, "结论\t域名\t解析IP(干净)\tDNS\tTCP:443\t直连HTTPS\t经代理\t无SNI反代")
		for _, r := range rows {
			ip, dns, tcp, direct, proxy := r.IP, "-", "-", r.Direct, r.Proxy
			if !r.DNSOK {
				ip, dns = "-", "失败"
			} else {
				dns, tcp = fmt.Sprintf("%dms", r.DNSMs), r.TCP
			}
			if !r.ProxyTested {
				proxy = "-"
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Verdict.Word(), r.Host, ip, dns, tcp, direct, proxy, r.MITM)
		}
		if err := w.Flush(); err != nil {
			return err
		}
		fmt.Println("\n结论: " + selfcheck.Summary(rows))
		return nil
	},
}

func runningStatus(cfg *config.Config) *app.Status {
	if control.ProbeControlState(cfg.Control) != control.PortTongtu {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	body, err := control.Call(ctx, cfg.Control, "/status", "GET")
	if err != nil {
		return nil
	}
	var st app.Status
	if json.Unmarshal(body, &st) != nil {
		return nil
	}
	return &st
}

func probeTargets(cfg *config.Config, st *app.Status) (listen string, mitmOn bool, patterns []string) {
	listen, mitmOn = cfg.Listen, cfg.MITM.Enabled
	if st != nil && st.Listen != "" {
		listen, mitmOn = st.Listen, st.MITM
	}
	return app.LocalDialAddr(listen), mitmOn, cfg.MITMPatterns()
}

func reloadConfigFile(a *app.App, path string) (bool, *config.Config, error) {
	next, err := config.LoadReadOnly(path)
	if err != nil {
		return false, nil, err
	}
	if err := next.Validate(); err != nil {
		return false, nil, err
	}
	levelChanged := setLogLevel(next.Log.Level)
	rulesChanged, err := a.ReloadRules(next)
	if err != nil {
		return false, nil, err
	}
	return rulesChanged || levelChanged, next, nil
}

func watchConfigFile(ctx context.Context, a *app.App, path string, log *slog.Logger) {
	last, lastErr := configStamp(path), ""
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		st := configStamp(path)
		if st == "" || st == last {
			continue
		}
		time.Sleep(400 * time.Millisecond)
		if configStamp(path) != st {
			continue
		}
		last = st
		changed, next, err := reloadConfigFile(a, path)
		if err != nil {
			if msg := err.Error(); msg != lastErr {
				lastErr = msg
				log.Error("配置文件有误或应用失败，本次改动未生效（继续使用原来的规则）", "err", err)
			}
			continue
		}
		lastErr = ""
		if changed {
			log.Info("配置已热生效（端口与 DNS 端点仍需重启）",
				"services", next.Services,
				"自定义域名", len(next.ProxyPatterns()),
				"反代域名", len(next.MITMPatterns()),
				"TLS分片", next.Fragment.Enabled,
				"日志级别", next.Log.Level)
		}
	}
}

func configStamp(path string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fi.ModTime().Format(time.RFC3339Nano) + "|" + strconv.FormatInt(fi.Size(), 10)
}

func runningProxyAddr() string {
	cfg, err := config.LoadReadOnly(configPath())
	if err != nil {
		return ""
	}
	if st := runningStatus(cfg); st != nil && st.Running && st.Listen != "" {
		return app.LocalDialAddr(st.Listen)
	}
	return ""
}

func checkUpdateWithFallback(ctx context.Context, proxyAddr string) (update.Result, error) {
	if proxyAddr != "" {
		if res, err := update.WithProxy(proxyAddr).Check(ctx, Version); err == nil || errors.Is(err, update.ErrNoRelease) {
			return res, err
		}
	}
	return update.Default().Check(ctx, Version)
}

func checkUpdateDialog(log *slog.Logger, proxyAddr string) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if log != nil {
		log.Info("正在检查更新…")
	}
	res, err := checkUpdateWithFallback(ctx, proxyAddr)
	switch {
	case errors.Is(err, update.ErrNoRelease):
		messageBox("通途 Tongtu — 检查更新", "仓库还没有发布版本。\n\n当前版本 v"+Version, mbOK|mbIconInformation|mbTopMost)
	case err != nil:
		if log != nil {
			log.Warn("检查更新失败", "err", err)
		}
		messageBox("通途 Tongtu — 检查更新失败", err.Error()+"\n\n请检查网络后重试。", mbOK|mbIconError|mbTopMost)
	case res.Newer:
		msg := fmt.Sprintf("当前 v%s，最新 v%s。\n\n是否打开下载页面？", res.Current, res.Latest)
		if messageBox("通途 Tongtu — 发现新版本", msg, mbYesNo|mbIconQuestion|mbSetForeground|mbTopMost) != messageBoxYes {
			return
		}
		if err := tray.OpenPath(res.URL); err != nil {
			messageBox("通途 Tongtu — 打开下载页失败", err.Error()+"\n\n请手动打开：\n"+res.URL, mbOK|mbIconError)
		}
	default:
		messageBox("通途 Tongtu — 检查更新", "已是最新版本（v"+res.Latest+"）。", mbOK|mbIconInformation|mbTopMost)
	}
}

var autostartCmd = &cobra.Command{Use: "autostart", Short: "管理开机自启"}
var autostartOnCmd = &cobra.Command{
	Use: "on", Short: "开启开机自启",
	RunE: func(cmd *cobra.Command, args []string) error {
		exe, err := os.Executable()
		if err != nil {
			return fmt.Errorf("无法确定程序路径: %w", err)
		}
		if abs, err := filepath.Abs(exe); err == nil {
			exe = abs
		}
		cmdLine := autostart.CommandLine(exe)
		if err := autostart.EnableRun(cmdLine); err != nil {
			return err
		}
		fmt.Printf("已开启开机自启（当前用户，登录时启动）\n  命令: %s\n", cmdLine)
		return nil
	},
}
var autostartOffCmd = &cobra.Command{
	Use: "off", Short: "关闭开机自启",
	RunE: func(cmd *cobra.Command, args []string) error {
		if err := autostart.DisableRun(); err != nil {
			return fmt.Errorf("关闭开机自启时出错: %w", err)
		}
		fmt.Println("已关闭开机自启")
		return nil
	},
}
var autostartStatusCmd = &cobra.Command{
	Use: "status", Short: "查看开机自启状态",
	RunE: func(cmd *cobra.Command, args []string) error {
		info, err := autostart.Query()
		if err != nil {
			return err
		}
		if info.RunCmd != "" {
			fmt.Printf("开机自启: 开（当前用户）\n  命令: %s\n", info.RunCmd)
		} else {
			fmt.Println("开机自启: 关")
		}
		return nil
	},
}

var certCmd = &cobra.Command{Use: "cert", Short: "管理「无 SNI 反代」的本地根证书"}
var certInstallCmd = &cobra.Command{Use: "install", Short: "生成（如不存在）并安装本地根证书", RunE: func(*cobra.Command, []string) error { return runCertCmd("install") }}
var certUninstallCmd = &cobra.Command{Use: "uninstall", Short: "从当前用户存储移除本地根证书（幂等）", RunE: func(*cobra.Command, []string) error { return runCertCmd("uninstall") }}
var certStatusCmd = &cobra.Command{Use: "status", Short: "查看证书状态", RunE: func(*cobra.Command, []string) error { return runCertCmd("status") }}

func runCertCmd(op string) error {
	ca, err := mitm.LoadOrCreate(config.Dir())
	if err != nil {
		return err
	}
	switch op {
	case "install":
		if ok, _ := mitm.Installed(ca); ok {
			fmt.Println("本地根证书已安装（无需重复操作）")
		} else if err := mitm.Install(ca); err != nil {
			return err
		} else {
			fmt.Println("已安装本地根证书到当前用户存储 ✓")
		}
	case "uninstall":
		if err := mitm.Uninstall(ca); err != nil {
			return err
		}
		fmt.Println("已移除本地根证书（如从未安装则无影响）")
		return nil
	case "status":
		if ok, err := mitm.Installed(ca); err != nil {
			return err
		} else if ok {
			fmt.Println("状态: 已安装 ✓")
		} else {
			fmt.Println("状态: 未安装（无 SNI 反代不会启用）")
		}
	}
	printCertInfo(ca)
	return nil
}

func printCertInfo(ca *mitm.CA) {
	certPath, keyPath := mitm.CertPaths(config.Dir())
	fmt.Printf("  指纹(SHA1): %s\n  证书:       %s\n  私钥:       %s\n  提示:       Firefox 需在「设置→隐私与安全→证书」手动导入 %s\n",
		ca.Thumbprint(), certPath, keyPath, certPath)
}

const recoverSubcommand = "__recover"

var runOnceArmed atomic.Bool
var (
	runOnceGet   = autostart.RunOnceCommand
	runOnceSet   = autostart.SetRunOnce
	runOnceClear = autostart.ClearRunOnce
)

func armRunOnce(log *slog.Logger) {
	self, err := os.Executable()
	if err != nil {
		return
	}
	want := autostart.RecoverCommand(self)
	if cur, err := runOnceGet(); err == nil && cur == want {
		runOnceArmed.Store(true)
		return
	}
	if err := runOnceSet(want); err != nil {
		if log != nil {
			log.Warn("断电自愈：无法登记重启还原项", "err", err)
		}
		return
	}
	if !runOnceArmed.Swap(true) && log != nil {
		log.Info("已登记断电自愈：万一异常掉电，下次登录会自动还原系统代理")
	}
}

func disarmRunOnce(log *slog.Logger) {
	cur, err := runOnceGet()
	if err != nil || cur == "" {
		if err == nil {
			runOnceArmed.Store(false)
		}
		return
	}
	if err := runOnceClear(); err != nil {
		if log != nil {
			log.Warn("断电自愈：撤掉重启还原项失败", "err", err)
		}
		return
	}
	runOnceArmed.Store(false)
	guardLog("已撤掉断电自愈项（系统状态已还原）")
}

var recoverCmd = &cobra.Command{
	Use: recoverSubcommand, Short: "还原上次异常掉电遗留的系统状态（系统登录时自动调用）", Hidden: true, Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		log := slog.Default()
		if cfg, err := loadConfig(); err == nil {
			log = newLogger(cfg)
		}
		recycleStaleGuard()
		app.RecoverStale(log)
		if !stateActive() {
			if err := autostart.ClearRunOnce(); err != nil {
				log.Warn("断电自愈：清理重启还原项失败", "err", err)
			}
		}
		log.Info("断电自愈：已检查并还原上次遗留的系统代理")
		return nil
	},
}

func init() {
	versionCmd.Flags().BoolVar(&flagCheckUpdate, "check", false, "联网检查 GitHub 上是否有新版本（只检查，不下载）")
	statusCmd.Flags().BoolVar(&flagStatusJSON, "json", false, "输出原始 JSON")
	autostartCmd.AddCommand(autostartOnCmd, autostartOffCmd, autostartStatusCmd)
	certCmd.AddCommand(certInstallCmd, certUninstallCmd, certStatusCmd)
	rootCmd.AddCommand(versionCmd, stopCmd, statusCmd, testCmd, autostartCmd, certCmd, recoverCmd)
}
