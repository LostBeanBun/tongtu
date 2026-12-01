// Package config 负责 tongtu 配置文件的加载、默认值与持久化。
package config

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// CurrentVersion 是配置文件版本：低于该版本的配置会先备份，再在**保留用户设置**的
// 前提下升级到新版本（见 Load 与 migrate）。
//
// v5：移除 hosts 模式（hosts / hosts_refresh_minutes）。0.12 起只保留
// 「系统代理 + 可选无 SNI 反代」这条免管理员链路，migrate 只丢这两个键，
// mitm 一节原样保留（语义未变，yaml 也会忽略它不认识的旧键）。
const CurrentVersion = 5

// LogFileOff 是 log.file 的特殊值：不写日志文件，只在控制台与窗口里输出。
// 留空表示用默认值（%APPDATA%\tongtu\tongtu.log）。
const LogFileOff = "off"

// DNSConfig 控制 DoH 解析行为。
type DNSConfig struct {
	Endpoints   []string `yaml:"endpoints"`
	TimeoutSec  int      `yaml:"timeout_sec"`
	CacheMinSec int      `yaml:"cache_min_sec"`
	CacheMaxSec int      `yaml:"cache_max_sec"`
	// RemoteHosts 是远程优选 IP 列表（hosts 格式）来源，作为 DoH 之外的候选。
	// 用于对抗 DNS 污染：社区实测可用的 IP 往往优于被污染/绕远的 DoH 结果。
	RemoteHosts []string `yaml:"remote_hosts"`
	// StaticHosts 是静态优选 IP（host -> IP 列表），优先级最高。用于远程列表
	// 覆盖不到、或 DoH 稳定返回不可用 IP 的域名（如 gist.github.com）。
	StaticHosts map[string][]string `yaml:"static_hosts"`
}

// MITMConfig 控制「无 SNI 反代」（本地解密 + 出站剥离 SNI）行为。
type MITMConfig struct {
	Enabled  bool     `yaml:"enabled"`   // 是否启用无 SNI 反代
	AutoCert bool     `yaml:"auto_cert"` // 首次启动时提示安装本地根证书
	Domains  []string `yaml:"domains"`   // 需要反代的域名（支持 "*.example.com" 通配）
}

// LogConfig 控制日志输出。
type LogConfig struct {
	Level string `yaml:"level"` // debug / info / warn / error
	// File 是日志文件名或路径：留空用默认值 tongtu.log（落在数据目录，自动轮转）；
	// 设为 off 表示不写文件，只在控制台与窗口里输出。
	File string `yaml:"file"`
}

// CustomConfig 是用户自己加的站点规则（「能加速自己的站点」）。
//
// 为什么单独一节而不是让用户去改 services：内置服务组是按 id 加载、会随版本更新的；
// 自定义站点属于用户自己的东西，放这里既不会被默认值合并动到，也不会被服务组菜单的
// 勾选逻辑覆盖。改完保存即生效（见 watchConfig），不需要重启。
type CustomConfig struct {
	// Domains 追加到代理白名单：写 my.site.com（含裸域）或 *.my.site.com。
	Domains []string `yaml:"domains"`
	// MITMDomains 追加到「无 SNI 反代」名单：只给确实被 SNI 阻断的域名加。
	// 这些域名同时会进入白名单——否则反代根本没有流量经过。
	MITMDomains []string `yaml:"mitm_domains"`
}

// Config 是 tongtu 的完整配置。
type Config struct {
	Version     int          `yaml:"version"`      // 配置文件版本
	Listen      string       `yaml:"listen"`       // 本地代理监听地址
	Control     string       `yaml:"control"`      // 控制 API 监听地址（仅回环）
	SystemProxy bool         `yaml:"system_proxy"` // 启动时接管系统代理
	Services    []string     `yaml:"services"`     // 启用的服务组 id
	DNS         DNSConfig    `yaml:"dns"`
	MITM        MITMConfig   `yaml:"mitm"`
	Custom      CustomConfig `yaml:"custom"`
	Log         LogConfig    `yaml:"log"`

	// UpgradedFrom 记录本次加载触发配置升级前的旧版本号（0 表示未升级）。
	UpgradedFrom int `yaml:"-"`
}

