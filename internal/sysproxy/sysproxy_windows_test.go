//go:build windows

package sysproxy

import (
	"strings"
	"testing"
)

func TestMergeBypassKeepsUserEntries(t *testing.T) {
	existing := "*.corp.local;10.*"
	got := mergeBypass(&existing)
	for _, want := range append([]string{"*.corp.local", "10.*"}, requiredBypass...) {
		if !strings.Contains(got, want) {
			t.Errorf("合并结果缺少 %q: %q", want, got)
		}
	}
}

func TestMergeBypassDedupes(t *testing.T) {
	existing := "localhost;intranet"
	got := mergeBypass(&existing)
	if n := strings.Count(got, "localhost"); n != 1 {
		t.Errorf("localhost 应只出现一次，实际 %d 次: %q", n, got)
	}
	if !strings.Contains(got, "intranet") {
		t.Errorf("用户条目丢失: %q", got)
	}
}

func TestMergeBypassAllPresent(t *testing.T) {
	existing := "localhost;127.0.0.1;::1;<local>;intranet"
	if got := mergeBypass(&existing); got != existing {
		t.Errorf("已含必需项时不应改动列表: got %q want %q", got, existing)
	}
}

func TestMergeBypassNil(t *testing.T) {
	if got := mergeBypass(nil); got != "localhost;127.0.0.1;::1;<local>" {
		t.Errorf("无原值时应用内置列表: %q", got)
	}
}

func TestSplitBypass(t *testing.T) {
	got := splitBypass(" a ; ;b;;")
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Errorf("拆分结果错误: %#v", got)
	}
}
