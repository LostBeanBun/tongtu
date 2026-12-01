//go:build !windows

package tray

import (
	"log"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"tongtu/internal/mitm"
)

// openPath 用系统默认程序打开文件或目录。
func openPath(path string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	return exec.Command(opener, path).Start()
}

// openInNotepad 在非 Windows 平台退化为默认程序打开。
func openInNotepad(path string) error { return openPath(path) }

// openLocation 在非 Windows 平台打开所在目录（macOS 用 open -R 选中文件）。
func openLocation(path string) error {
	if runtime.GOOS == "darwin" {
		return exec.Command("open", "-R", path).Start()
	}
	return openPath(filepath.Dir(path))
}

// notifyError 弹出提示框（macOS 用 osascript，Linux 依次尝试 zenity / kdialog / notify-send，兜底写日志）。
func notifyError(title, msg string) {
	log.Printf("[%s] %s", title, msg)
	switch runtime.GOOS {
	case "darwin":
		script := `display alert "` + escapeAppleScript(title) + `" message "` + escapeAppleScript(msg) + `" as warning`
		_ = exec.Command("osascript", "-e", script).Run()
	case "linux":
		if _, err := exec.LookPath("zenity"); err == nil {
			_ = exec.Command("zenity", "--warning", "--title", title, "--text", msg).Run()
			return
		}
		if _, err := exec.LookPath("kdialog"); err == nil {
			_ = exec.Command("kdialog", "--title", title, "--sorry", msg).Run()
			return
		}
		if _, err := exec.LookPath("notify-send"); err == nil {
			_ = exec.Command("notify-send", title, msg).Run()
		}
	}
}

// ensureCertForMITM 确保无 SNI 反代所需的根证书已安装（未装时先问再装）。
func ensureCertForMITM(dir string) (bool, error) {
	return mitm.EnsureInstalled(dir, func(prompt string) bool {
		msg := prompt + "\n\n是否现在安装？"
		switch runtime.GOOS {
		case "darwin":
			script := `display dialog "` + escapeAppleScript(msg) +
				`" with title "通途 Tongtu — 安装根证书" buttons {"取消", "安装"} default button "安装"`
			out, err := exec.Command("osascript", "-e", script).CombinedOutput()
			return err == nil && strings.Contains(string(out), "安装")
		case "linux":
			if _, err := exec.LookPath("zenity"); err == nil {
				return exec.Command("zenity", "--question",
					"--title", "通途 Tongtu — 安装根证书",
					"--text", msg,
					"--ok-label", "安装",
					"--cancel-label", "取消").Run() == nil
			}
			if _, err := exec.LookPath("kdialog"); err == nil {
				return exec.Command("kdialog",
					"--title", "通途 Tongtu — 安装根证书",
					"--yesno", msg).Run() == nil
			}
		}
		return false
	})
}

func escapeAppleScript(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}
