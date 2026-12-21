//go:build darwin || linux

package sysproxy

import (
	"fmt"
	"os"
)

// disableCorruptState 处理「状态文件损坏」：只有当前系统代理指向已无人监听的本机回环端口时，
// 才把代理关掉，至少别让网络瘫着。
func disableCorruptState() (Outcome, error) {
	live, err := platformReadValues()
	if err != nil {
		return NotHeld, fmt.Errorf("%w：且读不到当前系统代理设置: %v", ErrStateCorrupt, err)
	}
	if !deadLocalProxy(live) {
		_ = os.Remove(StatePath())
		return NotHeld, nil
	}
	off := uint(0)
	if err := platformRestore(&Values{ProxyEnable: &off}); err != nil {
		return NotHeld, err
	}
	_ = os.Remove(StatePath())
	return DisabledDeadProxy, nil
}
