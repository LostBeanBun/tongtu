//go:build !windows

package clipboard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Copy 把文本写入系统剪贴板（macOS 走 pbcopy，Linux 依次探测 wl-copy / xclip / xsel）。
func Copy(text string) error {
	switch runtime.GOOS {
	case "darwin":
		return runClipboardCmd("pbcopy", nil, text)
	case "linux":
		type tool struct {
			name string
			args []string
		}
		var candidates []tool
		if os.Getenv("WAYLAND_DISPLAY") != "" {
			candidates = append(candidates,
				tool{"wl-copy", nil},
				tool{"xclip", []string{"-selection", "clipboard"}},
				tool{"xsel", []string{"--clipboard", "--input"}},
			)
		} else {
			candidates = append(candidates,
				tool{"xclip", []string{"-selection", "clipboard"}},
				tool{"xsel", []string{"--clipboard", "--input"}},
				tool{"wl-copy", nil},
			)
		}
		var lastErr error
		for _, c := range candidates {
			path, err := exec.LookPath(c.name)
			if err != nil {
				continue
			}
			if err = runClipboardCmd(path, c.args, text); err == nil {
				return nil
			}
			lastErr = err
		}
		if lastErr != nil {
			return lastErr
		}
		return errors.New("未找到剪贴板工具（请安装 wl-copy、xclip 或 xsel）")
	default:
		return errors.New("当前平台不支持写剪贴板")
	}
}

func runClipboardCmd(name string, args []string, text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdin = strings.NewReader(text)
	// xclip / xsel / wl-copy 均可能派生后台进程持有剪贴板选区并继承 stdout/stderr 管道，
	// 用 CombinedOutput 会一直阻塞等待 EOF 直到超时；对这些工具不接管道直接 Run。
	switch filepath.Base(name) {
	case "xclip", "xsel", "wl-copy":
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("%s 写入剪贴板失败: %w", name, err)
		}
		return nil
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s 写入剪贴板失败: %s", name, msg)
	}
	return nil
}
