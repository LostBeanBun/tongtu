//go:build windows

// Package sysproxy 负责接管/还原 Windows 系统代理设置（HKCU 注册表）。
package sysproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var requiredBypass = []string{"localhost", "127.0.0.1", "::1", "<local>"}

const regPath = `Software\Microsoft\Windows\CurrentVersion\Internet Settings`

// Values 保存系统代理相关的注册表原值（指针区分“不存在”与“零值”）。
type Values struct {
	ProxyEnable   *uint   `json:"proxy_enable,omitempty"`
	ProxyServer   *string `json:"proxy_server,omitempty"`
	ProxyOverride *string `json:"proxy_override,omitempty"`
}

type stateFile struct {
	Saved   Values    `json:"saved"`
	Addr    string    `json:"addr"`
	SavedAt time.Time `json:"saved_at"`
}

var wininet = windows.NewLazySystemDLL("wininet.dll")

var opMu sync.Mutex

func broadcast() {
	optChanged := wininet.NewProc("InternetSetOptionW")
	optChanged.Call(0, 39, 0, 0)
	optChanged.Call(0, 37, 0, 0)
}

// StatePath 返回崩溃恢复状态文件路径。
func StatePath() string {
	base := os.Getenv("APPDATA")
	if base == "" {
		base = "."
	}
	return filepath.Join(base, "tongtu", "sysproxy.json")
}

// SavedAddr 返回状态文件里记录的接管地址（上一轮 Enable 写入的代理地址）。
func SavedAddr() (string, bool) {
	data, err := os.ReadFile(StatePath())
	if err != nil {
		return "", false
	}
	var sf stateFile
	if err := json.Unmarshal(data, &sf); err != nil || sf.Addr == "" {
		return "", false
	}
	return sf.Addr, true
}

