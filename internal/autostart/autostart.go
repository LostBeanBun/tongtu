// Package autostart 管理开机自启与登录自愈项，具体机制按平台实现。
package autostart

// Info 描述当前的开机自启配置。
type Info struct {
	RunCmd string `json:"run_cmd"` // 当前自启命令行（空=未设置）
}

// CommandLine 生成自启命令行："<exe>" start --hidden。
func CommandLine(exe string) string {
	return `"` + exe + `" start --hidden`
}

// RecoverCommand 生成「断电自愈」命令行："<exe>" __recover。
func RecoverCommand(exe string) string {
	return `"` + exe + `" __recover`
}

// Query 读取当前开机自启配置。
func Query() (Info, error) {
	rc, err := RunCommand()
	return Info{RunCmd: rc}, err
}
