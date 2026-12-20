// Package config 负责 tongtu 配置文件的加载、默认值与持久化。
package config

import (
	"fmt"
	"gopkg.in/yaml.v3"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// CurrentVersion 是配置文件版本：低于该版本的配置会先备份，再在**保留用户设置**的
const CurrentVersion = 5

// LogFileOff 是 log.file 的特殊值：不写日志文件，只在控制台与窗口里输出。
// 留空表示用默认值（%APPDATA%\tongtu\tongtu.log）。
const LogFileOff = "off"

// DNSConfig 控制 DoH 解析行为。
type DNSConfig struct {
	Endpoints   []string            `yaml:"endpoints"`
	TimeoutSec  int                 `yaml:"timeout_sec"`
	CacheMinSec int                 `yaml:"cache_min_sec"`
	CacheMaxSec int                 `yaml:"cache_max_sec"`
	RemoteHosts []string            `yaml:"remote_hosts"`
	StaticHosts map[string][]string `yaml:"static_hosts"`
}

// MITMConfig 控制「无 SNI 反代」（本地解密 + 出站剥离 SNI）行为。
type MITMConfig struct {
	Enabled  bool     `yaml:"enabled"`   // 是否启用无 SNI 反代
	AutoCert bool     `yaml:"auto_cert"` // 首次启动时提示安装本地根证书
	Domains  []string `yaml:"domains"`   // 需要反代的域名（支持 "*.example.com" 通配）
}

// FragmentConfig 控制「TLS ClientHello 分片」（无需安装根证书即可绕过部分 SNI 阻断）。
type FragmentConfig struct {
	Enabled    bool     `yaml:"enabled"`     // 是否启用 TLS ClientHello 分片
	Size       int      `yaml:"size"`        // 单片最大字节数（默认 16，范围 1-512）
	IntervalMs int      `yaml:"interval_ms"` // 分片间微间隔（毫秒，默认 2，0 表示连续发送）
	Domains    []string `yaml:"domains"`     // 启用分片的域名（支持 "*.example.com"；为空时作用于全部白名单域名）
}

// LogConfig 控制日志输出。
type LogConfig struct {
	Level string `yaml:"level"` // debug / info / warn / error
	File  string `yaml:"file"`
}

// CustomConfig 是用户自己加的站点规则（「能加速自己的站点」）。
type CustomConfig struct {
	Domains     []string `yaml:"domains"`
	MITMDomains []string `yaml:"mitm_domains"`
}

// Config 是 tongtu 的完整配置。
type Config struct {
	Version      int            `yaml:"version"`      // 配置文件版本
	Listen       string         `yaml:"listen"`       // 本地代理监听地址
	Control      string         `yaml:"control"`      // 控制 API 监听地址（仅回环）
	SystemProxy  bool           `yaml:"system_proxy"` // 启动时接管系统代理
	Services     []string       `yaml:"services"`     // 启用的服务组 id
	DNS          DNSConfig      `yaml:"dns"`
	MITM         MITMConfig     `yaml:"mitm"`
	Fragment     FragmentConfig `yaml:"fragment"`
	Custom       CustomConfig   `yaml:"custom"`
	Log          LogConfig      `yaml:"log"`
	UpgradedFrom int            `yaml:"-"`
}

// Default 返回内置默认配置。
func Default() *Config {
	return &Config{
		Version:     CurrentVersion,
		Listen:      "127.0.0.1:19180",
		Control:     "127.0.0.1:19181",
		SystemProxy: true,
		Services:    []string{"steam", "github"},
		DNS: DNSConfig{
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
			RemoteHosts: []string{
				"https://raw.hellogithub.com/hosts",
			},
			StaticHosts: map[string][]string{
				"gist.github.com":         {"140.82.112.3", "140.82.113.3", "140.82.114.3"},
				"steamcommunity.com":      {"104.89.103.51", "184.30.89.225"},
				"github.com":              {"140.82.112.3", "140.82.113.3", "140.82.114.3"},
				"www.steamcommunity.com":  {"104.89.103.51", "184.30.89.225"},
				"help.steamcommunity.com": {"104.89.103.51", "184.30.89.225"},
			},
		},
		MITM: MITMConfig{
			Enabled:  false,
			AutoCert: true,
			Domains: []string{
				"*.steamcommunity.com",
				"store.steampowered.com",
				"avatars.steamstatic.com",
				"raw.githubusercontent.com",
				"gist.github.com",
				"github.com",
			},
		},
		Fragment: FragmentConfig{
			Enabled:    false,
			Size:       16,
			IntervalMs: 2,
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

// LoadReadOnly 只读加载配置文件：不自动创建缺失文件、不改写磁盘、不静默修补零值，
// 专供「tongtu config check」与热重载检测使用。
func LoadReadOnly(path string) (*Config, error) {
	if path == "" {
		path = DefaultPath()
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	fileCfg := &Config{}
	if err := yaml.Unmarshal(data, fileCfg); err != nil {
		return nil, fmt.Errorf("解析配置 %s 失败: %w", path, err)
	}
	if fileCfg.Version > CurrentVersion {
		return nil, fmt.Errorf("配置 %s 的版本 %d 高于当前程序支持的 %d，请升级通途后再运行",
			path, fileCfg.Version, CurrentVersion)
	}
	cfg := Default()
	if err := yaml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("解析配置 %s 失败: %w", path, err)
	}
	if fileCfg.Version < CurrentVersion {
		migrate(cfg, fileCfg.Version)
		cfg.Version = CurrentVersion
		cfg.UpgradedFrom = fileCfg.Version
	}
	return cfg, nil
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
			_ = Save(path, cfg)
			return cfg, nil
		}
		return nil, err
	}
	fileCfg := &Config{}
	if err := yaml.Unmarshal(data, fileCfg); err != nil {
		return nil, fmt.Errorf("解析配置 %s 失败: %w", path, err)
	}
	upgraded := false
	var from int
	if fileCfg.Version < CurrentVersion {
		from = fileCfg.Version
		cfg = Default()
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("解析配置 %s 失败: %w", path, err)
		}
		migrate(cfg, from)
		cfg.Version = CurrentVersion
		cfg.UpgradedFrom = from
		upgraded = true
	} else if fileCfg.Version > CurrentVersion {
		return nil, fmt.Errorf("配置 %s 的版本 %d 高于当前程序支持的 %d，请升级通途后再运行",
			path, fileCfg.Version, CurrentVersion)
	} else {
		if err := yaml.Unmarshal(data, cfg); err != nil {
			return nil, fmt.Errorf("解析配置 %s 失败: %w", path, err)
		}
	}
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("配置 %s 无效: %w", path, err)
	}
	if upgraded {
		bak := fmt.Sprintf("%s.v%d.bak", path, from)
		_ = os.WriteFile(bak, data, 0o644)
		_ = Save(path, cfg)
	}
	return cfg, nil
}

