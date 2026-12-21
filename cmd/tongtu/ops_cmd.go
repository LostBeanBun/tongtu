package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"tongtu/internal/app"
	"tongtu/internal/control"
	"tongtu/internal/rules"
)

var flagPACPrint bool

var pauseCmd = &cobra.Command{
	Use:   "pause [时长]",
	Short: "暂停加速（可选自动恢复时长，如 15m、1h）",
	Long: `向正在运行的通途发送暂停指令：还原系统代理并停用无 SNI 反代，进程继续驻留。
不带参数时一直暂停到手动执行 tongtu resume；带时长参数（如 30m、1h）时到期自动恢复。`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		if control.ProbeControlState(cfg.Control) != control.PortTongtu {
			return fmt.Errorf("tongtu 未在运行")
		}
		path := "/pause"
		var durLabel string
		if len(args) == 1 {
			d, err := time.ParseDuration(strings.TrimSpace(args[0]))
			if err != nil || d < 0 {
				return fmt.Errorf("无效的暂停时长 %q（示例：15m、30m、1h）", args[0])
			}
			if d > 0 {
				path += "?duration=" + url.QueryEscape(d.String())
				durLabel = d.String()
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := control.Call(ctx, cfg.Control, path, http.MethodPost); err != nil {
			return fmt.Errorf("暂停失败: %w", err)
		}
		if durLabel != "" {
			fmt.Printf("已暂停加速，将在 %s 后自动恢复（或提前执行 tongtu resume）\n", durLabel)
		} else {
			fmt.Println("已暂停加速（恢复请执行 tongtu resume）")
		}
		return nil
	},
}

var resumeCmd = &cobra.Command{
	Use:   "resume",
	Short: "从暂停状态恢复加速",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		if control.ProbeControlState(cfg.Control) != control.PortTongtu {
			return fmt.Errorf("tongtu 未在运行")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := control.Call(ctx, cfg.Control, "/resume", http.MethodPost); err != nil {
			return fmt.Errorf("恢复加速失败: %w", err)
		}
		fmt.Println("已恢复加速")
		return nil
	},
}

var reloadCmd = &cobra.Command{
	Use:   "reload",
	Short: "热重载配置文件中的规则、反代域名、TLS 分片与日志级别",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		if control.ProbeControlState(cfg.Control) != control.PortTongtu {
			return fmt.Errorf("tongtu 未在运行")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		body, err := control.Call(ctx, cfg.Control, "/reload", http.MethodPost)
		if err != nil {
			return fmt.Errorf("热重载配置失败: %w", err)
		}
		var resp struct {
			Changed bool `json:"changed"`
		}
		_ = json.Unmarshal(body, &resp)
		if resp.Changed {
			fmt.Println("配置已热生效（端口与 DNS 端点修改仍需重启）")
		} else {
			fmt.Println("配置没有需要热更新的变化")
		}
		return nil
	},
}

var pacCmd = &cobra.Command{
	Use:   "pac",
	Short: "查看本地 PAC 自动代理地址或输出 PAC 脚本",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		cfg, err := loadConfig()
		if err != nil {
			return err
		}
		st := runningStatus(cfg)
		listen := cfg.Listen
		if st != nil && st.Listen != "" {
			listen = st.Listen
		}
		listen = app.LocalDialAddr(listen)
		if !flagPACPrint {
			fmt.Printf("http://%s/proxy.pac\n", listen)
			if st == nil {
				fmt.Println("提示: tongtu 当前未运行；先执行 tongtu start 后即可由浏览器或系统代理加载该 PAC 地址。")
			}
			return nil
		}
		if st != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if body, err := control.Call(ctx, cfg.Control, "/proxy.pac", http.MethodGet); err == nil {
				fmt.Print(string(body))
				return nil
			}
		}
		rs, err := rules.Load(cfg.Services)
		if err != nil {
			return err
		}
		rs.AddPatterns(cfg.ProxyPatterns())
		fmt.Print(rs.GeneratePAC(listen))
		return nil
	},
}

func init() {
	pacCmd.Flags().BoolVar(&flagPACPrint, "print", false, "直接输出生成的 PAC 脚本内容")
	rootCmd.AddCommand(pauseCmd, resumeCmd, reloadCmd, pacCmd)
}
