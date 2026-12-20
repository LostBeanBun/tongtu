package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"tongtu/internal/config"
	"tongtu/internal/mitm"
	"tongtu/internal/proxy"
	"tongtu/internal/resolver"
	"tongtu/internal/rules"
	"tongtu/internal/selfcheck"
	"tongtu/internal/sysproxy"
)

var (
	sysHeld     = sysproxy.Held
	sysEnable   = sysproxy.Enable
	sysDisable  = sysproxy.Disable
	sysRetarget = sysproxy.Retarget
	sysLive     = sysproxy.LiveState
)

// Status 是状态查询的返回体。
type Status struct {
	Running         bool              `json:"running"`
	Listen          string            `json:"listen"`
	UptimeSec       int64             `json:"uptime_sec"`
	SystemProxy     bool              `json:"system_proxy"` // 系统代理「实际生效中」（仍由本实例持有）
	WantSystemProxy bool              `json:"want_system_proxy"`
	ProxyNote       string            `json:"proxy_note,omitempty"` // 系统代理没生效的原因（如被别的程序接管）
	MITM            bool              `json:"mitm"`                 // 无 SNI 反代是否启用
	WantMITM        bool              `json:"want_mitm"`            // 配置是否期望启用无 SNI 反代
	MITMNote        string            `json:"mitm_note,omitempty"`  // 反代未启用的原因（启用时为空）
	Fragment        bool              `json:"fragment,omitempty"`   // TLS ClientHello 分片是否启用
	Paused          bool              `json:"paused"`               // 是否处于「一键暂停」（进程仍在，对外影响已撤回）
	PauseUntil      int64             `json:"pause_until,omitempty"`
	PauseRemainSec  int64             `json:"pause_remain_sec,omitempty"`
	Services        []string          `json:"services"`
	Proxy           proxy.Snapshot    `json:"proxy"`
	DNS             []resolver.Health `json:"dns"`
	DNSStats        resolver.Stats    `json:"dns_stats"`
	Health          Health            `json:"health"`
}

// Options 由调用方注入 App 所需依赖。
type Options struct {
	Config     *config.Config
	Rules      *rules.Set
	SysProxy   bool     // 是否接管系统代理
	MITMCA     *mitm.CA // 无 SNI 反代根证书；nil 表示不启用
	MITMNote   string   // 反代未能启用的原因（启用时留空；用于给用户交代，不参与逻辑）
	Warmup     bool     // 启动后在后台预热反代/白名单域名（见 proxy.Warm）
	ConfigPath string   // 配置文件路径（托盘切换后持久化用；空则用默认路径）
	Log        *slog.Logger
}

// App 持有全部运行时组件及其生命周期。
type App struct {
	cfg            *config.Config
	cfgPath        string
	log            *slog.Logger
	res            *resolver.Resolver
	px             *proxy.Proxy
	rs             *rules.Set
	svcIDs         []string
	mitmCa         *mitm.CA
	mitmNote       string // 反代未启用的原因（启用成功时清空）
	warm           bool   // 启动后是否预热反代/白名单域名
	paused         *pauseState
	pauseUntil     time.Time
	pauseGen       int64
	pauseTimer     *time.Timer
	mu             sync.Mutex
	ln             net.Listener
	srv            *http.Server
	sysSaved       *sysproxy.Values
	sysAddr        string // 实际写入系统代理的地址（与 ln.Addr 解耦，防止自愈换口失败后丢失还原凭证）
	sysOn          bool
	wantSysProxy   bool
	startedAt      time.Time
	stopped        bool
	cancel         context.CancelFunc
	loopCtx        context.Context
	health         Health
	recoverMu      sync.Mutex
	lastRecover    time.Time
	lastDNSReset   time.Time
	netMu          sync.Mutex
	netFingerprint string
}

// New 创建 App（不开始监听）。
func New(opts Options) *App {
	log := opts.Log
	if log == nil {
		log = slog.Default()
	}
	res := resolver.New(resolver.Config{
		Endpoints:   opts.Config.DNS.Endpoints,
		Timeout:     opts.Config.DNSTimeout(),
		CacheMin:    time.Duration(opts.Config.DNS.CacheMinSec) * time.Second,
		CacheMax:    time.Duration(opts.Config.DNS.CacheMaxSec) * time.Second,
		RemoteHosts: opts.Config.DNS.RemoteHosts,
		StaticHosts: opts.Config.DNS.StaticHosts,
	}, log)
	if opts.Rules != nil {
		opts.Rules.AddPatterns(opts.Config.ProxyPatterns())
	}
	px := proxy.New(opts.Rules, res, log)
	px.SetLookupAll(res.LookupAll)                 // 隧道路径也用多端点并查候选
	px.SetLookupAllUncached(res.LookupAllUncached) // 无 SNI 优选用新鲜候选
	a := &App{cfg: opts.Config, cfgPath: opts.ConfigPath, log: log, res: res, px: px, rs: opts.Rules, svcIDs: append([]string(nil), opts.Config.Services...), wantSysProxy: opts.SysProxy, mitmNote: opts.MITMNote, warm: opts.Warmup, health: Health{State: HealthStopped}}
	if opts.MITMCA != nil {
		a.configureMITM(opts.MITMCA)
	}
	a.configureFragmentLocked()
	return a
}

func (a *App) runningLocked() bool { return a.ln != nil && !a.stopped }
func (a *App) checkRunningLocked() error {
	if !a.runningLocked() {
		return fmt.Errorf("服务未启动")
	}
	return nil
}

