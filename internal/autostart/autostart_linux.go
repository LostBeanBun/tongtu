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

// EnableRun 由 autostart_unix.go 统一实现，这里提供 XDG 自启钩子。

func runEntry() (string, string, error) {
	p, err := desktopPath(desktopName)
	return p, "Tongtu", err
}

func recoverEntry() (string, string, error) {
	p, err := desktopPath(recoverDesktopName)
	return p, "Tongtu Recover", err
}

func installEntry(path, name, cmdLine string) error { return writeDesktop(path, name, cmdLine) }

func removeEntry(path, _ string) error { return removeIfExists(path) }

func readEntryCmd(path string) (string, error) { return readDesktopExec(path) }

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

func writeDesktop(path, name, cmdLine string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	// XDG Desktop Entry 规范：Exec 中字面 % 需写成 %%。
	escaped := strings.ReplaceAll(cmdLine, "%", "%%")
	content := "[Desktop Entry]\n" +
		"Type=Application\n" +
		"Name=" + name + "\n" +
		"Exec=" + escaped + "\n" +
		"Terminal=false\n" +
		"X-GNOME-Autostart-enabled=true\n"
	f, err := os.CreateTemp(dir, ".desktop-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(0o644); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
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
			raw := strings.TrimSpace(strings.TrimPrefix(line, "Exec="))
			return strings.ReplaceAll(raw, "%%", "%"), nil
		}
	}
	return "", nil
}
