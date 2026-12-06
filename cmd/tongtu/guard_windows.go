//go:build windows

package main

import (
	"errors"
	"golang.org/x/sys/windows"
	"io"
	"os/exec"
	"syscall"
	"time"
	"unsafe"
)

const (
	createNoWindow         = 0x08000000
	createBreakawayFromJob = 0x01000000
)

func attachGuardPipe(*exec.Cmd) (io.Closer, io.Closer) { return nil, nil }

func inJobObject() bool {
	var in int32
	r, _, _ := kernel32.NewProc("IsProcessInJob").Call(
		uintptr(windows.CurrentProcess()),
		0,
		uintptr(unsafe.Pointer(&in)))
	return r != 0 && in != 0
}

const stillActive = 259

func guardSysProcAttr(breakaway bool) *syscall.SysProcAttr {
	flags := uint32(createNoWindow)
	if breakaway {
		flags |= createBreakawayFromJob
	}
	return &syscall.SysProcAttr{CreationFlags: flags, HideWindow: true}
}

var waitPollInterval = 500 * time.Millisecond

var openForWait = func(pid int) (windows.Handle, error) {
	return windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
}

var aliveForWait = processAlive

func waitProcessExit(pid int) bool {
	if pid <= 0 {
		return false
	}
	if h, err := openForWait(pid); err == nil {
		defer windows.CloseHandle(h)
		if _, werr := windows.WaitForSingleObject(h, windows.INFINITE); werr == nil {
			return true
		}
	}
	if !aliveForWait(pid) {
		return false
	}
	for aliveForWait(pid) {
		time.Sleep(waitPollInterval)
	}
	return true
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return !errors.Is(err, windows.ERROR_INVALID_PARAMETER)
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return true
	}
	return code == stillActive
}