func (a *App) configureMITM(ca *mitm.CA) {
	// 每次 CONNECT / SNI 握手都会问一次白名单：编译一次，避免每次都重新分配并规范化模式。
	matcher := rules.NewMatcher(a.cfg.MITMPatterns())
	a.px.EnableMITM(ca, matcher.Match)
	a.mitmCa, a.mitmNote = ca, ""
}

func (a *App) configureFragmentLocked() {
	if a.cfg == nil || !a.cfg.Fragment.Enabled {
		a.px.DisableFragment()
		return
	}
	opts := proxy.FragmentOptions{
		Size:     a.cfg.Fragment.Size,
		Interval: time.Duration(a.cfg.Fragment.IntervalMs) * time.Millisecond,
	}
	var match func(string) bool
	if len(a.cfg.Fragment.Domains) > 0 {
		m := rules.NewMatcher(a.cfg.Fragment.Domains)
		match = m.Match
	} else if a.rs != nil {
		rs := a.rs
		match = rs.Match
	}
	a.px.EnableFragment(opts, match)
}

func (a *App) warmHosts() []string {
	seen := make(map[string]bool)
	var out []string
	add := func(h string) {
		h = strings.ToLower(strings.TrimSpace(h))
		if h != "" && !seen[h] {
			seen[h] = true
			out = append(out, h)
		}
	}
	if a.rs != nil {
		for _, h := range a.rs.Hosts() {
			add(h)
		}
	}
	if a.cfg != nil {
		for _, d := range a.cfg.MITMPatterns() {
			if !strings.Contains(d, "*") {
				add(d)
			}
		}
	}
	return out
}

// Start 启动本地代理监听，并按需接管系统代理。可重复调用会报错。
func (a *App) Start() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ln != nil {
		return fmt.Errorf("服务已在运行")
	}
	ln, err := a.listenProxyLocked(a.cfg.Listen)
	if err != nil {
		return fmt.Errorf("监听 %s 失败: %w", a.cfg.Listen, err)
	}
	a.serveProxyLocked(ln)
	if warn := a.cfg.ListenWarning(); warn != "" {
		a.log.Warn(warn)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.loopCtx = ctx
	a.startedAt = time.Now()
	if a.wantSysProxy {
		if err := a.takeSysProxyLocked(); err != nil {
			if errors.Is(err, sysproxy.ErrHeldByPeer) {
				a.log.Warn("系统代理正被另一个通途实例持有，本次不接管", "err", err)
			} else {
				a.log.Error("接管系统代理失败", "err", err)
			}
		}
	}
	if a.warm {
		go a.px.Warm(ctx, a.warmHosts(), 4)
	}
	a.health = Health{State: HealthOK, CheckedAt: time.Now()}
	go a.healthLoop(ctx)
	return nil
}

// Shutdown 优雅停止：还原系统代理、关闭监听。幂等。
func (a *App) Shutdown(ctx context.Context) error {
	a.mu.Lock()
	if a.stopped {
		a.mu.Unlock()
		return nil
	}
	a.stopped = true
	cancel := a.cancel
	srv := a.srv
	sysOn, saved := a.sysOn, a.sysSaved
	addr := a.sysHeldAddrLocked()
	a.sysOn, a.sysSaved, a.sysAddr = false, nil, ""
	a.health.State = HealthStopped
	a.health.Reason = ""
	a.health.CheckedAt = time.Now()
	a.pauseGen++
	a.pauseUntil = time.Time{}
	a.stopPauseTimerLocked()
	a.paused = nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	var errs []error
	if sysOn {
		if err := a.releaseSysProxy(saved, addr, "系统代理已被其他程序接管，退出时未还原（避免覆盖对方的设置）"); err != nil {
			errs = append(errs, err)
		}
	}
	if srv != nil {
		srvCtx, srvCancel := context.WithTimeout(ctx, 2*time.Second)
		err := srv.Shutdown(srvCtx)
		srvCancel()
		if err != nil {
			_ = srv.Close()
			if !errors.Is(err, context.DeadlineExceeded) {
				errs = append(errs, err)
			}
		}
	}
	a.log.Info("服务已停止，系统状态已还原")
	return errors.Join(errs...)
}

// SetMode 运行时切换系统代理开关（供托盘菜单与控制 API 使用）。
func (a *App) SetMode(sys bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkRunningLocked(); err != nil {
		return err
	}
	a.wantSysProxy = sys
	var errs []error
	held := a.sysProxyHeld()
	changed := false
	if sys && !held {
		if err := a.takeSysProxyLocked(); err != nil {
			errs = append(errs, err)
		} else {
			changed = true
		}
	} else if !sys {
		if held {
			if err := a.releaseSysProxy(a.sysSaved, a.sysHeldAddrLocked(), "系统代理刚刚被其他程序接管，未还原（避免覆盖对方的设置）"); err != nil {
				errs = append(errs, err)
			} else {
				a.sysOn, a.sysSaved, a.sysAddr = false, nil, ""
				changed = true
			}
		} else if a.sysOn {
			// 系统代理已被外部接管或手动关闭：清掉本实例接管记录，避免健康检查永久降级。
			a.sysOn, a.sysSaved, a.sysAddr = false, nil, ""
			changed = true
		}
	}
	if len(errs) == 0 {
		if changed || a.cfg.SystemProxy != sys {
			a.cfg.SystemProxy = sys
			a.saveConfigLocked()
		}
		a.unpauseLocked(sys, false)
	}
	return errors.Join(errs...)
}

