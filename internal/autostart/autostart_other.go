//go:build !windows && !darwin && !linux

// Package autostart 在不支持的平台上不提供开机自启。
package autostart

import "errors"

var errUnsupported = errors.New("当前平台暂不支持开机自启")

// EnableRun 在不支持的平台返回不支持。
func EnableRun(string) error { return errUnsupported }

// DisableRun 在不支持的平台为空实现。
func DisableRun() error { return nil }

// RunCommand 在不支持的平台返回空。
func RunCommand() (string, error) { return "", nil }

// SetRunOnce 在不支持的平台返回不支持。
func SetRunOnce(string) error { return errUnsupported }

// ClearRunOnce 在不支持的平台为空实现。
func ClearRunOnce() error { return nil }

// RunOnceCommand 在不支持的平台返回空。
func RunOnceCommand() (string, error) { return "", nil }
