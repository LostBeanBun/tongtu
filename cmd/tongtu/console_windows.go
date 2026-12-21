//go:build windows

package main

import (
	"golang.org/x/sys/windows"
	"os"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	ctrlCloseEvent    = 2
	ctrlLogoffEvent   = 5
	ctrlShutdownEvent = 6
)

var (
	kernel32                  = windows.NewLazySystemDLL("kernel32.dll")
	procAttachConsole         = kernel32.NewProc("AttachConsole")
	procSetConsoleCtrlHandler = kernel32.NewProc("SetConsoleCtrlHandler")
	procFreeConsole           = kernel32.NewProc("FreeConsole")
	procGetConsoleProcessList = kernel32.NewProc("GetConsoleProcessList")
	consoleClose              func()
	consoleGone               atomic.Bool
)

// ensureConsole 在 -H windowsgui 编译产物以 CLI 子命令方式从终端启动时挂载父进程控制台并重绑标准流，
// 使 tongtu status / version / test / config / stop 在 PowerShell / cmd 中正常输出；
// 双击或无子命令启动 GUI 托盘模式时不附加控制台，避免任何终端黑框干扰。
func ensureConsole() {
	if !shouldAttachParentConsole(os.Args[1:]) {
		return
	}
	if consoleAttached() {
		return
	}
	// 如果父进程已将 stdout 重定向到管道或文件，不覆盖重定向句柄。
	if _, err := os.Stdout.Stat(); err == nil {
		return
	}
	const attachParentProcess = ^uintptr(0) // (DWORD)-1
	if r, _, _ := procAttachConsole.Call(attachParentProcess); r == 0 {
		return
	}
	if out, err := os.OpenFile("CONOUT$", os.O_WRONLY, 0); err == nil {
		os.Stdout = out
		os.Stderr = out
	}
	if in, err := os.OpenFile("CONIN$", os.O_RDONLY, 0); err == nil {
		os.Stdin = in
	}
}

func shouldAttachParentConsole(args []string) bool {
	if len(args) == 0 {
		return false
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-h" || a == "--help" || a == "--no-tray" {
			return true
		}
		if a == "--config" {
			i++ // 跳过 --config 后的路径值参数，避免误判为子命令
			continue
		}
		if len(a) > 0 && a[0] != '-' {
			// 带子命令（status / stop / test / version / config / cert / autostart / pause / resume / reload / pac 等）；
			// 仅 start 与内部后台命令 __guard / __recover 不需要主动挂载控制台。
			return a != "start" && a != guardSubcommand && a != recoverSubcommand
		}
	}
	return false
}

func consoleAvailable() bool {
	if consoleGone.Load() {
		return false
	}
	if consoleAttached() {
		return true
	}
	_, err := os.Stdout.Stat() // 被父进程重定向到管道 / 文件时也算可用
	return err == nil
}

func consoleAttached() bool {
	var pids [2]uint32
	r, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), 2)
	return r > 0
}

func detachConsole() bool {
	if consoleGone.Load() {
		return false
	}
	if !consoleAttached() {
		consoleGone.Store(true)
		return false
	}
	r, _, _ := procFreeConsole.Call()
	consoleGone.Store(true)
	return r != 0
}

const (
	mbOK              = 0x00000000
	mbIconError       = 0x00000010
	mbIconInformation = 0x00000040
	mbYesNo           = 0x00000004
	mbIconQuestion    = 0x00000020
	mbSetForeground   = 0x00010000
	mbTopMost         = 0x00040000
	messageBoxYes     = 6
)

func messageBox(title, text string, flags uint32) int32 {
	procMessageBoxW := user32.NewProc("MessageBoxW")
	titlePtr, _ := windows.UTF16PtrFromString(title)
	textPtr, _ := windows.UTF16PtrFromString(text)
	r, _, _ := procMessageBoxW.Call(0,
		uintptr(unsafe.Pointer(textPtr)), uintptr(unsafe.Pointer(titlePtr)), uintptr(flags))
	return int32(r)
}

func installConsoleCloseHandler(fn func()) {
	consoleClose = fn
	cb := syscall.NewCallback(func(ctrlType uint32) uintptr {
		if consoleCtrlIsClose(ctrlType) {
			if consoleClose != nil {
				consoleClose()
			}
			time.Sleep(3 * time.Second)
			return 1 // 已处理
		}
		return 0 // 其余事件（Ctrl+C / Ctrl+Break）交给默认处理
	})
	procSetConsoleCtrlHandler.Call(cb, 1)
}

func consoleCtrlIsClose(ctrlType uint32) bool {
	switch ctrlType {
	case ctrlCloseEvent, ctrlLogoffEvent, ctrlShutdownEvent:
		return true
	}
	return false
}