func (a *App) unpauseLocked(sys, mitm bool) {
	if a.paused == nil {
		return
	}
	if sys {
		a.paused.sys = false
	}
	if mitm {
		a.paused.mitm = false
	}
	if !a.paused.active() {
		a.paused, a.pauseUntil = nil, time.Time{}
		a.stopPauseTimerLocked()
		a.pauseGen++
	}
}

// SetMITM 运行时开关「无 SNI 反代」（托盘菜单用）。
// 启用前要求根证书已安装。
func (a *App) SetMITM(on bool) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkRunningLocked(); err != nil {
		return err
	}
	if on == (a.mitmCa != nil) {
		a.cfg.MITM.Enabled = on
		a.saveConfigLocked()
		return nil
	}
	if on {
		ca, err := mitm.LoadOrCreate(config.Dir())
		if err != nil {
			return fmt.Errorf("加载本地 CA 失败: %w", err)
		}
		if installed, _ := mitm.Installed(ca); !installed {
			return fmt.Errorf("根证书尚未安装，请先执行 tongtu cert install")
		}
		a.configureMITM(ca)
		a.cfg.MITM.Enabled = true
		a.unpauseLocked(false, true)
		a.log.Info("无 SNI 反代已启用")
	} else {
		if err := a.disableMITMLocked(); err != nil {
			return err
		}
		a.cfg.MITM.Enabled = false
		a.log.Info("无 SNI 反代已停用")
	}
	a.saveConfigLocked()
	return nil
}

// SetServices 运行时切换加速服务组（托盘菜单用）。至少需保留一个。
func (a *App) SetServices(ids []string) error {
	rs, err := rules.Load(ids)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkRunningLocked(); err != nil {
		return err
	}
	rs.AddPatterns(a.cfg.ProxyPatterns()) // 自定义站点不随服务组切换丢失
	a.applyRulesLocked(rs, ids, a.cfg.Custom, a.cfg.MITM.Domains)
	a.saveConfigLocked()
	a.log.Info("加速服务已切换", "services", a.svcIDs)
	return nil
}

func (a *App) applyRulesLocked(rs *rules.Set, svcIDs []string, custom config.CustomConfig, mitmDomains []string) {
	a.rs = rs
	a.svcIDs = append([]string(nil), svcIDs...)
	a.cfg.Services = append([]string(nil), svcIDs...)
	a.cfg.Custom = config.CustomConfig{
		Domains:     append([]string(nil), custom.Domains...),
		MITMDomains: append([]string(nil), custom.MITMDomains...),
	}
	a.cfg.MITM.Domains = append([]string(nil), mitmDomains...)
	a.px.SetRules(rs)
	if a.mitmCa != nil {
		a.configureMITM(a.mitmCa)
	}
	a.configureFragmentLocked()
}

// ReloadRules 重新应用配置文件里的「服务组 / 自定义站点 / 反代域名 / TLS 分片」，返回是否真的发生了变化。
func (a *App) ReloadRules(next *config.Config) (bool, error) {
	if next == nil {
		return false, fmt.Errorf("配置为空")
	}
	rs, err := rules.Load(next.Services)
	if err != nil {
		return false, err
	}
	rs.AddPatterns(next.ProxyPatterns())
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkRunningLocked(); err != nil {
		return false, err
	}
	fragSame := a.cfg.Fragment.Enabled == next.Fragment.Enabled &&
		a.cfg.Fragment.Size == next.Fragment.Size &&
		a.cfg.Fragment.IntervalMs == next.Fragment.IntervalMs &&
		equalStrings(a.cfg.Fragment.Domains, next.Fragment.Domains)
	if fragSame && equalStrings(a.svcIDs, next.Services) && equalStrings(a.cfg.ProxyPatterns(), next.ProxyPatterns()) && equalStrings(a.cfg.MITMPatterns(), next.MITMPatterns()) {
		return false, nil
	}
	a.cfg.Fragment = config.FragmentConfig{
		Enabled:    next.Fragment.Enabled,
		Size:       next.Fragment.Size,
		IntervalMs: next.Fragment.IntervalMs,
		Domains:    append([]string(nil), next.Fragment.Domains...),
	}
	a.applyRulesLocked(rs, next.Services, next.Custom, next.MITM.Domains)
	return true, nil
}

type pauseState struct {
	sys  bool
	mitm bool
}

func (p *pauseState) active() bool { return p != nil && (p.sys || p.mitm) }

// StopAll 一键暂停：还原系统代理、关掉无 SNI 反代，但进程与本地监听继续运行。
func (a *App) StopAll() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopAllLocked()
}

func (a *App) stopAllLocked() error {
	if err := a.checkRunningLocked(); err != nil {
		return err
	}
	a.pauseGen++
	a.pauseUntil = time.Time{}
	a.stopPauseTimerLocked()
	if a.paused.active() {
		return nil
	}
	p := &pauseState{sys: a.sysOn && a.sysProxyHeld(), mitm: a.mitmCa != nil}
	if !p.active() {
		a.paused = nil
		return nil
	}
	var errs []error
	if p.mitm {
		_ = a.disableMITMLocked()
	}
	if p.sys && a.sysOn {
		if err := a.releaseSysProxy(a.sysSaved, a.sysHeldAddrLocked(), "系统代理已被其他程序接管，暂停时未还原（避免覆盖对方的设置）"); err != nil {
			errs = append(errs, err)
			p.sys = false
		} else {
			a.sysOn, a.sysSaved, a.sysAddr = false, nil, ""
		}
	}
	a.paused = p
	if len(errs) > 0 {
		a.log.Warn("暂停未完全生效（部分项目还原失败）", "可恢复", true, "err", errors.Join(errs...))
		return errors.Join(errs...)
	}
	a.log.Info("已暂停加速：系统代理与反代均已还原", "可恢复", true)
	return nil
}

