package config

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestLoadUpgradesOldConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	old := "listen: 127.0.0.1:9999\nservices: [github]\nlog:\n  level: debug\ncustom:\n  domains: ['my.site.com']\ndns:\n  endpoints: ['https://1.1.1.1/dns-query', 'https://223.5.5.5/dns-query']\n"
	must(t, os.WriteFile(path, []byte(old), 0o644))
	cfg, err := Load(path)
	must(t, err)
	check(t, cfg.Version == CurrentVersion && cfg.UpgradedFrom == 0, "版本升级异常")
	check(t, cfg.Listen == "127.0.0.1:9999" && cfg.Log.Level == "debug" && slices.Equal(cfg.Services, []string{"github"}), "用户配置被改写")
	check(t, slices.Equal(cfg.Custom.Domains, []string{"my.site.com"}), "用户自定义站点丢失")
	check(t, !slices.Contains(cfg.DNS.Endpoints, "https://223.5.5.5/dns-query") && slices.Contains(cfg.DNS.Endpoints, "https://223.5.5.5/resolve") && slices.Contains(cfg.DNS.Endpoints, "https://1.1.1.1/dns-query"), "DNS 端点迁移异常")
	check(t, cfg.SystemProxy && !cfg.MITM.Enabled && len(cfg.MITM.Domains) > 0, "缺失字段没有取新默认值")
	_, err = os.Stat(path + ".v0.bak")
	must(t, err)
	data, _ := os.ReadFile(path)
	check(t, strings.Contains(string(data), "version: "+strconv.Itoa(CurrentVersion)), "新配置未写入版本号")
	cfg2, err := Load(path)
	must(t, err)
	check(t, cfg2.UpgradedFrom == 0, "不应重复触发升级")
}

func TestLoadUpgradeKeepsVersionedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	old := "version: 3\n" +
		"listen: 127.0.0.1:18080\n" +
		"hosts: false\n" +
		"services: [steam]\n" +
		"mitm:\n  enabled: false\n" +
		"custom:\n  mitm_domains: ['blocked.site.com']\n"
	must(t, os.WriteFile(path, []byte(old), 0o644))
	cfg, err := Load(path)
	must(t, err)
	if cfg.UpgradedFrom != 3 {
		t.Errorf("UpgradedFrom = %d，期望 3", cfg.UpgradedFrom)
	}
	if cfg.Listen != "127.0.0.1:18080" || cfg.MITM.Enabled {
		t.Errorf("用户开关被改写: listen=%s mitm=%v", cfg.Listen, cfg.MITM.Enabled)
	}
	if len(cfg.Custom.MITMDomains) != 1 || cfg.Custom.MITMDomains[0] != "blocked.site.com" {
		t.Errorf("用户反代域名丢失: %v", cfg.Custom.MITMDomains)
	}
	if _, err := os.Stat(path + ".v3.bak"); err != nil {
		t.Fatalf("缺少 .v3.bak 备份: %v", err)
	}
}

func TestLoadRejectsNewerConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	old := "version: " + strconv.Itoa(CurrentVersion+1) + "\nlisten: 127.0.0.1:19180\n"
	must(t, os.WriteFile(path, []byte(old), 0o644))
	if _, err := Load(path); err == nil {
		t.Fatal("更高版本的配置应当报错")
	} else if !strings.Contains(err.Error(), "高于") {
		t.Fatalf("错误信息没说清原因: %v", err)
	}
}

func TestSaveIsReadableAndAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	cfg := Default()
	cfg.Log.Level = "debug"
	must(t, Save(path, cfg))
	cfg.Log.Level = "warn"
	must(t, Save(path, cfg))
	got, err := Load(path)
	must(t, err)
	if got.Log.Level != "warn" {
		t.Fatalf("保存的设置没读回: %s", got.Log.Level)
	}
	entries, err := os.ReadDir(dir)
	must(t, err)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".config-") && strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("残留临时文件: %s", e.Name())
		}
	}
}

func TestDefaultSanity(t *testing.T) {
	cfg := Default()
	if cfg.DNS.Endpoints[0] != "https://doh.pub/dns-query" {
		t.Fatalf("境内端点应排在首位: %s", cfg.DNS.Endpoints[0])
	}
	must(t, cfg.Validate())
}

func TestDefaultOnlySystemProxy(t *testing.T) {
	cfg := Default()
	if !cfg.SystemProxy {
		t.Error("默认应开启系统代理模式（无需管理员、无需证书）")
	}
	if cfg.MITM.Enabled {
		t.Error("无 SNI 反代需要先安装根证书，默认应关闭")
	}
	if len(cfg.MITM.Domains) == 0 {
		t.Error("反代域名名单应保持预置：用户打开开关后不必再补配置")
	}
	if !cfg.MITM.AutoCert {
		t.Error("用户显式打开反代时仍应提示安装根证书（auto_cert 默认开启）")
	}
}

func TestLogFilePath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("APPDATA", dir)
	cfg := Default()
	if got := cfg.LogFilePath(); got != filepath.Join(Dir(), "tongtu.log") {
		t.Errorf("默认应落在数据目录: %q", got)
	}
	cfg.Log.File = "custom.log"
	if got := cfg.LogFilePath(); got != filepath.Join(Dir(), "custom.log") {
		t.Errorf("只写文件名应落在数据目录: %q", got)
	}
	full := filepath.Join(dir, "somewhere", "x.log")
	cfg.Log.File = full
	if got := cfg.LogFilePath(); got != full {
		t.Errorf("带分隔符应按完整路径处理: %q", got)
	}
	for _, off := range []string{"off", "OFF", "none", "-", "  "} {
		cfg.Log.File = off
		if got := cfg.LogFilePath(); got != "" {
			t.Errorf("log.file=%q 时不该写文件，实际 %q", off, got)
		}
	}
}

