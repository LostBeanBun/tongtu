//go:build !windows

package tray

import (
	"log"
	"os/exec"
	"runtime"
	"strings"
	"tongtu/internal/mitm"
)

func openPath(path string) error {
	opener := "xdg-open"
	if runtime.GOOS == "darwin" {
		opener = "open"
	}
	cmd := exec.Command(opener, path)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func openInNotepad(path string) error { return openPath(path) }

func notifyError(title, msg string) {
	log.Printf("[%s] %s", title, msg)
	if a := getHostAlert(); a != nil {
		a.Notify(title, msg)
		return
	}
	switch runtime.GOOS {
	case "darwin":
		script := `display alert "` + escapeAppleScript(title) + `" message "` + escapeAppleScript(msg) + `" as warning`
		_ = exec.Command("osascript", "-e", script).Run()
	case "linux":
		if _, err := exec.LookPath("zenity"); err == nil {
			_ = exec.Command("zenity", "--warning", "--no-markup", "--title", title, "--text", msg).Run()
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

// EnsureCert 确保根证书已安装；未安装时先询问用户。托盘菜单与窗口/面板的
// 「无 SNI 反代」开关共用这一个入口，macOS 上询问走宿主注入的原生 NSAlert。
func EnsureCert(dir string) (bool, error) {
	return mitm.EnsureInstalled(dir, func(prompt string) bool {
		msg := prompt + "\n\n是否现在安装？"
		if a := getHostAlert(); a != nil {
			return a.Confirm("通途 Tongtu — 安装根证书", msg)
		}
		switch runtime.GOOS {
		case "darwin":
			script := `display dialog "` + escapeAppleScript(msg) +
				`" with title "通途 Tongtu — 安装根证书" buttons {"取消", "安装"} default button "安装"`
			out, err := exec.Command("osascript", "-e", script).CombinedOutput()
			return err == nil && strings.Contains(string(out), "安装")
		case "linux":
			if _, err := exec.LookPath("zenity"); err == nil {
				return exec.Command("zenity", "--question", "--no-markup",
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
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}