func (a *App) Paused() bool  { a.mu.Lock(); defer a.mu.Unlock(); return a.paused.active() }
func (a *App) Resume() error { a.mu.Lock(); defer a.mu.Unlock(); return a.resumeLocked("手动恢复") }

func (a *App) resumeLocked(trigger string) error {
	a.pauseGen++
	a.pauseUntil = time.Time{}
	a.stopPauseTimerLocked()
	if err := a.checkRunningLocked(); err != nil {
		return err
	}
	p := a.paused
	if !p.active() {
		a.paused = nil
		return nil
	}
	remaining := &pauseState{}
	var errs []error
	if p.mitm && a.mitmCa == nil {
		ca, err := mitm.LoadOrCreate(config.Dir())
		if err != nil {
			return fmt.Errorf("加载本地 CA 失败: %w", err)
		}
		if installed, _ := mitm.Installed(ca); !installed {
			return fmt.Errorf("根证书已被移除，无法恢复无 SNI 反代；请先安装证书")
		}
		a.configureMITM(ca)
	}
	if p.sys && !a.sysOn {
		if err := a.takeSysProxyLocked(); err != nil {
			errs = append(errs, err)
			remaining.sys = true
		}
	}
	if remaining.active() {
		a.paused = remaining
		return errors.Join(errs...)
	}
	a.paused = nil
	a.log.Info("已恢复加速", "trigger", trigger)
	return errors.Join(errs...)
}

func (a *App) disableMITMLocked() error { a.px.DisableMITM(); a.mitmCa = nil; return nil }

// ConfigPath 返回生效的配置文件路径。
func (a *App) ConfigPath() string {
	if a.cfgPath != "" {
		return a.cfgPath
	}
	return config.DefaultPath()
}

// DataDir 返回配置与证书等数据的目录。
func (a *App) DataDir() string { return config.Dir() }

func (a *App) saveConfigLocked() {
	if a.cfg == nil {
		return
	}
	path := a.ConfigPath()
	if err := config.Save(path, a.mergedConfigLocked(path)); err != nil {
		a.log.Warn("保存配置失败", "path", path, "err", err)
	}
}

func (a *App) mergedConfigLocked(path string) *config.Config {
	if _, err := os.Stat(path); err != nil {
		return a.cfg
	}
	disk, err := config.Load(path)
	if err != nil {
		a.log.Warn("磁盘配置读不出来，按内存配置整体写回", "path", path, "err", err)
		return a.cfg
	}
	merged := *disk
	merged.SystemProxy = a.cfg.SystemProxy
	merged.MITM.Enabled = a.cfg.MITM.Enabled
	merged.MITM.Domains = append([]string(nil), a.cfg.MITM.Domains...)
	merged.Services = append([]string(nil), a.cfg.Services...)
	merged.Custom = config.CustomConfig{
		Domains:     append([]string(nil), a.cfg.Custom.Domains...),
		MITMDomains: append([]string(nil), a.cfg.Custom.MITMDomains...),
	}
	return &merged
}

// takeSysProxyLocked 接管系统代理并记录原值；调用方需持有 a.mu。
func (a *App) takeSysProxyLocked() error {
	addr := a.proxyAddr()
	saved, err := sysEnable(addr)
	if err != nil {
		return err
	}
	a.sysSaved, a.sysAddr, a.sysOn = saved, addr, true
	return nil
}

func (a *App) sysHeldAddrLocked() string {
	if a.sysAddr != "" {
		return a.sysAddr
	}
	return a.proxyAddr()
}

// releaseSysProxy 还原系统代理；若已被其他程序接管只提示、不覆盖对方设置。
func (a *App) releaseSysProxy(saved *sysproxy.Values, addr, notHeldMsg string) error {
	out, err := sysDisable(saved, addr)
	if err != nil {
		return err
	}
	if out == sysproxy.NotHeld {
		a.log.Warn(notHeldMsg)
	}
	return nil
}

func (a *App) sysProxyHeld() bool {
	if !a.sysOn {
		return false
	}
	held, err := sysHeld(a.sysHeldAddrLocked())
	if err != nil {
		a.log.Debug("读取系统代理状态失败，按仍持有处理", "err", err)
		return true
	}
	return held
}

func proxyLossNote(v *sysproxy.Values, err error) string {
	switch {
	case err != nil:
		return "状态读取失败"
	case v != nil && v.ProxyEnable != nil && *v.ProxyEnable == 1:
		return "已被其他程序接管"
	default:
		return "已被关闭"
	}
}

func freeLoopbackAddr(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		host = "127.0.0.1"
	}
	return net.JoinHostPort(host, "0")
}

// SaveConfig 把当前配置持久化到配置文件（供调用方在改动配置后立即生效）。
// 写盘口径与托盘操作一致：磁盘为底、只覆盖运行时权威字段（见 saveConfigLocked）。
func (a *App) SaveConfig() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	path := a.ConfigPath()
	return config.Save(path, a.mergedConfigLocked(path))
}

