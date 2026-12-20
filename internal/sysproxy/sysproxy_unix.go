//go:build darwin || linux

package sysproxy

import (
	"fmt"
	"net"
	"os"
)

// disableCorruptState 处理「状态文件损坏」：只有当前系统代理看起来像通途留下的、
// 且对应地址已无人监听时，才把代理关掉，至少别让网络瘫着。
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
		_ = os.Remove(StatePath())
		return NotHeld, nil
	}
	if addrListening(*live.ProxyServer) {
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
