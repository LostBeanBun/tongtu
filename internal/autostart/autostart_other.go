//go:build !windows && !darwin && !linux

// Package autostart 在非 Windows 平台上不提供开机自启。
package autostart

import "errors"

var errUnsupported = errors.New("开机自启仅支持 Windows")

// EnableRun 在非 Windows 平台返回不支持。
func EnableRun(string) error { return errUnsupported }

// DisableRun 在非 Windows 平台为空实现。
func DisableRun() error { return nil }

// RunCommand 在非 Windows 平台返回空。
func RunCommand() (string, error) { return "", nil }

// SetRunOnce 在非 Windows 平台返回不支持。
func SetRunOnce(string) error { return errUnsupported }

// ClearRunOnce 在非 Windows 平台为空实现。
func ClearRunOnce() error { return nil }

// RunOnceCommand 在非 Windows 平台返回空。
func RunOnceCommand() (string, error) { return "", nil }