// Status 返回当前状态快照。
func (a *App) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := Status{Running: a.runningLocked(), SystemProxy: a.sysOn && a.sysProxyHeld(), WantSystemProxy: a.wantSysProxy, MITM: a.mitmCa != nil, WantMITM: a.cfg.MITM.Enabled, MITMNote: a.mitmNote, Fragment: a.px.FragmentEnabled(), Services: append([]string(nil), a.svcIDs...), Paused: a.paused.active(), DNS: a.res.Health(), DNSStats: a.res.Stats(), Health: a.health, Proxy: a.px.Snapshot()}
	if a.sysOn && !st.SystemProxy {
		st.ProxyNote = proxyLossNote(sysLive())
	}
	if st.Paused {
		st.Health.State, st.Health.Reason = HealthPaused, ""
		if !a.pauseUntil.IsZero() {
			st.PauseUntil = a.pauseUntil.Unix()
			if remain := int64(time.Until(a.pauseUntil).Seconds()); remain > 0 {
				st.PauseRemainSec = remain
			}
		}
	}
	if !st.Running {
		st.Health.State, st.Health.Reason = HealthStopped, ""
	} else {
		st.UptimeSec = int64(time.Since(a.startedAt).Seconds())
	}
	if a.ln != nil {
		st.Listen = a.ln.Addr().String()
	}
	return st
}

// ProxyAddr 返回配置监听地址（用于系统代理指向）。
func (a *App) ProxyAddr() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.proxyAddr()
}

func (a *App) proxyAddr() string {
	if a.ln != nil {
		return localDialAddr(a.ln.Addr().String())
	}
	return localDialAddr(a.cfg.Listen)
}

// localDialAddr 将 0.0.0.0:port / :port / [::]:port 规范化为本机可拨号的回环地址，
// 避免 Windows 对通配地址拨号报 WSAEADDRNOTAVAIL 导致健康检查死循环与系统代理不可用。
func localDialAddr(addr string) string {
	host, port, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil || port == "" {
		return addr
	}
	switch host {
	case "", "0.0.0.0":
		return net.JoinHostPort("127.0.0.1", port)
	case "::":
		return net.JoinHostPort("::1", port)
	default:
		return net.JoinHostPort(host, port)
	}
}

// PACScript 根据当前启用的服务组与自定义规则生成动态 PAC 自动代理脚本。
func (a *App) PACScript() string {
	a.mu.Lock()
	rs := a.rs
	addr := a.proxyAddr()
	a.mu.Unlock()
	if rs == nil {
		return "function FindProxyForURL(url, host) { return \"DIRECT\"; }\n"
	}
	return rs.GeneratePAC(addr)
}

// RecoverStale 清理上一次异常退出（崩溃/强杀）遗留的系统代理状态。
func RecoverStale(log *slog.Logger) {
	if log == nil {
		log = slog.Default()
	}
	if addr, live := staleOwnerAlive(); live {
		log.Warn("系统状态仍由另一个实例持有，已跳过遗留清理", "代理地址", addr)
		return
	}
	if sysproxy.Active() {
		out, err := sysDisable(nil, "") // 崩溃恢复：原值与校验地址都取自状态文件
		switch {
		case err != nil:
			log.Error("清理遗留系统代理状态失败", "err", err)
		case out == sysproxy.NotHeld:
			log.Warn("遗留的系统代理已被其他程序接管，已清除记录但未改动注册表")
		case out == sysproxy.DisabledDeadProxy:
			log.Warn("系统代理状态文件已损坏（原值无法恢复），已关闭指向失效本地端口的系统代理")
		default:
			log.Info("已还原上次遗留的系统代理设置")
		}
	}
}

