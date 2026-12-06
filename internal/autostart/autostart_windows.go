//go:build windows

// Package autostart 管理 Windows 开机自启，只提供一种机制：
package autostart

import (
	"errors"
	"golang.org/x/sys/windows/registry"
)

const (
	runKeyPath        = `Software\Microsoft\Windows\CurrentVersion\Run`
	runOnceKeyPath    = `Software\Microsoft\Windows\CurrentVersion\RunOnce`
	runValue          = "Tongtu"
	runOnceValue      = "TongtuRecover"
	recoverSubcommand = "__recover"
)

// Info 描述当前的开机自启配置。
type Info struct {
	RunCmd string `json:"run_cmd"` // HKCU Run 中的命令行（空=未设置）
}

// CommandLine 生成自启命令行："<exe>" start --hidden。
func CommandLine(exe string) string {
	return `"` + exe + `" start --hidden`
}

// EnableRun 写入 HKCU Run 自启项（无需管理员）。
func EnableRun(cmdLine string) error {
	return writeRunValue(runKeyPath, runValue, cmdLine)
}

// DisableRun 移除 HKCU Run 自启项（不存在时无操作）。
func DisableRun() error {
	return deleteRunValue(runKeyPath, runValue)
}

// RunCommand 读取 HKCU Run 自启项（不存在返回空串）。
func RunCommand() (string, error) {
	return readRunValue(runKeyPath, runValue)
}

// RecoverCommand 生成「断电自愈」命令行："<exe>" __recover。
func RecoverCommand(exe string) string {
	return `"` + exe + `" ` + recoverSubcommand
}

// SetRunOnce 登记 RunOnce 自愈项（值已经相同就不写）。
func SetRunOnce(cmdLine string) error {
	return writeRunValue(runOnceKeyPath, runOnceValue, cmdLine)
}

// ClearRunOnce 移除 RunOnce 自愈项（不存在时无操作）。
func ClearRunOnce() error {
	return deleteRunValue(runOnceKeyPath, runOnceValue)
}

// RunOnceCommand 读取 RunOnce 自愈项（不存在返回空串）。
func RunOnceCommand() (string, error) {
	return readRunValue(runOnceKeyPath, runOnceValue)
}

func readRunValue(keyPath, name string) (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, keyPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	defer k.Close()
	v, _, err := k.GetStringValue(name)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	return v, nil
}

func writeRunValue(keyPath, name, value string) error {
	if cur, err := readRunValue(keyPath, name); err == nil && cur == value {
		return nil
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, keyPath, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	return k.SetStringValue(name, value)
}

func deleteRunValue(keyPath, name string) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, keyPath, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	defer k.Close()
	if err := k.DeleteValue(name); err != nil && !errors.Is(err, registry.ErrNotExist) {
		return err
	}
	return nil
}

// Query 读取当前开机自启配置。
func Query() (Info, error) {
	var info Info
	rc, err := RunCommand()
	if err != nil {
		return info, err
	}
	info.RunCmd = rc
	return info, nil
}
