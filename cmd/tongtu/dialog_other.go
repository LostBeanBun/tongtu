//go:build !windows && !(darwin && cgo)

package main

import "os/exec"

// 没有原生界面的 Unix 平台（目前是 Linux）：借用系统自带的对话框工具。
// macOS 的原生 NSAlert 在 dialog_darwin.go。
func messageBox(title, msg string, flags uint32) int32 {
	yesNo := (flags & mbYesNo) == mbYesNo
	if _, err := exec.LookPath("zenity"); err == nil {
		if yesNo {
			if exec.Command("zenity", "--question", "--no-markup", "--title", title, "--text", msg).Run() == nil {
				return messageBoxYes
			}
			return 0
		}
		kind := "--info"
		if flags&mbIconError != 0 {
			kind = "--error"
		}
		_ = exec.Command("zenity", kind, "--no-markup", "--title", title, "--text", msg).Run()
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
	return 0
}
