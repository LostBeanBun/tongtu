package main

import (
	"fmt"
	"github.com/spf13/cobra"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"tongtu/internal/config"
	"tongtu/internal/mitm"
)

var contractCommands = map[string][]string{
	"start":     nil,
	"stop":      nil,
	"status":    nil,
	"test":      nil,
	"version":   nil,
	"cert":      {"install", "status", "uninstall"},
	"autostart": {"on", "off", "status"},
}

func findSub(cmd *cobra.Command, name string) *cobra.Command {
	for _, c := range cmd.Commands() {
		if c.Name() == name {
			return c
		}
	}
	return nil
}

func TestContractCommands(t *testing.T) {
	for name, subs := range contractCommands {
		cmd := findSub(rootCmd, name)
		if cmd == nil {
			t.Errorf("契约命令「tongtu %s」不存在（USAGE.md「1.0 兼容性承诺」）", name)
			continue
		}
		if cmd.Hidden {
			t.Errorf("契约命令 %s 不能隐藏：用户要能从 tongtu --help 里找到它", name)
		}
		for _, sub := range subs {
			s := findSub(cmd, sub)
			if s == nil {
				t.Errorf("契约子命令「tongtu %s %s」不存在", name, sub)
				continue
			}
			if s.Hidden {
				t.Errorf("契约子命令「tongtu %s %s」不能隐藏", name, sub)
			}
		}
	}
}

func TestContractGlobalFlags(t *testing.T) {
	for _, name := range []string{"config", "no-sysproxy", "no-mitm", "no-tray", "hidden"} {
		if rootCmd.PersistentFlags().Lookup(name) == nil {
			t.Errorf("缺少全局标志 --%s（USAGE.md「1.0 兼容性承诺」）", name)
		}
	}
	if statusCmd.Flags().Lookup("json") == nil {
		t.Errorf("status 缺少契约标志 --json")
	}
	if versionCmd.Flags().Lookup("check") == nil {
		t.Errorf("version 缺少契约标志 --check")
	}
}

func TestContractExitCodeHelper(t *testing.T) {
	if os.Getenv("TONGTU_CONTRACT_HELPER") != "1" {
		return
	}
	rootCmd.SetArgs(strings.Fields(os.Getenv("TONGTU_CONTRACT_ARGS")))
	Execute()
	os.Exit(0) // Execute 正常返回即契约里的「成功为 0」
}

func TestContractExitCodes(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Skipf("拿不到自身可执行文件: %v", err)
	}
	cases := []struct {
		name     string
		args     string
		wantZero bool
	}{
		{"成功为 0", "version", true},
		{"未知命令为非 0", "definitely-not-a-contract-command", false},
		{"未知标志为非 0", "--definitely-not-a-contract-flag", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cmd := exec.Command(self, "-test.run=^TestContractExitCodeHelper$")
			cmd.Env = append(os.Environ(),
				"TONGTU_CONTRACT_HELPER=1",
				"TONGTU_CONTRACT_ARGS="+c.args)
			out, err := cmd.CombinedOutput()
			code := 0
			if err != nil {
				ee, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatalf("子进程启动失败: %v", err)
				}
				code = ee.ExitCode()
			}
			if c.wantZero && code != 0 {
				t.Errorf("成功应退出 0，实际 %d：%s", code, out)
			}
			if !c.wantZero && code == 0 {
				t.Errorf("失败应退出非 0：%s", out)
			}
		})
	}
}

func TestContractDataLocations(t *testing.T) {
	base := t.TempDir()
	t.Setenv("APPDATA", base)
	wantDir := filepath.Join(base, "tongtu")
	if got := config.Dir(); got != wantDir {
		t.Errorf("数据目录 = %q，契约要求 %q", got, wantDir)
	}
	if got := config.DefaultPath(); got != filepath.Join(wantDir, "config.yaml") {
		t.Errorf("默认配置路径 = %q，应落在数据目录", got)
	}
	if got := config.Default().LogFilePath(); got != filepath.Join(wantDir, "tongtu.log") {
		t.Errorf("默认日志路径 = %q，应落在数据目录", got)
	}
	certPath, keyPath := mitm.CertPaths(config.Dir())
	if filepath.Dir(certPath) != wantDir || filepath.Dir(keyPath) != wantDir {
		t.Errorf("CA 应落在数据目录: cert=%q key=%q", certPath, keyPath)
	}
}

var allowedOutboundHosts = map[string]bool{
	"doh.pub":             true, // DoH 端点
	"223.5.5.5":           true,
	"dns.alidns.com":      true,
	"1.1.1.1":             true, // 境内不可达，仅作后备端点
	"8.8.8.8":             true,
	"raw.hellogithub.com": true, // 远程优选 IP 列表（GitHub520）
	"api.github.com":      true, // 只读查询最新 Release（version --check / 托盘检查更新）
	"github.com":          true, // Release 页面链接（交给浏览器打开，程序不下载）
	"127.0.0.1":           true, // 本地控制 API、系统代理回环
	"localhost":           true,
	"::1":                 true,
	"[::1]":               true,
}

var outboundURLRe = regexp.MustCompile(`^(?:https?)://([A-Za-z0-9.-]+)`)

func TestContractOutboundHosts(t *testing.T) {
	repoRoot := filepath.Join("..", "..")
	fset := token.NewFileSet()
	seen := map[string]bool{} // 已报告的主机（同一目标在多处出现只报一次）
	err := filepath.WalkDir(repoRoot, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "dist": // 构建产物与版本库不含源码契约
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return fmt.Errorf("解析 %s 失败: %w", path, perr)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			s, uerr := strconv.Unquote(lit.Value)
			if uerr != nil {
				return true
			}
			m := outboundURLRe.FindStringSubmatch(s)
			if m == nil {
				return true
			}
			host := strings.ToLower(m[1])
			if !allowedOutboundHosts[host] {
				if _, dup := seen[host]; !dup {
					seen[host] = true
					t.Errorf("出网目标 %q（%s）不在契约白名单里："+
						"契约承诺「不上传任何遥测数据」——确认它不是上报地址后，"+
						"把它加进 allowedOutboundHosts 留档",
						host, fset.Position(lit.Pos()))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatalf("扫描源码失败: %v", err)
	}
}
