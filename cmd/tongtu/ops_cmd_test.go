package main

import (
	"os"
	"path/filepath"
	"testing"

	"tongtu/internal/config"
)

func TestOpsCommandsWired(t *testing.T) {
	for _, name := range []string{"pause", "resume", "reload", "pac"} {
		cmd := findSub(rootCmd, name)
		if cmd == nil {
			t.Errorf("缺少 tongtu %s 命令", name)
			continue
		}
		if cmd.Hidden {
			t.Errorf("tongtu %s 不应隐藏", name)
		}
	}
	if pacCmd.Flags().Lookup("print") == nil {
		t.Error("pac 缺少 --print 标志")
	}
}

func TestConfigCheckReadOnlyDoesNotCreateMissingFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing.yaml")
	oldConfig := flagConfig
	oldJSON := flagConfigCheckJSON
	defer func() {
		flagConfig = oldConfig
		flagConfigCheckJSON = oldJSON
	}()
	flagConfig = path
	flagConfigCheckJSON = false

	if err := configCheckCmd.RunE(configCheckCmd, nil); err == nil {
		t.Fatal("不存在的配置文件应让 config check 报错")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("config check 不应偷偷创建缺失的配置文件: %v", err)
	}
}

func TestConfigCheckDetectsZeroDNSTimeout(t *testing.T) {
	oldStdout := os.Stdout
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	must(t, err)
	os.Stdout = devnull
	defer func() {
		os.Stdout = oldStdout
		_ = devnull.Close()
	}()

	path := filepath.Join(t.TempDir(), "bad-dns.yaml")
	cfg := config.Default()
	cfg.DNS.TimeoutSec = 0
	must(t, config.Save(path, cfg))

	oldConfig := flagConfig
	oldJSON := flagConfigCheckJSON
	defer func() {
		flagConfig = oldConfig
		flagConfigCheckJSON = oldJSON
	}()
	flagConfig = path
	flagConfigCheckJSON = false

	if err := configCheckCmd.RunE(configCheckCmd, nil); err == nil {
		t.Fatal("dns.timeout_sec=0 应被 config check 检出，不能被 Validate 静默覆盖")
	}
}