func readValues() (*Values, error) {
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

func apply(v *Values) error {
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

func writeState(path string, sf stateFile) error {
	data, err := json.Marshal(sf)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Enable 将系统代理指向 addr，保存原值（同时落盘以便崩溃后恢复）。
func Enable(addr string) (*Values, error) {
	opMu.Lock()
	defer opMu.Unlock()
	prev, err := readValues()
	if err != nil {
		return nil, err
	}
	if st, rerr := readState(StatePath()); rerr == nil &&
		peerHoldsSystemProxy(prev, st, addr, addrListening) {
		return nil, fmt.Errorf("%w（代理地址 %s 仍在监听，多半是先启动的那个实例）", ErrHeldByPeer, st.Addr)
	}
	if err := os.MkdirAll(filepath.Dir(StatePath()), 0o755); err != nil {
		return nil, err
	}
	if err := writeState(StatePath(), stateFile{Saved: *prev, Addr: addr, SavedAt: time.Now()}); err != nil {
		return nil, fmt.Errorf("写入代理状态文件: %w", err)
	}
	bypass := mergeBypass(prev.ProxyOverride)
	next := &Values{
		ProxyEnable:   ptr(uint(1)),
		ProxyServer:   ptr(addr),
		ProxyOverride: ptr(bypass),
	}
	if err := apply(next); err != nil {
		if rerr := apply(prev); rerr != nil {
			return nil, fmt.Errorf("设置系统代理失败: %w（回滚也失败: %v，状态文件已保留）", err, rerr)
		}
		_ = os.Remove(StatePath())
		return nil, fmt.Errorf("设置系统代理失败: %w", err)
	}
	return prev, nil
}

// Outcome 说明 Disable 实际做了什么，调用方据此决定日志与提示。
type Outcome int

const (
	Restored Outcome = iota
	NotHeld
	DisabledDeadProxy
)

// ErrStateCorrupt 表示代理状态文件存在但内容无法解析——多半是断电 / 强杀正好落在写入途中。
// 此时原值已经找不回来，只能做「至少别让网络瘫着」的兜底（见 disableCorruptState）。
var ErrStateCorrupt = errors.New("系统代理状态文件已损坏")

// ErrHeldByPeer 表示系统代理此刻正被另一个仍活着的通途实例持有：本轮不接管。
var ErrHeldByPeer = errors.New("系统代理正被另一个仍在运行的通途实例持有")

// Disable 恢复系统代理。
func Disable(saved *Values, heldAddr string) (Outcome, error) {
	opMu.Lock()
	defer opMu.Unlock()
	st, serr := readState(StatePath())
	if saved == nil {
		switch {
		case serr == nil:
			saved, heldAddr = &st.Saved, st.Addr
		case os.IsNotExist(serr):
			return NotHeld, nil // 无待恢复状态
		case errors.Is(serr, ErrStateCorrupt):
			return disableCorruptState()
		default:
			return NotHeld, serr
		}
	}
	if serr != nil {
		st = nil
	}
	live, lerr := readValues()
	act := planDisable(st, saved, heldAddr, live, lerr == nil)
	if act.next != nil {
		if err := apply(act.next); err != nil {
			return NotHeld, fmt.Errorf("还原系统代理失败: %w", err)
		}
	}
	if act.removeState {
		_ = os.Remove(StatePath())
	}
	return act.outcome, nil
}

type disableAction struct {
	outcome     Outcome
	next        *Values // nil = 不动注册表
	removeState bool
}

func planDisable(st *stateFile, saved *Values, heldAddr string, live *Values, liveOK bool) disableAction {
	if !liveOK {
		return disableAction{outcome: Restored, next: saved, removeState: st != nil && st.Addr == heldAddr}
	}
	if !heldIn(live, heldAddr) {
		return disableAction{outcome: NotHeld, removeState: st != nil && !heldIn(live, st.Addr)}
	}
	return disableAction{
		outcome:     Restored,
		next:        saved,
		removeState: st != nil && st.Addr == heldAddr,
	}
}

func disableCorruptState() (Outcome, error) {
	live, err := readValues()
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
	if err := apply(next); err != nil {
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

func readState(path string) (*stateFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var st stateFile
	if err := json.Unmarshal(data, &st); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStateCorrupt, err)
	}
	return &st, nil
}

// Retarget 在代理监听地址变化时，把系统代理从旧地址改到 addr。
func Retarget(addr string) (bool, error) {
	opMu.Lock()
	defer opMu.Unlock()
	if addr == "" {
		return false, nil
	}
	st, err := readState(StatePath())
	if err != nil {
		return false, nil
	}
	live, err := readValues()
	if err != nil {
		return false, err
	}
	next, changed := retargetPlan(st, live, addr)
	if !changed {
		return false, nil
	}
	oldAddr := st.Addr
	st.Addr = addr
	if err := writeState(StatePath(), *st); err != nil {
		return false, fmt.Errorf("更新代理状态文件失败: %w", err)
	}
	if err := apply(next); err != nil {
		st.Addr = oldAddr
		_ = writeState(StatePath(), *st)
		_ = apply(live)
		return false, fmt.Errorf("更新系统代理地址失败: %w", err)
	}
	return true, nil
}

func retargetPlan(st *stateFile, live *Values, addr string) (*Values, bool) {
	if st == nil || live == nil || addr == "" || st.Addr == addr {
		return nil, false
	}
	if !heldIn(live, st.Addr) {
		return nil, false
	}
	next := *live
	next.ProxyServer = ptr(addr)
	return &next, true
}

// Held 报告系统代理是否仍由 addr 持有：注册表里代理是开着的，且地址就是 addr。
// 读注册表失败时返回错误（调用方应把它当作「无法判断」，而不是「已被接管」）。
func Held(addr string) (bool, error) {
	opMu.Lock()
	defer opMu.Unlock()
	v, err := readValues()
	if err != nil {
		return false, err
	}
	return heldIn(v, addr), nil
}

// LiveState 返回系统代理的当前注册表原值，供调用方给「没生效」归因
func LiveState() (*Values, error) {
	opMu.Lock()
	defer opMu.Unlock()
	return readValues()
}

func heldIn(v *Values, addr string) bool {
	return v != nil && addr != "" &&
		v.ProxyEnable != nil && *v.ProxyEnable == 1 &&
		v.ProxyServer != nil && *v.ProxyServer == addr
}

func peerHoldsSystemProxy(live *Values, st *stateFile, selfAddr string, listening func(string) bool) bool {
	return st != nil && st.Addr != "" && st.Addr != selfAddr &&
		heldIn(live, st.Addr) && listening(st.Addr)
}

func addrListening(addr string) bool {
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
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// Active 报告是否存在待恢复的代理状态文件。
func Active() bool {
	_, err := os.Stat(StatePath())
	return err == nil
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

func ptr[T any](v T) *T { return &v }
