//go:build linux

package clipboard

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

// Copy 把文本写入 Linux 剪贴板（依次探测 Wayland wl-copy 与 X11 xclip / xsel）。
func Copy(text string) error {
	type tool struct {
		name string
		args []string
	}
	var candidates []tool
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		candidates = append(candidates, tool{"wl-copy", nil})
	}
	candidates = append(candidates,
		tool{"xclip", []string{"-selection", "clipboard"}},
		tool{"xsel", []string{"--clipboard", "--input"}},
		tool{"wl-copy", nil},
	)

	var lastErr error
	for _, c := range candidates {
		path, err := exec.LookPath(c.name)
		if err != nil {
			continue
		}
		cmd := exec.Command(path, c.args...)
		cmd.Stdin = strings.NewReader(text)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return nil
		}
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		lastErr = fmt.Errorf("%s 写入剪贴板失败: %s", c.name, msg)
	}
	if lastErr != nil {
		return lastErr
	}
	return errors.New("未找到剪贴板工具（请安装 wl-copy、xclip 或 xsel）")
}