// Default 返回内置默认配置。
//
// 默认只开「系统代理模式」——它不需要管理员权限、不需要安装根证书，装好就能用；
// 无 SNI 反代（要先装本地根证书）属于「需要用户额外准备」的接管方式，
// 默认关闭，由用户在托盘 / 窗口里按需打开。
func Default() *Config {
	return &Config{
		Version:     CurrentVersion,
		Listen:      "127.0.0.1:19180",
		Control:     "127.0.0.1:19181",
		SystemProxy: true,
		Services:    []string{"steam", "github"},
		DNS: DNSConfig{
			// 境内可达的端点在前（1.1.1.1/8.8.8.8 在境内常被拒连，仅作后备）；
			// 223.5.5.5 的 DoH 路径是 /resolve（旧版误用 /dns-query 导致 400）。
			Endpoints: []string{
				"https://doh.pub/dns-query",
				"https://223.5.5.5/resolve",
				"https://dns.alidns.com/resolve",
				"https://1.1.1.1/dns-query",
				"https://8.8.8.8/dns-query",
			},
			TimeoutSec:  5,
			CacheMinSec: 60,
			CacheMaxSec: 600,
			// GitHub520：社区维护的 GitHub 优选 IP（raw.hellogithub.com 境内可达）。
			RemoteHosts: []string{
				"https://raw.hellogithub.com/hosts",
			},
			// 下列域名的 SNI 被封锁，或 DoH 会稳定返回不可用/被污染的 IP；
			// 静态给出实测可用候选，作为 DoH 全部失败/被污染时的兜底。
			StaticHosts: map[string][]string{
				"gist.github.com":    {"140.82.112.3", "140.82.113.3", "140.82.114.3"},
				"steamcommunity.com": {"104.89.103.51", "184.30.89.225"},
				"github.com":         {"140.82.112.3", "140.82.113.3", "140.82.114.3"},
				// www/help 的干净 DoH 答案实测落在不可达机房（TCP:443 全超时），
				// 不带兜底就是「反代竞速全部失败 → 15 秒后 502」，与主域同机房 IP 实测可用。
				"www.steamcommunity.com":  {"104.89.103.51", "184.30.89.225"},
				"help.steamcommunity.com": {"104.89.103.51", "184.30.89.225"},
			},
		},
		MITM: MITMConfig{
			// 默认关闭：反代要先安装本地根证书，属于用户显式选择才开启的能力。
			// 名单仍然预置好，用户打开「无 SNI 反代」后立刻可用。
			Enabled:  false,
			AutoCert: true,
			// 只列实测「真 SNI 被阻断、剥离 SNI 后按 Host 头仍能正常响应」的域名。
			//
			// 两条必须同时成立：store.steampowered.com 直连实测超时（或只收到十几 KB 就断流），
			// 反代后 200；avatars.steamstatic.com 直连 RST，反代后正常。
			// 而 login.steampowered.com 剥离 SNI 后握手直接失败，因此**不能**图省事写
			// *.steampowered.com——那会把登录页一起拖下水。
			Domains: []string{
				"*.steamcommunity.com",
				"store.steampowered.com",
				"avatars.steamstatic.com",
				"raw.githubusercontent.com",
				"gist.github.com",
				"github.com",
			},
		},
		Log: LogConfig{Level: "info", File: "tongtu.log"},
	}
}

// Dir 返回配置与状态文件目录：
//   - Windows: %APPDATA%\tongtu
//   - macOS:   ~/Library/Application Support/tongtu
//   - Linux:   $XDG_CONFIG_HOME/tongtu 或 ~/.config/tongtu
func Dir() string {
	if base := os.Getenv("APPDATA"); base != "" {
		return filepath.Join(base, "tongtu")
	}
	if base, err := os.UserConfigDir(); err == nil && base != "" {
		return filepath.Join(base, "tongtu")
	}
	return filepath.Join(".", "tongtu")
}

// DefaultPath 返回默认配置文件路径。
func DefaultPath() string {
	return filepath.Join(Dir(), "config.yaml")
}

// EnsureDir 创建配置目录。
func EnsureDir() error {
	return os.MkdirAll(Dir(), 0o755)
}

