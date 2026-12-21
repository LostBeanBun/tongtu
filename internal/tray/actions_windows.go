//go:build windows

package tray

import (
	"fmt"
	"golang.org/x/sys/windows"
	"os/exec"
	"tongtu/internal/mitm"
	"unsafe"
)

var (
	user32            = windows.NewLazySystemDLL("user32.dll")
	shell32           = windows.NewLazySystemDLL("shell32.dll")
	procMsgBoxW       = user32.NewProc("MessageBoxW")
	procShellExecuteW = shell32.NewProc("ShellExecuteW")
)

func openPath(path string) error {
	verb, err := windows.UTF16PtrFromString("open")
	if err != nil {
		return err
	}
	target, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	const swShowNormal = 1
	r, _, callErr := procShellExecuteW.Call(
		0,
		uintptr(unsafe.Pointer(verb)),
		uintptr(unsafe.Pointer(target)),
		0,
		0,
		swShowNormal,
	)
	if r <= 32 {
		if callErr != nil && callErr != windows.ERROR_SUCCESS {
			return fmt.Errorf("打开 %s 失败: %w", path, callErr)
		}
		return fmt.Errorf("打开 %s 失败（ShellExecute 错误码 %d）", path, r)
	}
	return nil
}

func openInNotepad(path string) error {
	cmd := exec.Command("notepad.exe", path)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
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
		if a := getHostAlert(); a != nil {
			return a.Confirm("通途 Tongtu — 安装根证书", msg)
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
	if a := getHostAlert(); a != nil {
		a.Notify(title, msg)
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
