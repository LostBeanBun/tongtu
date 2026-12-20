package main

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"tongtu/internal/config"
	"tongtu/internal/rules"
)

var flagConfigCheckJSON bool

var configCmd = &cobra.Command{
	Use:   "config",
	Short: "查看或检查配置文件",
}

var configPathCmd = &cobra.Command{
	Use:   "path",
	Short: "打印配置文件路径",
	Args:  cobra.NoArgs,
	RunE: func(*cobra.Command, []string) error {
		fmt.Println(configPath())
		return nil
	},
}

var configCheckCmd = &cobra.Command{
	Use:   "check",
	Short: "检查配置文件（不启动服务）",
	Long: `检查配置文件是否可解析、字段是否有效：监听/控制端口、服务组、DoH 端点、
日志级别、静态 IP 与反代域名写法。通过时退出码为 0，有问题时非 0。`,
	Args: cobra.NoArgs,
	RunE: func(*cobra.Command, []string) error {
		path := configPath()
		cfg, err := config.LoadReadOnly(path)
		if err != nil {
			if flagConfigCheckJSON {
				writeConfigCheckJSON(path, []string{err.Error()}, "")
				return silentError{err: err}
			}
			return err
		}
		problems := cfg.Check(rules.BuiltinIDs())
		warning := cfg.ListenWarning()
		if flagConfigCheckJSON {
			writeConfigCheckJSON(path, problems, warning)
		} else {
			printConfigSummary(path, cfg)
			if warning != "" {
				fmt.Printf("提醒: %s\n", warning)
			}
			if len(problems) == 0 {
				fmt.Println("检查结果: 通过")
			} else {
				fmt.Printf("检查结果: %d 个问题\n", len(problems))
				for _, p := range problems {
					fmt.Printf("  - %s\n", p)
				}
			}
		}
		if len(problems) > 0 {
			err := fmt.Errorf("配置检查未通过：%d 个问题", len(problems))
			if flagConfigCheckJSON {
				return silentError{err: err}
			}
			return err
		}
		return nil
	},
}

func printConfigSummary(path string, cfg *config.Config) {
	mitm := "关闭"
	if cfg.MITM.Enabled {
		mitm = "开启"
	}
	frag := "关闭"
	if cfg.Fragment.Enabled {
		frag = fmt.Sprintf("开启（单片 %dB / 间隔 %dms）", cfg.Fragment.Size, cfg.Fragment.IntervalMs)
	}
	fmt.Printf("配置:     %s\n", path)
	fmt.Printf("版本:     %d（程序支持 %d）\n", cfg.Version, config.CurrentVersion)
	fmt.Printf("监听:     %s（HTTP/HTTPS + SOCKS5） · 控制: %s\n", cfg.Listen, cfg.Control)
	fmt.Printf("服务组:   %s\n", strings.Join(cfg.Services, ", "))
	fmt.Printf("DoH 端点: %d 个 · 反代: %s（%d 个域名） · TLS分片: %s\n", len(cfg.DNS.Endpoints), mitm, len(cfg.MITMPatterns()), frag)
}

func writeConfigCheckJSON(path string, problems []string, warning string) {
	if problems == nil {
		problems = []string{}
	}
	out := struct {
		OK       bool     `json:"ok"`
		Path     string   `json:"path"`
		Problems []string `json:"problems"`
		Warnings []string `json:"warnings"`
	}{OK: len(problems) == 0, Path: path, Problems: problems, Warnings: []string{}}
	if warning != "" {
		out.Warnings = append(out.Warnings, warning)
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return
	}
	fmt.Println(string(b))
}

func init() {
	configCheckCmd.Flags().BoolVar(&flagConfigCheckJSON, "json", false, "以 JSON 输出检查结果")
	configCmd.AddCommand(configPathCmd, configCheckCmd)
	rootCmd.AddCommand(configCmd)
}