// Load 加载配置。path 为空时使用默认路径；文件不存在时写入并返回默认配置。
func Load(path string) (*Config, error) {
	if path == "" {
		path = DefaultPath()
	}
	cfg := Default()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			if e := EnsureDir(); e == nil {
				_ = Save(path, cfg)
			}
			return cfg, nil
		}
		return nil, err
	}
	// 先解析到零值结构体判断版本（默认值自带 CurrentVersion，直接覆盖会漏判旧文件）
	fileCfg := &Config{}
	if err := yaml.Unmarshal(data, fileCfg); err != nil {
		return nil, fmt.Errorf("解析配置 %s 失败: %w", path, err)
	}
	if fileCfg.Version < CurrentVersion {
		// 旧版配置升级：先备份原文件，然后**保留用户设置**地升级。
		//
		// 为什么不再「按新默认值重建」：那会把用户自己的端口、服务组、自定义站点、
		// 日志设置一并丢掉，只留下一个 .bak 让用户自己去翻。正确做法是
		// 「新默认值打底、旧文件覆盖」——文件里写过的字段（包括用户手改过的）优先，
		// 只有缺失的字段才取新默认值；语义确实变了的字段由 migrate 逐版本修正。
		from := fileCfg.Version
		bak := fmt.Sprintf("%s.v%d.bak", path, from)
		_ = os.WriteFile(bak, data, 0o644)
		cfg = Default()
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("解析配置 %s 失败: %w", path, err)
		}
		migrate(cfg, from)
		cfg.Version = CurrentVersion
		cfg.UpgradedFrom = from
		if e := EnsureDir(); e == nil {
			_ = Save(path, cfg)
		}
	} else if fileCfg.Version > CurrentVersion {
		// 用旧程序打开新配置：宁可明确拒绝，也不要按旧结构读一遍再写回去，
		// 那会悄悄丢掉新版本才有的字段。
		return nil, fmt.Errorf("配置 %s 的版本 %d 高于当前程序支持的 %d，请升级通途后再运行",
			path, fileCfg.Version, CurrentVersion)
	} else {
		// 当前版本：文件值覆盖默认值（保持缺失字段使用默认）
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("解析配置 %s 失败: %w", path, err)
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("配置 %s 无效: %w", path, err)
	}
	return cfg, nil
}

// migrate 把旧版配置里语义已经变化的值修正到当前语义。
//
// 只做「定点修正」，不重置整份配置：用户的端口、服务组、自定义站点、日志设置
// 都是他们自己的选择，升级没有理由替他们改掉。以后每次抬 CurrentVersion，
// 都在这里补一段对应的修正逻辑，并在 config_test.go 里留下升级用例。
func migrate(cfg *Config, from int) {
	if from < 5 {
		// v5 移除 hosts 模式：配置结构体里已没有 hosts / hosts_refresh_minutes，
		// yaml 解析时这两个键被自然忽略（不会带进新配置）。这里只留说明，
		// 真正生效的是「字段没了」——旧文件会在首次 Save 时被重写成不含它们的形态。
	}
	if from < 4 {
		// v4 之前 223.5.5.5 的 DoH 路径写成了 /dns-query（阿里返回 400），
		// 修正成 /resolve；只动这一个已知错误值，用户自己加的端点原样保留。
		for i, ep := range cfg.DNS.Endpoints {
			if strings.EqualFold(strings.TrimSpace(ep), "https://223.5.5.5/dns-query") {
				cfg.DNS.Endpoints[i] = "https://223.5.5.5/resolve"
			}
		}
	}
}

