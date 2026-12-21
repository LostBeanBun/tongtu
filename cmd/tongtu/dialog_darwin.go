//go:build darwin && cgo

package main

/*
#include <stdlib.h>
#include "window_darwin.h"
*/
import "C"

import (
	"os/exec"
	"strings"
	"tongtu/internal/tray"
	"unsafe"
)

// 托盘菜单里的错误提示与装证书确认也走原生 NSAlert：否则同一次操作从面板
// 点用 AppKit、从菜单点点出 osascript，观感会不一致。
func init() { tray.SetHostAlert(nativeAlert{}) }

type nativeAlert struct{}

func (nativeAlert) Notify(title, msg string) { messageBox(title, msg, mbOK|mbIconError) }

func (nativeAlert) Confirm(title, msg string) bool {
	return messageBox(title, msg, mbYesNo|mbIconQuestion) == messageBoxYes
}

// messageBox 优先用 AppKit 原生 NSAlert：它和玻璃面板同一套外观，也不会
// 额外拉起 osascript 进程。界面主循环还没起来时（例如启动早期的证书询问）
// 退回 osascript，避免在主线程尚未就绪时阻塞。
func messageBox(title, msg string, flags uint32) int32 {
	if C.tt_ui_ready() != 0 {
		return nativeMessageBox(title, msg, flags)
	}
	return osascriptMessageBox(title, msg, flags)
}

func nativeMessageBox(title, msg string, flags uint32) int32 {
	cTitle, cMsg := C.CString(title), C.CString(msg)
	defer C.free(unsafe.Pointer(cTitle))
	defer C.free(unsafe.Pointer(cMsg))
	yesNo := C.int(0)
	if flags&mbYesNo == mbYesNo {
		yesNo = 1
	}
	style := C.int(0) // 0=警告，1=错误，2=信息
	switch {
	case flags&mbIconError != 0:
		style = 1
	case flags&mbIconInformation != 0:
		style = 2
	}
	return int32(C.tt_alert(cTitle, cMsg, yesNo, style))
}

func osascriptMessageBox(title, msg string, flags uint32) int32 {
	yesNo := (flags & mbYesNo) == mbYesNo
	t, m := escapeOSAScript(title), escapeOSAScript(msg)
	if yesNo {
		script := `display dialog "` + m + `" with title "` + t + `" buttons {"取消", "确定"} default button "确定" cancel button "取消"`
		out, err := exec.Command("osascript", "-e", script).CombinedOutput()
		if err == nil && strings.Contains(string(out), "确定") {
			return messageBoxYes
		}
		return 0
	}
	script := `display alert "` + t + `" message "` + m + `"`
	_ = exec.Command("osascript", "-e", script).Run()
	return 1
}

func escapeOSAScript(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return s
}