func addrAlive(addr string) bool {
	conn, err := net.DialTimeout("tcp", addr, 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

func staleOwnerAlive() (string, bool) {
	addr, ok := sysproxy.SavedAddr()
	if !ok || !addrAlive(addr) {
		return "", false
	}
	return addr, true
}

func equalStrings(a, b []string) bool { return slices.Equal(a, b) }

type CustomSite struct {
	Pattern string `json:"pattern"`
	MITM    bool   `json:"mitm"` // 是否同时走无 SNI 反代
}

// CustomSites 返回当前全部自定义站点：普通白名单与反代名单合并成一行一条。
func (a *App) CustomSites() []CustomSite {
	a.mu.Lock()
	defer a.mu.Unlock()
	return customSitesOf(a.cfg.Custom)
}

func customSitesOf(c config.CustomConfig) []CustomSite {
	mitm := make(map[string]bool, len(c.MITMDomains))
	for _, d := range c.MITMDomains {
		mitm[d] = true
	}
	out := make([]CustomSite, 0, len(c.Domains)+len(c.MITMDomains))
	seen := make(map[string]bool, len(c.Domains)+len(c.MITMDomains))
	for _, d := range c.Domains {
		if seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, CustomSite{Pattern: d, MITM: mitm[d]})
	}
	for _, d := range c.MITMDomains {
		if seen[d] {
			continue
		}
		seen[d] = true
		out = append(out, CustomSite{Pattern: d, MITM: true})
	}
	return out
}

// AddCustomSite 校验并添加一个自定义站点，返回规范化后的域名。
func (a *App) AddCustomSite(raw string) (string, error) {
	p, err := config.NormalizePattern(raw)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkRunningLocked(); err != nil {
		return "", err
	}
	if containsString(a.cfg.Custom.Domains, p) {
		return p, fmt.Errorf("%s 已经在自定义站点里", p)
	}
	next := a.cfg.Custom
	next.Domains = append(append([]string(nil), next.Domains...), p)
	if err := a.applyCustomLocked(next); err != nil {
		return "", err
	}
	a.log.Info("已添加自定义站点", "domain", p)
	return p, nil
}

func (a *App) RemoveCustomSite(pattern string) error {
	p := strings.ToLower(strings.TrimSpace(pattern))
	if p == "" {
		return fmt.Errorf("域名不能为空")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkRunningLocked(); err != nil {
		return err
	}
	next := config.CustomConfig{Domains: removeString(a.cfg.Custom.Domains, p), MITMDomains: removeString(a.cfg.Custom.MITMDomains, p)}
	if len(next.Domains) == len(a.cfg.Custom.Domains) && len(next.MITMDomains) == len(a.cfg.Custom.MITMDomains) {
		return fmt.Errorf("%s 不在自定义站点里", p)
	}
	if err := a.applyCustomLocked(next); err != nil {
		return err
	}
	a.log.Info("已删除自定义站点", "domain", p)
	return nil
}

func (a *App) SetCustomSiteMITM(pattern string, on bool) error {
	p := strings.ToLower(strings.TrimSpace(pattern))
	if p == "" {
		return fmt.Errorf("域名不能为空")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkRunningLocked(); err != nil {
		return err
	}
	if !containsString(a.cfg.Custom.Domains, p) && !containsString(a.cfg.Custom.MITMDomains, p) {
		return fmt.Errorf("%s 不在自定义站点里", p)
	}
	next := config.CustomConfig{Domains: append([]string(nil), a.cfg.Custom.Domains...), MITMDomains: append([]string(nil), a.cfg.Custom.MITMDomains...)}
	if on {
		if !containsString(next.Domains, p) {
			next.Domains = append(next.Domains, p)
		}
		if !containsString(next.MITMDomains, p) {
			next.MITMDomains = append(next.MITMDomains, p)
		}
	} else {
		next.MITMDomains = removeString(next.MITMDomains, p)
	}
	if err := a.applyCustomLocked(next); err != nil {
		return err
	}
	a.log.Info("自定义站点的反代设置已更新", "domain", p, "mitm", on)
	return nil
}

func (a *App) applyCustomLocked(next config.CustomConfig) error {
	rs, err := rules.Load(a.svcIDs)
	if err != nil {
		return err
	}
	patterns := append(append([]string(nil), next.Domains...), next.MITMDomains...)
	rs.AddPatterns(patterns)
	a.applyRulesLocked(rs, a.svcIDs, next, a.cfg.MITM.Domains)
	a.saveConfigLocked()
	return nil
}

func containsString(list []string, s string) bool {
	return slices.ContainsFunc(list, func(v string) bool { return strings.EqualFold(v, s) })
}

func removeString(list []string, s string) []string {
	return slices.DeleteFunc(slices.Clone(list), func(v string) bool { return strings.EqualFold(v, s) })
}

var (
	hookMu          sync.Mutex
	pauseExpireHook func(*App) error // nil 表示走内置加锁恢复路径，消除 TOCTOU
	autoResumeRetry = time.Minute
)

func currentHooks() (func(*App) error, time.Duration) {
	hookMu.Lock()
	defer hookMu.Unlock()
	return pauseExpireHook, autoResumeRetry
}

func setPauseHooks(h func(*App) error, retry time.Duration) func() {
	hookMu.Lock()
	oldH, oldR := pauseExpireHook, autoResumeRetry
	pauseExpireHook, autoResumeRetry = h, retry
	hookMu.Unlock()
	return func() {
		hookMu.Lock()
		pauseExpireHook, autoResumeRetry = oldH, oldR
		hookMu.Unlock()
	}
}

func (a *App) stopPauseTimerLocked() {
	if a.pauseTimer != nil {
		a.pauseTimer.Stop()
		a.pauseTimer = nil
	}
}

// PauseFor 暂停加速，并在 d 之后自动恢复；d <= 0 表示一直暂停到手动恢复（等同 StopAll）。
func (a *App) armAutoResumeLocked(d time.Duration) {
	a.stopPauseTimerLocked()
	a.pauseGen++
	gen := a.pauseGen
	a.pauseUntil = time.Now().Add(d)
	a.pauseTimer = time.AfterFunc(d, func() { a.autoResume(gen) })
}

func (a *App) PauseFor(d time.Duration) error {
	if d <= 0 {
		return a.StopAll()
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	var err error
	if !a.paused.active() {
		err = a.stopAllLocked()
	}
	if !a.paused.active() {
		return err
	}
	a.armAutoResumeLocked(d)
	a.log.Info("已暂停加速，将在到期后自动恢复", "after", d.String())
	return err
}

func (a *App) autoResume(gen int64) {
	hook, retry := currentHooks()
	a.mu.Lock()
	if gen != a.pauseGen || !a.paused.active() {
		a.mu.Unlock()
		return
	}
	a.pauseGen++
	nextGen := a.pauseGen
	a.pauseUntil = time.Time{}
	if hook == nil {
		err := a.resumeLocked("定时暂停到期")
		if err != nil && a.paused.active() {
			a.armAutoResumeLocked(retry)
			a.mu.Unlock()
			a.log.Warn("定时暂停到期，自动恢复未完全成功，稍后自动重试", "err", err, "retry", retry.String())
			return
		}
		a.mu.Unlock()
		a.CheckHealth()
		return
	}
	a.mu.Unlock()
	if err := hook(a); err != nil {
		a.mu.Lock()
		if a.pauseGen == nextGen && a.paused.active() {
			a.armAutoResumeLocked(retry)
		}
		a.mu.Unlock()
		a.log.Warn("定时暂停到期，自动恢复未完全成功，稍后自动重试", "err", err, "retry", retry.String())
		return
	}
	a.CheckHealth()
}

func (a *App) PauseDeadline() (time.Time, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.paused.active() || a.pauseUntil.IsZero() {
		return time.Time{}, false
	}
	return a.pauseUntil, true
}

func (a *App) Probe(ctx context.Context, host string) selfcheck.Row {
	if rows := a.ProbeAll(ctx, []string{host}); len(rows) > 0 {
		return rows[0]
	}
	return selfcheck.Row{Host: host, Verdict: selfcheck.VerdictFail}
}

// ProbeAll 用运行中的解析器（含 DNS 缓存与端点健康状态）并发体检一组域名，
// 界面自检因此不必再新建一个 Resolver，也能复用已经预热过的结果。
func (a *App) ProbeAll(ctx context.Context, hosts []string) []selfcheck.Row {
	a.mu.Lock()
	listen := ""
	if a.ln != nil {
		listen = a.ln.Addr().String()
	}
	p := &selfcheck.Prober{
		Res:          a.res,
		Listen:       listen,
		ProxyUp:      a.runningLocked(),
		MITMOn:       a.mitmCa != nil,
		MITMPatterns: append([]string(nil), a.cfg.MITMPatterns()...),
		Timeout:      20 * time.Second,
	}
	a.mu.Unlock()
	return p.Run(ctx, hosts)
}

type Health struct {
	State        string    `json:"state"` // ok / degraded / healing / paused / stopped
	Reason       string    `json:"reason,omitempty"`
	CheckedAt    time.Time `json:"checked_at,omitempty"`
	LastHeal     time.Time `json:"last_heal,omitempty"`
	HealCount    int64     `json:"heal_count"`
	RecoverCount int64     `json:"recover_count"`
	LastRecover  time.Time `json:"last_recover,omitempty"`
}

const (
	HealthOK       = "ok"
	HealthDegraded = "degraded"
	HealthHealing  = "healing"
	HealthPaused   = "paused"
	HealthStopped  = "stopped"
)

const (
	healthCheckEvery = 15 * time.Second
	networkPollEvery = 5 * time.Second
	recoverDebounce  = 3 * time.Second
	dnsResetCooldown = 2 * time.Minute
)

const (
	issueProxy       = "proxy"
	issueDNS         = "dns"
	issueSystemProxy = "system_proxy"
)

type healthIssue struct {
	kind       string
	reason     string
	healable   bool
	actionOnly bool
}

func (a *App) healthLoop(ctx context.Context) {
	a.netMu.Lock()
	a.netFingerprint = networkFingerprint()
	a.netMu.Unlock()
	a.CheckHealth()
	netTick := time.NewTicker(networkPollEvery)
	healthTick := time.NewTicker(healthCheckEvery)
	defer netTick.Stop()
	defer healthTick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-netTick.C:
			a.checkNetworkChange()
		case <-healthTick.C:
			a.CheckHealth()
		}
	}
}

func (a *App) checkNetworkChange() {
	fp := networkFingerprint()
	a.netMu.Lock()
	prev := a.netFingerprint
	a.netFingerprint = fp
	a.netMu.Unlock()
	if !shouldRecover(prev, fp) {
		return
	}
	a.log.Info("检测到网络接口变化，开始恢复", "reason", "网络接口变化")
	go func() {
		if err := a.RecoverNetwork("网络接口变化"); err != nil {
			a.log.Warn("网络变化恢复未完全成功", "err", err)
		}
	}()
}

func shouldRecover(prev, next string) bool {
	return next != "" && next != prev
}

// CheckHealth 执行一次健康检查，并在发现可自愈问题时尝试修复。
// 返回检查后的快照；并发安全。
func (a *App) CheckHealth() Health {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.checkHealthLocked()
}

func (a *App) checkHealthLocked() Health {
	now := time.Now()
	a.health.CheckedAt = now
	if !a.runningLocked() {
		a.health.State, a.health.Reason = HealthStopped, ""
		return a.health
	}
	if a.paused.active() {
		a.health.State, a.health.Reason = HealthPaused, ""
		return a.health
	}
	issues := a.healthIssuesLocked()
	var healed, reasons []string
	for _, iss := range issues {
		if !iss.healable {
			reasons = append(reasons, iss.reason)
			continue
		}
		if err := a.healIssueLocked(iss); err != nil {
			reasons = append(reasons, iss.reason+"（自愈失败: "+err.Error()+"）")
			continue
		}
		healed = append(healed, iss.kind)
		if iss.actionOnly {
			reasons = append(reasons, iss.reason)
		}
	}
	if len(healed) > 0 {
		a.health.LastHeal = now
		a.health.HealCount += int64(len(healed))
		a.log.Info("健康自愈完成", "actions", healed)
	}
	if len(reasons) > 0 {
		a.health.State, a.health.Reason = HealthDegraded, strings.Join(reasons, "；")
		return a.health
	}
	a.health.State, a.health.Reason = HealthOK, ""
	return a.health
}

func (a *App) healthIssuesLocked() []healthIssue {
	var out []healthIssue
	if !addrAlive(a.proxyAddr()) {
		out = append(out, healthIssue{kind: issueProxy, reason: "本地代理监听无响应", healable: true})
	}
	if dnsAllFailed(a.res.Health()) {
		out = append(out, healthIssue{kind: issueDNS, reason: "所有 DoH 端点均失败", healable: time.Since(a.lastDNSReset) >= dnsResetCooldown, actionOnly: true})
	}
	if a.sysOn && !a.sysProxyHeld() {
		out = append(out, healthIssue{kind: issueSystemProxy, reason: "系统代理" + proxyLossNote(sysLive()), healable: false})
	}
	return out
}

func (a *App) healIssueLocked(iss healthIssue) error {
	switch iss.kind {
	case issueProxy:
		return a.restartProxyLocked()
	case issueDNS:
		a.lastDNSReset = time.Now()
		a.res.Reset()
		a.px.ResetNetwork()
		if a.warm && a.loopCtx != nil {
			go a.px.Warm(a.loopCtx, a.warmHosts(), 4)
		}
		a.log.Info("已重置 DNS 缓存与端点顺序，准备重新解析")
	}
	return nil
}

func (a *App) restartProxyLocked() error {
	if a.stopped {
		return nil
	}
	oldListen := a.cfg.Listen
	if a.ln != nil {
		oldListen = a.ln.Addr().String()
	}
	oldAddr := a.proxyAddr()
	if a.srv != nil {
		_ = a.srv.Close()
	}
	ln, err := a.listenProxyLocked(oldListen)
	if err != nil {
		return fmt.Errorf("重新监听 %s 失败: %w", oldListen, err)
	}
	a.serveProxyLocked(ln)
	newAddr := localDialAddr(ln.Addr().String())
	if newAddr != oldAddr {
		a.log.Warn("代理监听已重新绑定", "旧", oldAddr, "新", newAddr)
	}
	if a.sysOn {
		if changed, rerr := sysRetarget(newAddr); rerr != nil {
			a.log.Warn("系统代理换口失败（系统设置可能仍指向旧端口）", "err", rerr)
		} else {
			a.sysAddr = newAddr
			if changed {
				a.log.Info("系统代理已跟随代理端口更新", "addr", newAddr)
			}
		}
	}
	return nil
}

func (a *App) listenProxyLocked(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err == nil {
		return ln, nil
	}
	fallback, ferr := net.Listen("tcp", freeLoopbackAddr(a.cfg.Listen))
	if ferr != nil {
		return nil, err
	}
	a.log.Warn("代理端口被占用，已改用空闲端口", "配置", addr, "实际", fallback.Addr().String())
	return fallback, nil
}

func (a *App) serveProxyLocked(ln net.Listener) {
	srv := &http.Server{Handler: a.px, ReadHeaderTimeout: 15 * time.Second}
	mixed := a.px.WrapListener(ln)
	a.ln, a.srv = ln, srv
	go func() {
		if err := srv.Serve(mixed); err != nil && !errors.Is(err, http.ErrServerClosed) {
			a.log.Error("代理服务异常退出", "err", err)
		}
	}()
}

func (a *App) RecoverNetwork(reason string) error {
	a.recoverMu.Lock()
	defer a.recoverMu.Unlock()
	a.mu.Lock()
	if !a.runningLocked() || time.Since(a.lastRecover) < recoverDebounce {
		a.mu.Unlock()
		return nil
	}
	now := time.Now()
	a.lastRecover = now
	a.health.State, a.health.Reason, a.health.LastRecover = HealthHealing, reason, now
	a.health.RecoverCount++
	warm, loopCtx, warmHosts := a.warm, a.loopCtx, a.warmHosts()
	a.mu.Unlock()
	a.res.Reset()
	a.px.ResetNetwork()
	var errs []error
	a.mu.Lock()
	if a.sysOn {
		heldAddr := a.sysHeldAddrLocked()
		targetAddr := a.proxyAddr()
		if held, err := sysHeld(heldAddr); err != nil {
			a.log.Debug("网络恢复：读取系统代理状态失败", "err", err)
		} else if !held {
			a.log.Warn("网络恢复：系统代理已被其他程序接管，保持不覆盖")
		} else if changed, rerr := sysRetarget(targetAddr); rerr != nil {
			errs = append(errs, fmt.Errorf("更新系统代理地址: %w", rerr))
		} else {
			a.sysAddr = targetAddr
			if changed {
				a.log.Info("网络恢复：系统代理地址已更新", "addr", targetAddr)
			}
		}
	}
	a.lastRecover = time.Now()
	a.mu.Unlock()
	if warm && loopCtx != nil {
		go a.px.Warm(loopCtx, warmHosts, 4)
	}
	a.log.Info("网络恢复完成", "reason", reason)
	a.CheckHealth()
	return errors.Join(errs...)
}

func dnsAllFailed(hs []resolver.Health) bool {
	if len(hs) == 0 {
		return false
	}
	for _, h := range hs {
		if h.LastError == "" {
			return false
		}
	}
	return true
}

type ifaceSnapshot struct {
	Name  string
	Flags net.Flags
	MTU   int
	Addrs []string
}

func networkFingerprint() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	snaps := make([]ifaceSnapshot, 0, len(ifaces))
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		ips := make([]string, 0, len(addrs))
		for _, addr := range addrs {
			ip, _, err := net.ParseCIDR(addr.String())
			if err != nil {
				ips = append(ips, addr.String())
				continue
			}
			if ip.IsLoopback() {
				continue
			}
			ips = append(ips, ip.String())
		}
		if len(ips) == 0 {
			continue
		}
		sort.Strings(ips)
		snaps = append(snaps, ifaceSnapshot{Name: iface.Name, Flags: iface.Flags, MTU: iface.MTU, Addrs: ips})
	}
	if len(snaps) == 0 {
		return ""
	}
	return fingerprintSnapshots(snaps)
}

func fingerprintSnapshots(snaps []ifaceSnapshot) string {
	out := append([]ifaceSnapshot(nil), snaps...)
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	var b strings.Builder
	for _, s := range out {
		fmt.Fprintf(&b, "%s|%d|%d|%s\n", s.Name, s.Flags, s.MTU, strings.Join(s.Addrs, ","))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:8])
}