// Save 将配置写入 path。
//
// 先写同目录临时文件再改名：写一半被强杀 / 蓝屏时，磁盘上不会留下半截 YAML
// （配置损坏意味着下次启动直接失败，代价比多一次 rename 大得多）。
func Save(path string, cfg *Config) error {
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

// Validate 校验并补全配置中的零值。
func (c *Config) Validate() error {
	if c.Listen == "" {
		return fmt.Errorf("listen 不能为空")
	}
	if c.Control == "" {
		return fmt.Errorf("control 不能为空")
	}
	if len(c.Services) == 0 {
		return fmt.Errorf("services 不能为空")
	}
	if len(c.DNS.Endpoints) == 0 {
		return fmt.Errorf("dns.endpoints 不能为空")
	}
	if len(c.DNS.RemoteHosts) == 0 {
		c.DNS.RemoteHosts = Default().DNS.RemoteHosts
	}
	if len(c.DNS.StaticHosts) == 0 {
		c.DNS.StaticHosts = Default().DNS.StaticHosts
	} else {
		// 合并新增的内置默认项，保留用户已有配置
		for h, ips := range Default().DNS.StaticHosts {
			if _, ok := c.DNS.StaticHosts[h]; !ok {
				c.DNS.StaticHosts[h] = ips
			}
		}
	}
	if c.DNS.TimeoutSec <= 0 {
		c.DNS.TimeoutSec = 5
	}
	if c.DNS.CacheMinSec <= 0 {
		c.DNS.CacheMinSec = 60
	}
	if c.DNS.CacheMaxSec <= c.DNS.CacheMinSec {
		c.DNS.CacheMaxSec = c.DNS.CacheMinSec * 10
	}
	if strings.TrimSpace(c.Log.File) == "" {
		// 日志默认落盘：出问题时要能翻到「刚才发生了什么」，而不是关了窗口就没了。
		c.Log.File = Default().Log.File
	}
	if len(c.MITM.Domains) == 0 {
		c.MITM.Domains = Default().MITM.Domains
	} else {
		// 合并新增的内置默认反代域名，保留用户已有配置
		have := make(map[string]bool, len(c.MITM.Domains))
		for _, d := range c.MITM.Domains {
			have[d] = true
		}
		for _, d := range Default().MITM.Domains {
			if !have[d] {
				c.MITM.Domains = append(c.MITM.Domains, d)
			}
		}
	}
	// 自定义站点：规范化并检查写法。写错时直接报错比「静默不生效」好得多。
	domains, err := normalizePatterns("custom.domains", c.Custom.Domains)
	if err != nil {
		return err
	}
	mitmDomains, err := normalizePatterns("custom.mitm_domains", c.Custom.MITMDomains)
	if err != nil {
		return err
	}
	c.Custom.Domains, c.Custom.MITMDomains = domains, mitmDomains
	return nil
}

// ProxyPatterns 返回要追加到代理白名单的自定义域名：
// custom.domains 加上 custom.mitm_domains（反代域名也必须先进白名单，否则流量根本不会经过本地代理）。
func (c *Config) ProxyPatterns() []string {
	out := make([]string, 0, len(c.Custom.Domains)+len(c.Custom.MITMDomains))
	out = append(out, c.Custom.Domains...)
	out = append(out, c.Custom.MITMDomains...)
	return dedupePatterns(out)
}

// MITMPatterns 返回实际生效的反代域名：内置/配置里的 mitm.domains + 自定义 mitm_domains。
func (c *Config) MITMPatterns() []string {
	out := make([]string, 0, len(c.MITM.Domains)+len(c.Custom.MITMDomains))
	out = append(out, c.MITM.Domains...)
	out = append(out, c.Custom.MITMDomains...)
	return dedupePatterns(out)
}

// NormalizePattern 规范化用户输入的一个域名，供界面「添加自定义站点」使用。
//
// 比配置文件宽松一点：允许直接粘贴浏览器地址（https://example.com/path），
// 自动去掉协议、路径、查询串与端口。从地址栏复制是最自然的操作，让用户自己
// 手工删掉这些部分只会带来「为什么加不进去」的困惑；而存进配置的仍然是干净的
// 主机名，后续匹配逻辑不必再考虑这些形态。
func NormalizePattern(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", fmt.Errorf("请输入域名，例如 my.site.com")
	}
	if i := strings.Index(p, "://"); i >= 0 {
		p = p[i+3:]
	}
	if i := strings.IndexAny(p, "/?#"); i >= 0 {
		p = p[:i]
	}
	// 带端口的写法（example.com:8443）只保留主机名：代理按域名分流，端口不参与匹配。
	if host, _, err := net.SplitHostPort(p); err == nil {
		p = host
	}
	p = strings.TrimSuffix(p, ".")
	out, err := normalizePatterns("自定义站点", []string{p})
	if err != nil {
		return "", err
	}
	if len(out) == 0 {
		return "", fmt.Errorf("请输入域名，例如 my.site.com")
	}
	return out[0], nil
}

// normalizePatterns 去空白、转小写、去重，并拒绝明显不是域名的写法。
//
// 之所以要在加载时就报错：自定义规则最常见的失败不是「没匹配上」，而是写成了
// https://example.com/ 或 example.com:8443 —— 存进去以后永远匹配不到，用户只会觉得
// 「这个功能没用」。宁可让配置加载失败并说清楚原因。
func normalizePatterns(section string, in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		switch {
		case strings.Contains(p, "://"):
			return nil, fmt.Errorf("%s 里的 %q 带了协议头：只写主机名，例如 my.site.com", section, raw)
		case strings.ContainsAny(p, `/\ :?`):
			return nil, fmt.Errorf("%s 里的 %q 不是主机名：不要带端口、路径或空格", section, raw)
		case strings.Contains(p, "*") && !strings.HasPrefix(p, "*."):
			return nil, fmt.Errorf("%s 里的 %q 通配写法不对：只支持 *.example.com 这种前缀通配", section, raw)
		case strings.HasPrefix(p, "*.") && len(p) <= 2:
			return nil, fmt.Errorf("%s 里的 %q 少了域名", section, raw)
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out, nil
}

// dedupePatterns 去重并保持顺序（大小写不敏感）。
func dedupePatterns(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

// DNSTimeout 返回单次 DoH 查询超时。
func (c *Config) DNSTimeout() time.Duration {
	return time.Duration(c.DNS.TimeoutSec) * time.Second
}

// LogFilePath 返回日志文件的完整路径；未启用文件日志（log.file: off）时返回空串。
// 只写文件名时落在数据目录（%APPDATA%\tongtu）下——界面上的「日志」按钮要用这个路径。
func (c *Config) LogFilePath() string {
	f := strings.TrimSpace(c.Log.File)
	if f == "" || strings.EqualFold(f, LogFileOff) || strings.EqualFold(f, "none") || f == "-" {
		return ""
	}
	if strings.ContainsAny(f, `/\`) {
		return f
	}
	return filepath.Join(Dir(), f)
}
