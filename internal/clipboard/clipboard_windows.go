//go:build windows

package clipboard

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// Copy 把文本放进剪贴板（CF_UNICODETEXT）。
func Copy(text string) error {
	f, err := os.CreateTemp("", "tongtu-clip-*.txt")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	path := f.Name()
	defer os.Remove(path)
	if _, err := f.WriteString(text); err != nil {
		_ = f.Close()
		return fmt.Errorf("写临时文件失败: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("写临时文件失败: %w", err)
	}
	quoted := strings.ReplaceAll(path, "'", "''")
	script := "[System.IO.File]::ReadAllText('" + quoted +
		"', [System.Text.Encoding]::UTF8) | Set-Clipboard"
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("写入剪贴板失败: %s", msg)
	}
	return nil
}
