//go:build darwin || linux

package sysproxy

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"tongtu/internal/config"
)

// ErrUnsupported 表示当前环境不支持系统代理接管。
var ErrUnsupported = errors.New("当前环境不支持系统代理接管")

// ErrStateCorrupt 表示代理状态文件损坏。
var ErrStateCorrupt = errors.New("系统代理状态文件已损坏")

// ErrHeldByPeer 表示系统代理正被另一个仍在运行的通途实例持有。
var ErrHeldByPeer = errors.New("系统代理正被另一个仍在运行的通途实例持有")

// Values 保存系统代理状态快照（字段形状与 Windows 版一致，Extra 保存平台明细）。
type Values struct {
	ProxyEnable   *uint           `json:"proxy_enable,omitempty"`
	ProxyServer   *string         `json:"proxy_server,omitempty"`
	ProxyOverride *string         `json:"proxy_override,omitempty"`
	Extra         json.RawMessage `json:"extra,omitempty"`
}

// Outcome 说明 Disable 实际做了什么。
type Outcome int

const (
	Restored Outcome = iota
	NotHeld
	DisabledDeadProxy
)

type stateFile struct {
	Saved   Values    `json:"saved"`
	Addr    string    `json:"addr"`
	SavedAt time.Time `json:"saved_at"`
}

var opMu sync.Mutex

// StatePath 返回崩溃恢复状态文件路径。
func StatePath() string {
	return filepath.Join(config.Dir(), "sysproxy.json")
}

// SavedAddr 返回状态文件里记录的接管地址。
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

// Active 报告当前是否存在未清理的代理接管状态文件。
func Active() bool {
	_, err := os.Stat(StatePath())
	return err == nil
}

// LiveState 返回当前系统代理的实时状态。
func LiveState() (*Values, error) {
	opMu.Lock()
	defer opMu.Unlock()
	return platformReadValues()
}

// Held 报告系统代理当前是否仍指向 addr。
func Held(addr string) (bool, error) {
	if addr == "" {
		return false, nil
	}
	opMu.Lock()
	defer opMu.Unlock()
	live, err := platformReadValues()
	if err != nil {
		return false, err
	}
	return heldIn(live, addr), nil
}

// Enable 将系统代理指向 addr，并保存原值以便退出或崩溃后还原。
func Enable(addr string) (*Values, error) {
	opMu.Lock()
	defer opMu.Unlock()
	prev, err := platformReadValues()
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
	if err := platformEnable(addr, prev); err != nil {
		if rerr := platformRestore(prev); rerr != nil {
			return nil, fmt.Errorf("设置系统代理失败: %w（回滚也失败: %v，状态文件已保留）", err, rerr)
		}
		_ = os.Remove(StatePath())
		return nil, fmt.Errorf("设置系统代理失败: %w", err)
	}
	return prev, nil
}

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
			return NotHeld, nil
		case errors.Is(serr, ErrStateCorrupt):
			return disableCorruptState()
		default:
			return NotHeld, serr
		}
	}
	if serr != nil {
		st = nil
	}
	live, lerr := platformReadValues()
	if lerr == nil && !heldIn(live, heldAddr) {
		if st != nil && !heldIn(live, st.Addr) {
			_ = os.Remove(StatePath())
		}
		return NotHeld, nil
	}
	if err := platformRestore(saved); err != nil {
		return NotHeld, fmt.Errorf("还原系统代理失败: %w", err)
	}
	if st != nil && st.Addr == heldAddr {
		_ = os.Remove(StatePath())
	}
	return Restored, nil
}

// Retarget 在仍持有系统代理的前提下把代理地址切到新端口。
func Retarget(addr string) (bool, error) {
	opMu.Lock()
	defer opMu.Unlock()
	st, err := readState(StatePath())
	if err != nil {
		return false, err
	}
	live, err := platformReadValues()
	if err != nil {
		return false, err
	}
	if !heldIn(live, st.Addr) {
		return false, nil
	}
	if st.Addr == addr {
		return true, nil
	}
	if err := platformEnable(addr, &st.Saved); err != nil {
		return false, err
	}
	st.Addr = addr
	st.SavedAt = time.Now()
	if err := writeState(StatePath(), *st); err != nil {
		return true, err
	}
	return true, nil
}

func disableCorruptState() (Outcome, error) {
	live, err := platformReadValues()
	if err != nil {
		return NotHeld, fmt.Errorf("%w：且读不到当前系统代理设置: %v", ErrStateCorrupt, err)
	}
	if live.ProxyEnable == nil || *live.ProxyEnable == 0 || live.ProxyServer == nil {
		_ = os.Remove(StatePath())
		return NotHeld, nil
	}
	host, _, herr := net.SplitHostPort(*live.ProxyServer)
	if herr != nil || (host != "127.0.0.1" && host != "localhost" && host != "::1") {
		return NotHeld, nil
	}
	if addrListening(*live.ProxyServer) {
		return NotHeld, nil
	}
	off := uint(0)
	if err := platformRestore(&Values{ProxyEnable: &off}); err != nil {
		return NotHeld, err
	}
	_ = os.Remove(StatePath())
	return DisabledDeadProxy, nil
}

func heldIn(v *Values, addr string) bool {
	if v == nil || addr == "" || v.ProxyEnable == nil || *v.ProxyEnable == 0 || v.ProxyServer == nil {
		return false
	}
	return *v.ProxyServer == addr
}

func peerHoldsSystemProxy(live *Values, st *stateFile, myAddr string, listening func(string) bool) bool {
	if st == nil || st.Addr == "" || st.Addr == myAddr {
		return false
	}
	return heldIn(live, st.Addr) && listening(st.Addr)
}

func addrListening(addr string) bool {
	c, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

func readState(path string) (*stateFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var sf stateFile
	if err := json.Unmarshal(data, &sf); err != nil || sf.Addr == "" {
		return nil, ErrStateCorrupt
	}
	return &sf, nil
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

func ptr[T any](v T) *T { return &v }