func migrate(cfg *Config, from int) {
	if from < 4 {
		for i, ep := range cfg.DNS.Endpoints {
			if strings.EqualFold(strings.TrimSpace(ep), "https://223.5.5.5/dns-query") {
				cfg.DNS.Endpoints[i] = "https://223.5.5.5/resolve"
			}
		}
	}
}

// Save 将配置写入 path。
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
	if p := addrProblem("control", c.Control, true); p != "" {
		return fmt.Errorf("%s", p)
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
		c.Log.File = Default().Log.File
	}
	if len(c.MITM.Domains) == 0 {
		c.MITM.Domains = Default().MITM.Domains
	} else {
		have := make(map[string]bool, len(c.MITM.Domains))
		for _, d := range c.MITM.Domains {
			have[strings.ToLower(strings.TrimSpace(d))] = true
		}
		for _, d := range Default().MITM.Domains {
			if !have[strings.ToLower(d)] {
				c.MITM.Domains = append(c.MITM.Domains, d)
			}
		}
	}
	mitmCfgDomains, err := normalizePatterns("mitm.domains", c.MITM.Domains)
	if err != nil {
		return err
	}
	c.MITM.Domains = mitmCfgDomains
	if c.Fragment.Size <= 0 {
		c.Fragment.Size = Default().Fragment.Size
	} else if c.Fragment.Size > 512 {
		c.Fragment.Size = 512
	}
	if c.Fragment.IntervalMs < 0 {
		c.Fragment.IntervalMs = 0
	} else if c.Fragment.IntervalMs > 500 {
		c.Fragment.IntervalMs = 500
	}
	fragDomains, err := normalizePatterns("fragment.domains", c.Fragment.Domains)
	if err != nil {
		return err
	}
	c.Fragment.Domains = fragDomains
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

