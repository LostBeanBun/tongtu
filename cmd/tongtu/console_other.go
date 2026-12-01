//go:build !windows

package main

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// ensureConsole 非 Windows 平台始终可用（进程本身就有标准输出）。
func ensureConsole() bool {
	_, err := os.Stdout.Stat()
	return err == nil
}

// consoleAvailable 报告标准输出是否可用。
func consoleAvailable() bool {
	_, err := os.Stdout.Stat()
	return err == nil
}

// detachConsole 非 Windows 平台没有「控制台关闭会强杀进程」的问题，空实现。
func detachConsole() bool { return false }

// consoleAttached 非 Windows 平台上进程本身就带着标准终端。
func consoleAttached() bool { return true }

// messageBox 在 macOS / Linux 弹出原生对话框（不支持时返回 0）。
func messageBox(title, msg string, flags uint32) int32 {
	yesNo := (flags & mbYesNo) == mbYesNo
	switch runtime.GOOS {
	case "darwin":
		t := escapeOSAScript(title)
		m := escapeOSAScript(msg)
		if yesNo {
			script := `display dialog "` + m + `" with title "` + t + `" buttons {"取消", "确定"} default button "确定"`
			if err := exec.Command("osascript", "-e", script).Run(); err == nil {
				return messageBoxYes
			}
			return 0
		}
		script := `display alert "` + t + `" message "` + m + `"`
		_ = exec.Command("osascript", "-e", script).Run()
		return 1
	case "linux":
		if _, err := exec.LookPath("zenity"); err == nil {
			if yesNo {
				if exec.Command("zenity", "--question", "--title", title, "--text", msg).Run() == nil {
					return messageBoxYes
				}
				return 0
			}
			_ = exec.Command("zenity", "--info", "--title", title, "--text", msg).Run()
			return 1
		}
		if _, err := exec.LookPath("kdialog"); err == nil {
			if yesNo {
				if exec.Command("kdialog", "--title", title, "--yesno", msg).Run() == nil {
					return messageBoxYes
				}
				return 0
			}
			_ = exec.Command("kdialog", "--title", title, "--msgbox", msg).Run()
			return 1
		}
	}
	return 0
}

func escapeOSAScript(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}

// installConsoleCloseHandler 非 Windows 平台不注册控制台事件。
func installConsoleCloseHandler(func()) {}

const (
	mbOK              = 0
	mbIconError       = 0x10
	mbIconQuestion    = 0x20
	mbIconInformation = 0x40
	mbYesNo           = 0x4
	mbSetForeground   = 0x10000
	mbTopMost         = 0x40000
	messageBoxYes     = 6
)
