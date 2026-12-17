//go:build darwin

package sysproxy

import (
	"errors"
	"strings"
	"testing"
)

func TestPlatformEnableRejectsPartialServiceUpdate(t *testing.T) {
	old := runNetworksetup
	t.Cleanup(func() { runNetworksetup = old })
	calls := 0
	runNetworksetup = func(args ...string) ([]byte, error) {
		calls++
		if strings.Join(args, " ") == "-setsecurewebproxystate Wi-Fi on" {
			return []byte("denied"), errors.New("denied")
		}
		return nil, nil
	}
	prev := &Values{Extra: []byte(`[{"service":"Wi-Fi"},{"service":"USB Ethernet"}]`)}
	err := platformEnable("127.0.0.1:19180", prev)
	if err == nil || !strings.Contains(err.Error(), "1/2") {
		t.Fatalf("partial update error = %v, calls=%d", err, calls)
	}
}

func TestPlatformRestoreReportsStateFailure(t *testing.T) {
	old := runNetworksetup
	t.Cleanup(func() { runNetworksetup = old })
	runNetworksetup = func(args ...string) ([]byte, error) {
		if strings.Contains(strings.Join(args, " "), "-setwebproxystate Wi-Fi") {
			return []byte("denied"), errors.New("denied")
		}
		return nil, nil
	}
	target := &Values{Extra: []byte(`[{"service":"Wi-Fi","web_enabled":true,"web_server":"proxy.example","web_port":"8080"}]`)}
	if err := platformRestore(target); err == nil {
		t.Fatal("expected restore error")
	}
}

func TestPlatformRetargetAppliesNewAddr(t *testing.T) {
	old := runNetworksetup
	t.Cleanup(func() { runNetworksetup = old })
	var seen []string
	runNetworksetup = func(args ...string) ([]byte, error) {
		seen = append(seen, strings.Join(args, " "))
		return nil, nil
	}
	live := &Values{Extra: []byte(`[{"service":"Wi-Fi","web_enabled":true,"web_server":"127.0.0.1","web_port":"19180","bypass":["localhost"]}]`)}
	next := &Values{ProxyEnable: ptr(uint(1)), ProxyServer: ptr("127.0.0.1:19189"), Extra: live.Extra}
	if err := platformRetarget("127.0.0.1:19189", live, next); err != nil {
		t.Fatalf("platformRetarget failed: %v", err)
	}
	joined := strings.Join(seen, "\n")
	if !strings.Contains(joined, "-setwebproxy Wi-Fi 127.0.0.1 19189") ||
		!strings.Contains(joined, "-setsecurewebproxy Wi-Fi 127.0.0.1 19189") {
		t.Fatalf("platformRetarget 未把新端口写入 networksetup:\n%s", joined)
	}
}
