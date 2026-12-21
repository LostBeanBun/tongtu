//go:build !windows && !(darwin && cgo)

package main

import "errors"

// 没有原生界面的平台（目前是 Linux）：保持托盘 + 控制台的用法。
// macOS 的原生玻璃面板在 window_darwin.go / window_darwin.m。

const hasLogWindow = false

func logDisplay() logSink { return nil }

var errNoLogWindow = errors.New("当前平台没有独立窗口")

func showLogWindow() error                      { return errNoLogWindow }
func trayLeftClick() error                      { return errNoLogWindow }
func prepareLogWindow() error                   { return errNoLogWindow }
func setWindowStatus(windowStatus)              {}
func setWindowActionsHook(func() windowActions) {}
func closeUIWindows()                           {}
