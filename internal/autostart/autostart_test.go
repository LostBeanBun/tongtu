//go:build windows

package autostart

import (
	"fmt"
	"golang.org/x/sys/windows/registry"
	"testing"
	"time"
)

func TestCommandLine(t *testing.T) {
	got := CommandLine(`C:\Program Files\Tongtu\tongtu.exe`)
	want := `"C:\Program Files\Tongtu\tongtu.exe" start --hidden`
	if got != want {
		t.Fatalf("命令行 = %q，期望 %q", got, want)
	}
}

func TestRecoverCommand(t *testing.T) {
	got := RecoverCommand(`C:\Program Files\Tongtu\tongtu.exe`)
	want := `"C:\Program Files\Tongtu\tongtu.exe" __recover`
	if got != want {
		t.Fatalf("命令行 = %q，期望 %q", got, want)
	}
}

func TestRunValueRoundTrip(t *testing.T) {
	key := fmt.Sprintf(`Software\Tongtu\TestRunValue%d`, time.Now().UnixNano())
	t.Cleanup(func() { _ = registry.DeleteKey(registry.CURRENT_USER, key) })
	if got, err := readRunValue(key, runOnceValue); err != nil || got != "" {
		t.Fatalf("键不存在时应返回空串，得到 %q（err=%v）", got, err)
	}
	want := RecoverCommand(`C:\Program Files\Tongtu\tongtu.exe`)
	if err := writeRunValue(key, runOnceValue, want); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	if got, err := readRunValue(key, runOnceValue); err != nil || got != want {
		t.Fatalf("读回 = %q（err=%v），期望 %q", got, err, want)
	}
	if err := writeRunValue(key, runOnceValue, want); err != nil {
		t.Fatalf("重复写入失败: %v", err)
	}
	next := RecoverCommand(`D:\Tools\tongtu.exe`)
	if err := writeRunValue(key, runOnceValue, next); err != nil {
		t.Fatalf("改写失败: %v", err)
	}
	if got, _ := readRunValue(key, runOnceValue); got != next {
		t.Fatalf("改写后 = %q，期望 %q", got, next)
	}
	if err := deleteRunValue(key, runOnceValue); err != nil {
		t.Fatalf("清除失败: %v", err)
	}
	if err := deleteRunValue(key, runOnceValue); err != nil {
		t.Fatalf("重复清除应无操作: %v", err)
	}
	if got, err := readRunValue(key, runOnceValue); err != nil || got != "" {
		t.Fatalf("清除后应为空，得到 %q（err=%v）", got, err)
	}
}
