//go:build windows

package tray

import (
	"golang.org/x/sys/windows"
	"os/exec"
	"syscall"
	"tongtu/internal/mitm"
	"unsafe"
)

var (
	user32      = windows.NewLazySystemDLL("user32.dll")
	procMsgBoxW = user32.NewProc("MessageBoxW")
)

func openPath(path string) error {
	cmd := exec.Command("cmd", "/c", "start", "", path)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

func openInNotepad(path string) error {
	return exec.Command("notepad.exe", path).Start()
}

func openLocation(path string) error {
	cmd := exec.Command("explorer", "/select,"+path)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}

// EnsureCert 确保根证书已安装；未安装时先询问用户。托盘菜单与窗口/面板的
// 「无 SNI 反代」开关共用这一个入口，macOS 上询问走宿主注入的原生 NSAlert。
func EnsureCert(dir string) (bool, error) {
	const (
		mbYesNo         = 0x4
		mbIconQuestion  = 0x20
		mbSetForeground = 0x10000
		mbTopMost       = 0x40000
	)
	return mitm.EnsureInstalled(dir, func(prompt string) bool {
		msg := prompt + "\n\n是否现在安装？"
		if HostAlert != nil {
			return HostAlert.Confirm("通途 Tongtu — 安装根证书", msg)
		}
		return messageBoxYesNo("通途 Tongtu — 安装根证书", msg,
			mbYesNo|mbIconQuestion|mbSetForeground|mbTopMost)
	})
}

func messageBoxYesNo(title, msg string, flags uint32) bool {
	t, err1 := windows.UTF16PtrFromString(title)
	m, err2 := windows.UTF16PtrFromString(msg)
	if err1 != nil || err2 != nil {
		return false
	}
	const idYes = 6
	r, _, _ := procMsgBoxW.Call(0,
		uintptr(unsafe.Pointer(m)),
		uintptr(unsafe.Pointer(t)),
		uintptr(flags))
	return int32(r) == idYes
}

func notifyError(title, msg string) {
	if HostAlert != nil {
		HostAlert.Notify(title, msg)
		return
	}
	t, err1 := windows.UTF16PtrFromString(title)
	m, err2 := windows.UTF16PtrFromString(msg)
	if err1 != nil || err2 != nil {
		return
	}
	const (
		mbOK            = 0x0
		mbIconWarning   = 0x30
		mbSetForeground = 0x10000
		mbTopMost       = 0x40000
	)
	procMsgBoxW.Call(0,
		uintptr(unsafe.Pointer(m)),
		uintptr(unsafe.Pointer(t)),
		uintptr(mbOK|mbIconWarning|mbSetForeground|mbTopMost))
}