// Check 在 Validate 之后做更严格的自检，返回面向用户的问题列表（空表示通过）。
// knownServices 是调用方提供的内置服务组 id，避免 config 反向依赖 rules 包。
// 与 Validate 不同，Check 不修改配置，只报告问题。
func (c *Config) Check(knownServices []string) []string {
	var problems []string
	add := func(format string, args ...any) {
		problems = append(problems, fmt.Sprintf(format, args...))
	}

	if p := addrProblem("listen", c.Listen, false); p != "" {
		add("%s", p)
	}
	if p := addrProblem("control", c.Control, true); p != "" {
		add("%s", p)
	}

	known := make(map[string]bool, len(knownServices))
	for _, id := range knownServices {
		known[id] = true
	}
	if len(c.Services) == 0 {
		add("services 不能为空（至少启用一个服务组）")
	}
	seen := make(map[string]bool, len(c.Services))
	for _, id := range c.Services {
		key := strings.ToLower(strings.TrimSpace(id))
		if !known[key] {
			add("services 里的 %q 不是内置服务组（可用: %s）", id, strings.Join(knownServices, ", "))
			continue
		}
		if seen[key] {
			add("services 里的 %q 重复了", id)
		}
		seen[key] = true
	}

	for i, raw := range c.DNS.Endpoints {
		u, err := url.Parse(strings.TrimSpace(raw))
		switch {
		case err != nil || u.Scheme == "" || u.Host == "":
			add("dns.endpoints[%d] %q 不是完整的 URL（例如 https://doh.pub/dns-query）", i, raw)
		case u.Scheme != "https" && u.Scheme != "http":
			add("dns.endpoints[%d] %q 的协议应为 https（或本机 http）", i, raw)
		case u.RawQuery != "" || u.Fragment != "":
			add("dns.endpoints[%d] %q 不能带查询串或片段（通途会自己拼接 ?name=...）", i, raw)
		}
	}
	if c.DNS.TimeoutSec <= 0 {
		add("dns.timeout_sec 必须大于 0")
	}
	if c.DNS.CacheMinSec <= 0 {
		add("dns.cache_min_sec 必须大于 0")
	}
	if c.DNS.CacheMaxSec < c.DNS.CacheMinSec {
		add("dns.cache_max_sec 不能小于 dns.cache_min_sec")
	}

	switch strings.ToLower(strings.TrimSpace(c.Log.Level)) {
	case "debug", "info", "warn", "warning", "error":
	default:
		add("log.level %q 无效（可用: debug / info / warn / error）", c.Log.Level)
	}

	for host, ips := range c.DNS.StaticHosts {
		if strings.TrimSpace(host) == "" {
			add("dns.static_hosts 里有空主机名")
		}
		for _, raw := range ips {
			ip := net.ParseIP(strings.TrimSpace(raw))
			if ip == nil || ip.To4() == nil {
				add("dns.static_hosts[%s] 里的 %q 不是 IPv4 地址", host, raw)
			}
		}
	}

	if _, err := normalizePatterns("mitm.domains", c.MITM.Domains); err != nil {
		add("%v", err)
	}
	if c.Fragment.Size < 0 || c.Fragment.Size > 512 {
		add("fragment.size 应在 1-512 之间（当前 %d）", c.Fragment.Size)
	}
	if c.Fragment.IntervalMs < 0 || c.Fragment.IntervalMs > 500 {
		add("fragment.interval_ms 应在 0-500 之间（当前 %d）", c.Fragment.IntervalMs)
	}
	if _, err := normalizePatterns("fragment.domains", c.Fragment.Domains); err != nil {
		add("%v", err)
	}
	if _, err := normalizePatterns("custom.domains", c.Custom.Domains); err != nil {
		add("%v", err)
	}
	if _, err := normalizePatterns("custom.mitm_domains", c.Custom.MITMDomains); err != nil {
		add("%v", err)
	}
	return problems
}

