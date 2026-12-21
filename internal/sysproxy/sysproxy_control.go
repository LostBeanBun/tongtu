//go:build darwin || linux || windows

package sysproxy

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"tongtu/internal/config"
)

// opMu 串行化「读原始设置 → 改动 → 落盘」这些多步操作，避免并发把状态文件写乱。
var (
	opMu       sync.Mutex
	liveCache  *Values
	liveCached time.Time
)

const liveCacheTTL = 5 * time.Second

func readLiveCachedLocked() (*Values, error) {
	if liveCache != nil && time.Since(liveCached) < liveCacheTTL {
		return liveCache, nil
	}
	v, err := platformReadValues()
	if err != nil {
		return nil, err
	}
	liveCache = v
	liveCached = time.Now()
	return v, nil
}

func invalidateLiveCacheLocked() {
	liveCache = nil
	liveCached = time.Time{}
}

// StatePath 返回崩溃恢复状态文件路径。
func StatePath() string {
	return filepath.Join(config.Dir(), "sysproxy.json")
}

// Active 报告当前是否存在未清理的代理接管状态文件。
func Active() bool {
	_, err := os.Stat(StatePath())
	return err == nil
}

// LiveState 返回系统代理的实时状态（短 TTL 缓存，避免高频轮询反复拉起系统命令）。
func LiveState() (*Values, error) {
	opMu.Lock()
	defer opMu.Unlock()
	return readLiveCachedLocked()
}

// Held 报告系统代理当前是否仍指向 addr。
func Held(addr string) (bool, error) {
	if addr == "" {
		return false, nil
	}
	opMu.Lock()
	defer opMu.Unlock()
	live, err := readLiveCachedLocked()
	if err != nil {
		return false, err
	}
	return heldIn(live, addr), nil
}

func heldIn(v *Values, addr string) bool {
	return v != nil && addr != "" &&
		v.ProxyEnable != nil && *v.ProxyEnable == 1 &&
		v.ProxyServer != nil && *v.ProxyServer == addr
}

// Enable 将系统代理指向 addr，并保存原值以便退出或崩溃后还原。
func Enable(addr string) (*Values, error) {
	opMu.Lock()
	defer opMu.Unlock()
	invalidateLiveCacheLocked()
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
	invalidateLiveCacheLocked()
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
	removeCorrupt := false
	if serr != nil {
		if errors.Is(serr, ErrStateCorrupt) {
			removeCorrupt = true
		}
		st = nil
	}
	live, lerr := platformReadValues()
	act := planDisable(st, saved, heldAddr, live, lerr == nil)
	if act.next != nil {
		if err := platformRestore(act.next); err != nil {
			return NotHeld, fmt.Errorf("还原系统代理失败: %w", err)
		}
	}
	if act.removeState || removeCorrupt {
		_ = os.Remove(StatePath())
	}
	return act.outcome, nil
}

type disableAction struct {
	outcome     Outcome
	next        *Values // nil = 不改动系统设置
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

// Retarget 在代理监听地址变化时，把系统代理从旧地址改到 addr。
func Retarget(addr string) (bool, error) {
	opMu.Lock()
	defer opMu.Unlock()
	invalidateLiveCacheLocked()
	if addr == "" {
		return false, nil
	}
	st, err := readState(StatePath())
	if err != nil {
		return false, nil
	}
	live, err := platformReadValues()
	if err != nil {
		return false, err
	}
	if !heldIn(live, st.Addr) {
		return false, nil
	}
	if st.Addr == addr {
		return false, nil
	}
	next, changed := retargetPlan(st, live, addr)
	if !changed {
		return false, nil
	}
	oldAddr, oldSavedAt := st.Addr, st.SavedAt
	st.Addr, st.SavedAt = addr, time.Now()
	if err := writeState(StatePath(), *st); err != nil {
		return false, fmt.Errorf("更新代理状态文件失败: %w", err)
	}
	if err := platformRetarget(addr, live, next); err != nil {
		st.Addr, st.SavedAt = oldAddr, oldSavedAt
		_ = writeState(StatePath(), *st)
		_ = platformRestore(live)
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

func isLoopbackHost(host string) bool {
	switch strings.ToLower(host) {
	case "localhost", "::1":
		return true
	default:
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
}

// addrListening 判断本机代理地址是否仍在监听（只接受回环地址）。
func addrListening(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || !isLoopbackHost(host) {
		return false
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// deadLocalProxy 判断当前系统代理是否指向一个已无人监听的本机回环地址。
func deadLocalProxy(v *Values) bool {
	if v == nil || v.ProxyEnable == nil || *v.ProxyEnable != 1 || v.ProxyServer == nil {
		return false
	}
	addr := strings.TrimSpace(*v.ProxyServer)
	if addr == "" || strings.ContainsAny(addr, ";=") {
		return false
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" || !isLoopbackHost(host) {
		return false
	}
	return !addrListening(net.JoinHostPort(host, port))
}
