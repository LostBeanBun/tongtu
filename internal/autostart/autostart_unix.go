//go:build darwin || linux

package autostart

import (
	"errors"
	"os"
)

// 开机自启与登录自愈在各平台只是「写哪个文件、怎么读回来」不同：
// 这里统一入口与流程，平台文件只提供路径、安装、卸载、读取四个钩子。

// removeIfExists 删除文件，不存在时视为成功。
func removeIfExists(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// EnableRun 写入登录自启项。
func EnableRun(cmdLine string) error {
	path, label, err := runEntry()
	if err != nil {
		return err
	}
	return installEntry(path, label, cmdLine)
}

// DisableRun 移除开机自启项（不存在时无操作）。
func DisableRun() error {
	path, label, err := runEntry()
	if err != nil {
		return err
	}
	return removeEntry(path, label)
}

// RunCommand 读取当前开机自启命令（未设置返回空串）。
func RunCommand() (string, error) {
	path, _, err := runEntry()
	if err != nil {
		return "", err
	}
	return readEntryCmd(path)
}

// SetRunOnce 登记登录自愈项（值相同时跳过写入）。
func SetRunOnce(cmdLine string) error {
	path, label, err := recoverEntry()
	if err != nil {
		return err
	}
	if cur, err := readEntryCmd(path); err == nil && cur == cmdLine {
		return nil
	}
	return installEntry(path, label, cmdLine)
}

// ClearRunOnce 移除登录自愈项。
func ClearRunOnce() error {
	path, label, err := recoverEntry()
	if err != nil {
		return err
	}
	return removeEntry(path, label)
}

// RunOnceCommand 读取登录自愈命令。
func RunOnceCommand() (string, error) {
	path, _, err := recoverEntry()
	if err != nil {
		return "", err
	}
	return readEntryCmd(path)
}