// ListenWarning 在 listen 不只对本机开放时给出安全提醒；仅回环地址返回空串。
// 本地代理没有认证，监听在 0.0.0.0 / 局域网地址（包括省略主机名的 ":19180"）等于
// 把本机网络出口和反代站点共享给同一网络的所有设备。
func (c *Config) ListenWarning() string {
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil || isLoopbackHost(host) {
		return "" // 格式问题由 Check 报告
	}
	return fmt.Sprintf("listen %s 暴露到本机之外：本地代理没有认证，同一网络的其他设备可能借此上网或访问反代站点（仅本机使用请改为 127.0.0.1 开头）", c.Listen)
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func addrProblem(name, addr string, requireLoopback bool) string {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Sprintf("%s %q 不是 host:port 形式: %v", name, addr, err)
	}
	if port == "" {
		return fmt.Sprintf("%s %q 缺少端口", name, addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
		return fmt.Sprintf("%s 的端口 %q 无效（应为 1-65535）", name, port)
	}
	if !requireLoopback {
		return ""
	}
	if host == "" {
		return fmt.Sprintf("%s 必须监听回环地址（当前缺少主机名，会暴露到局域网）", name)
	}
	if ip := net.ParseIP(host); ip != nil {
		if !ip.IsLoopback() {
			return fmt.Sprintf("%s 必须监听回环地址（当前 %s）", name, host)
		}
		return ""
	}
	if !strings.EqualFold(host, "localhost") {
		return fmt.Sprintf("%s 主机 %q 不是回环地址（应使用 127.0.0.1 或 ::1）", name, host)
	}
	return ""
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

func normalizePatterns(section string, in []string) ([]string, error) {
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, raw := range in {
		p := strings.ToLower(strings.TrimSpace(raw))
		if p == "" {
			continue
		}
		prefix := ""
		body := p
		if rest, neg := strings.CutPrefix(p, "!"); neg {
			prefix = "!"
			body = strings.TrimSpace(rest)
			if body == "" || strings.HasPrefix(body, "!") {
				return nil, fmt.Errorf("%s 里的 %q 排除规则格式不对：应形如 !sub.example.com", section, raw)
			}
		}
		switch {
		case strings.Contains(body, "://"):
			return nil, fmt.Errorf("%s 里的 %q 带了协议头：只写主机名，例如 my.site.com", section, raw)
		case strings.ContainsAny(body, `/\ :?`):
			return nil, fmt.Errorf("%s 里的 %q 不是主机名：不要带端口、路径或空格", section, raw)
		case strings.Contains(body, "*") && !strings.HasPrefix(body, "*."):
			return nil, fmt.Errorf("%s 里的 %q 通配写法不对：只支持 *.example.com 这种前缀通配", section, raw)
		case strings.HasPrefix(body, "*.") && len(body) <= 2:
			return nil, fmt.Errorf("%s 里的 %q 少了域名", section, raw)
		case strings.HasPrefix(body, "*.") && strings.Contains(body[2:], "*"):
			return nil, fmt.Errorf("%s 里的 %q 通配写法不对：不能包含多个通配符", section, raw)
		}
		norm := prefix + body
		if seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out, nil
}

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
