//go:build windows

// Package sysproxy 负责接管/还原 Windows 系统代理设置（HKCU 注册表）。
package sysproxy

import (
	"fmt"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"net"
	"os"
	"strings"
	"time"
)

var requiredBypass = []string{"localhost", "127.0.0.1", "::1", "<local>"}

const regPath = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

var wininet = windows.NewLazySystemDLL("wininet.dll")

func broadcast() {
	optChanged := wininet.NewProc("InternetSetOptionW")
	optChanged.Call(0, 39, 0, 0)
	optChanged.Call(0, 37, 0, 0)
}

func platformReadValues() (*Values, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, regPath, registry.QUERY_VALUE)
	if err != nil {
		return nil, fmt.Errorf("打开注册表 %s: %w", regPath, err)
	}
	defer k.Close()
	v := &Values{}
	if enable, _, err := k.GetIntegerValue("ProxyEnable"); err == nil {
		x := uint(enable)
		v.ProxyEnable = &x
	}
	if s, _, err := k.GetStringValue("ProxyServer"); err == nil {
		v.ProxyServer = &s
	}
	if s, _, err := k.GetStringValue("ProxyOverride"); err == nil {
		v.ProxyOverride = &s
	}
	return v, nil
}

func platformRestore(v *Values) error {
	k, err := registry.OpenKey(registry.CURRENT_USER, regPath, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("打开注册表（需要写权限）: %w", err)
	}
	defer k.Close()
	if v.ProxyEnable != nil {
		if err := k.SetDWordValue("ProxyEnable", uint32(*v.ProxyEnable)); err != nil {
			return err
		}
	} else {
		_ = k.DeleteValue("ProxyEnable")
	}
	if v.ProxyServer != nil {
		if err := k.SetStringValue("ProxyServer", *v.ProxyServer); err != nil {
			return err
		}
	} else {
		_ = k.DeleteValue("ProxyServer")
	}
	if v.ProxyOverride != nil {
		if err := k.SetStringValue("ProxyOverride", *v.ProxyOverride); err != nil {
			return err
		}
	} else {
		_ = k.DeleteValue("ProxyOverride")
	}
	broadcast()
	return nil
}

// platformEnable 写入「开启系统代理并指向 addr」的注册表值，同时补上本地回环例外。
func platformEnable(addr string, prev *Values) error {
	next := &Values{
		ProxyEnable:   ptr(uint(1)),
		ProxyServer:   ptr(addr),
		ProxyOverride: ptr(mergeBypass(prev.ProxyOverride)),
	}
	return platformRestore(next)
}

func platformRetarget(_ string, _, next *Values) error {
	return platformRestore(next)
}

func disableCorruptState() (Outcome, error) {
	live, err := platformReadValues()
	if err != nil {
		return NotHeld, fmt.Errorf("%w：且读不到当前系统代理设置: %v", ErrStateCorrupt, err)
	}
	if !deadLocalProxy(live) {
		return NotHeld, fmt.Errorf("%w：原值已不可恢复，且当前系统代理不像通途留下的（未改动）；"+
			"请检查「设置 → 网络和 Internet → 代理」", ErrStateCorrupt)
	}
	next := &Values{
		ProxyEnable:   ptr(uint(0)),
		ProxyServer:   live.ProxyServer,
		ProxyOverride: live.ProxyOverride,
	}
	if err := platformRestore(next); err != nil {
		return NotHeld, fmt.Errorf("%w：关闭失效的系统代理失败: %v", ErrStateCorrupt, err)
	}
	_ = os.Remove(StatePath())
	return DisabledDeadProxy, nil
}

func deadLocalProxy(v *Values) bool {
	if v == nil || v.ProxyEnable == nil || *v.ProxyEnable != 1 || v.ProxyServer == nil {
		return false
	}
	addr := strings.TrimSpace(*v.ProxyServer)
	if addr == "" || strings.ContainsAny(addr, ";=") {
		return false
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return false
	}
	switch strings.ToLower(host) {
	case "localhost", "::1":
	default:
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	conn, derr := net.DialTimeout("tcp", net.JoinHostPort(host, port), 300*time.Millisecond)
	if derr == nil {
		_ = conn.Close()
		return false // 有人监听：可能是用户自己的本地代理，别动
	}
	return true
}

func mergeBypass(existing *string) string {
	if existing == nil {
		return strings.Join(requiredBypass, ";")
	}
	out := splitBypass(*existing)
	have := make(map[string]bool, len(out)+len(requiredBypass))
	for _, e := range out {
		have[strings.ToLower(e)] = true
	}
	for _, e := range requiredBypass {
		if k := strings.ToLower(e); !have[k] {
			out = append(out, e)
			have[k] = true
		}
	}
	return strings.Join(out, ";")
}

func splitBypass(s string) []string {
	parts := strings.Split(s, ";")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
