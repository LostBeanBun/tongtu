//go:build darwin

package clipboard

import (
	"fmt"
	"os/exec"
	"strings"
)

// Copy 把文本写入 macOS 剪贴板（通过 pbcopy）。
func Copy(text string) error {
	cmd := exec.Command("pbcopy")
	cmd.Stdin = strings.NewReader(text)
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