func TestValidateFillsLogFile(t *testing.T) {
	cfg := Default()
	cfg.Log.File = ""
	cfg.Services = []string{"github"} // 用户自定义：不该被改动
	must(t, cfg.Validate())
	if cfg.Log.File != Default().Log.File {
		t.Errorf("空的 log.file 应回填默认值，实际 %q", cfg.Log.File)
	}
	if len(cfg.Services) != 1 || cfg.Services[0] != "github" {
		t.Errorf("校验不该改动用户的其它设置，实际 %+v", cfg.Services)
	}
}

func matchAny(host string, patterns []string) bool {
	for _, p := range patterns {
		if strings.HasPrefix(p, "*.") {
			base := p[2:]
			if host == base || strings.HasSuffix(host, "."+base) {
				return true
			}
			continue
		}
		if p == host {
			return true
		}
	}
	return false
}

func TestDefaultReverseProxyCoversBlockedHosts(t *testing.T) {
	cfg := Default()
	for _, host := range []string{
		"store.steampowered.com",  // 直连超时/断流，反代实测 200
		"avatars.steamstatic.com", // 直连 RST，反代实测正常
		"steamcommunity.com",      // 通配要覆盖裸域
		"www.steamcommunity.com",
		"help.steamcommunity.com",
		"github.com",
		"raw.githubusercontent.com",
		"gist.github.com",
	} {
		if !matchAny(host, cfg.MITM.Domains) {
			t.Errorf("默认反代名单缺少 %s", host)
		}
	}
	if matchAny("login.steampowered.com", cfg.MITM.Domains) {
		t.Error("默认反代名单不该把 login.steampowered.com 卷进来（别写 *.steampowered.com）")
	}
	if matchAny("checkout.steampowered.com", cfg.MITM.Domains) {
		t.Error("checkout.steampowered.com 直连可用，不该反代")
	}
	for _, host := range []string{
		"steamcommunity.com",
		"www.steamcommunity.com",
		"help.steamcommunity.com",
		"github.com",
		"gist.github.com",
	} {
		if len(cfg.DNS.StaticHosts[host]) == 0 {
			t.Errorf("默认兜底 IP 缺少 %s", host)
		}
	}
}

func TestCustomPatterns(t *testing.T) {
	cfg := Default()
	cfg.Custom = CustomConfig{Domains: []string{"  My.Site.com ", "my.site.com", "*.Example.COM", ""}, MITMDomains: []string{"blocked.site.com", "MY.SITE.COM"}}
	must(t, cfg.Validate())
	check(t, slices.Equal(cfg.Custom.Domains, []string{"my.site.com", "*.example.com"}), "custom.domains 未规范化/去重: %v", cfg.Custom.Domains)
	check(t, slices.Equal(cfg.Custom.MITMDomains, []string{"blocked.site.com", "my.site.com"}), "custom.mitm_domains 未规范化/去重: %v", cfg.Custom.MITMDomains)
	proxy := cfg.ProxyPatterns()
	check(t, len(proxy) == 3 && slices.Contains(proxy, "my.site.com") && slices.Contains(proxy, "*.example.com") && slices.Contains(proxy, "blocked.site.com"), "白名单异常: %v", proxy)
	mitm := cfg.MITMPatterns()
	check(t, slices.Contains(mitm, "blocked.site.com") && slices.Contains(mitm, "my.site.com") && slices.Contains(mitm, "*.steamcommunity.com") && !slices.Contains(mitm, "*.example.com") && len(mitm) == len(cfg.MITM.Domains)+2, "反代名单异常: %v", mitm)
}

func TestCustomPatternsRejected(t *testing.T) {
	cases := map[string][]string{
		"协议头": {"https://my.site.com"},
		"端口":  {"my.site.com:8443"},
		"路径":  {"my.site.com/abc"},
		"通配":  {"my.*.site.com"},
	}
	for name, patterns := range cases {
		cfg := Default()
		cfg.Custom.Domains = patterns
		if err := cfg.Validate(); err == nil {
			t.Errorf("%s：应报错，实际通过（%v）", name, patterns)
		}
	}
}

func TestNormalizePattern(t *testing.T) {
	ok := map[string]string{
		"my.site.com":                      "my.site.com",
		"  My.Site.COM  ":                  "my.site.com",
		"https://my.site.com":              "my.site.com",
		"https://my.site.com/path?q=1#top": "my.site.com",
		"http://my.site.com:8080/a/b":      "my.site.com",
		"my.site.com:8443":                 "my.site.com",
		"my.site.com.":                     "my.site.com",
		"*.Example.com":                    "*.example.com",
	}
	for in, want := range ok {
		got, err := NormalizePattern(in)
		if err != nil {
			t.Errorf("%q：不该报错，实际 %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("%q：应规范化为 %q，实际 %q", in, want, got)
		}
	}
	for _, in := range []string{"", "   ", "https://", "my.*.site.com", "a b.com", "example.com:80:90"} {
		if got, err := NormalizePattern(in); err == nil {
			t.Errorf("%q：应报错，实际得到 %q", in, got)
		}
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
