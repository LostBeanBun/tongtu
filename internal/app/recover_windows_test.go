//go:build windows

package app

import (
	"bytes"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"tongtu/internal/sysproxy"
)

func TestRecoverStaleSkipsLiveOwner(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起监听失败: %v", err)
	}
	defer ln.Close()
	writeState(t, ln.Addr().String())
	var buf bytes.Buffer
	RecoverStale(slog.New(slog.NewTextHandler(&buf, nil)))
	if !strings.Contains(buf.String(), "仍由另一个实例持有") {
		t.Errorf("仍有人接管时应当跳过清理，实际日志: %s", buf.String())
	}
}

func TestStaleOwnerAlive(t *testing.T) {
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起监听失败: %v", err)
	}
	closedAddr := dead.Addr().String()
	_ = dead.Close()
	writeState(t, closedAddr)
	if got, live := staleOwnerAlive(); live {
		t.Errorf("没人监听的端口不该算作仍被持有: %s", got)
	}
	live, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("起监听失败: %v", err)
	}
	defer live.Close()
	writeState(t, live.Addr().String())
	if got, ok := staleOwnerAlive(); !ok || got != live.Addr().String() {
		t.Errorf("有人监听时应判定为仍在持有: got=%q ok=%v", got, ok)
	}
}

func writeState(t *testing.T, addr string) {
	t.Helper()
	t.Setenv("APPDATA", t.TempDir())
	if err := os.MkdirAll(filepath.Dir(sysproxy.StatePath()), 0o755); err != nil {
		t.Fatalf("建状态目录失败: %v", err)
	}
	data := []byte(`{"addr":"` + addr + `","saved":{},"saved_at":"2026-01-01T00:00:00Z"}`)
	if err := os.WriteFile(sysproxy.StatePath(), data, 0o644); err != nil {
		t.Fatalf("写状态文件失败: %v", err)
	}
}
