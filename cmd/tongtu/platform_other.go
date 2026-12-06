//go:build !windows

package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func ensureConsole() bool {
	_, err := os.Stdout.Stat()
	return err == nil
}

func consoleAvailable() bool {
	_, err := os.Stdout.Stat()
	return err == nil
}

func detachConsole() bool { return false }

func consoleAttached() bool { return true }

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

func guardSysProcAttr(bool) *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

func attachGuardPipe(cmd *exec.Cmd) (io.Closer, io.Closer) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil
	}
	cmd.Stdin = r
	return r, w
}

func waitProcessExit(pid int) bool {
	if fi, err := os.Stdin.Stat(); err == nil && (fi.Mode()&os.ModeNamedPipe) != 0 {
		var buf [1]byte
		for {
			if _, err := os.Stdin.Read(buf[:]); err != nil {
				return true
			}
		}
	}
	if !processAlive(pid) {
		return false
	}
	for processAlive(pid) {
		time.Sleep(500 * time.Millisecond)
	}
	return true
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

func inJobObject() bool { return false }

func setSessionEndHandler(func())        {}
func setPowerResumeHandler(func(string)) {}
func setDPIAware()                       {}
func enableDarkMenus()                   {}
