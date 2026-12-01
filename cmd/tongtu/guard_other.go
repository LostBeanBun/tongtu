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

// guardSysProcAttr 让监护进程脱离当前终端会话，避免关掉终端时连带被杀。
func guardSysProcAttr(bool) *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }

// attachGuardPipe 在 Unix 上通过匿名管道感知主进程退出（即使被 SIGKILL 强杀也会立刻收到 EOF）。
func attachGuardPipe(cmd *exec.Cmd) (io.Closer, io.Closer) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, nil
	}
	cmd.Stdin = r
	return r, w
}

// waitProcessExit 等待主进程退出。
//
// 优先阻塞读取主进程继承下来的匿名管道（主进程崩溃或 SIGKILL 时内核立刻关闭写端，
// 零延迟且无 PID 复用风险）；若未继承管道则退化为轮询 processAlive。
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

// processAlive 判断进程是否还活着。
func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// signal 0 不发送信号，只做存在性检查；EPERM 说明进程存在但属于别的用户。
	err = p.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, syscall.EPERM)
}

// inJobObject 非 Windows 平台没有作业对象。
func inJobObject() bool { return false }
