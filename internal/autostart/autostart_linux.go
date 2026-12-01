//go:build linux

package autostart

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const (
	desktopName        = "tongtu.desktop"
	recoverDesktopName = "tongtu-recover.desktop"
)

// Info 描述当前的开机自启配置。
type Info struct {
	RunCmd string `json:"run_cmd"`
}

// CommandLine 生成自启命令行："<exe>" start --hidden。
func CommandLine(exe string) string {
	return `"` + exe + `" start --hidden`
}

// RecoverCommand 生成「断电自愈」命令行："<exe>" __recover。
func RecoverCommand(exe string) string {
	return `"` + exe + `" __recover`
}

// EnableRun 写入 ~/.config/autostart/tongtu.desktop（XDG 登录自启）。
func EnableRun(cmdLine string) error {
	p, err := desktopPath(desktopName)
	if err != nil {
		return err
	}
	return writeDesktop(p, "Tongtu", cmdLine)
}

// DisableRun 移除 XDG 自启文件（不存在时无操作）。
func DisableRun() error {
	p, err := desktopPath(desktopName)
	if err != nil {
		return err
	}
	return removeIfExists(p)
}

// RunCommand 读取当前自启 Exec 命令行（未设置返回空串）。
func RunCommand() (string, error) {
	p, err := desktopPath(desktopName)
	if err != nil {
		return "", err
	}
	return readDesktopExec(p)
}

// Query 读取当前开机自启配置。
func Query() (Info, error) {
	rc, err := RunCommand()
	if err != nil {
		return Info{}, err
	}
	return Info{RunCmd: rc}, nil
}

// SetRunOnce 登记 XDG 登录自愈项（值相同时跳过写入）。
func SetRunOnce(cmdLine string) error {
	p, err := desktopPath(recoverDesktopName)
	if err != nil {
		return err
	}
	if cur, err := readDesktopExec(p); err == nil && cur == cmdLine {
		return nil
	}
	return writeDesktop(p, "Tongtu Recover", cmdLine)
}

// ClearRunOnce 移除 XDG 登录自愈项。
func ClearRunOnce() error {
	p, err := desktopPath(recoverDesktopName)
	if err != nil {
		return err
	}
	return removeIfExists(p)
}

// RunOnceCommand 读取登录自愈 Exec 命令行。
func RunOnceCommand() (string, error) {
	p, err := desktopPath(recoverDesktopName)
	if err != nil {
		return "", err
	}
	return readDesktopExec(p)
}

func desktopPath(name string) (string, error) {
	base := os.Getenv("XDG_CONFIG_HOME")
	if base == "" {
		home, err := os.UserHomeDir()
		if err != nil || home == "" {
			return "", errors.New("无法确定用户配置目录")
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "autostart", name), nil
}

func removeIfExists(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func writeDesktop(path, name, cmdLine string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	content := "[Desktop Entry]\n" +
		"Type=Application\n" +
		"Name=" + name + "\n" +
		"Exec=" + cmdLine + "\n" +
		"Terminal=false\n" +
		"X-GNOME-Autostart-enabled=true\n"
	return os.WriteFile(path, []byte(content), 0o644)
}

func readDesktopExec(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Exec=") {
			return strings.TrimSpace(strings.TrimPrefix(line, "Exec=")), nil
		}
	}
	return "", nil
}
