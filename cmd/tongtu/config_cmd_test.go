package main

import (
	"os"
	"path/filepath"
	"testing"

	"tongtu/internal/config"
)

func TestConfigCommandWired(t *testing.T) {
	cmd := findSub(rootCmd, "config")
	if cmd == nil {
		t.Fatal("缺少 tongtu config 命令")
	}
	for _, name := range []string{"path", "check"} {
		if findSub(cmd, name) == nil {
			t.Errorf("缺少 tongtu config %s 子命令", name)
		}
	}
	if configCheckCmd.Flags().Lookup("json") == nil {
		t.Error("config check 缺少 --json")
	}
}

func TestConfigCheckDetectsInvalidFile(t *testing.T) {
	oldStdout := os.Stdout
	devnull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	must(t, err)
	os.Stdout = devnull
	defer func() {
		os.Stdout = oldStdout
		_ = devnull.Close()
	}()

	path := filepath.Join(t.TempDir(), "config.yaml")
	cfg := config.Default()
	cfg.Services = []string{"nope"}
	must(t, config.Save(path, cfg))

	oldConfig := flagConfig
	defer func() { flagConfig = oldConfig }()
	flagConfig = path

	if err := configCheckCmd.RunE(configCheckCmd, nil); err == nil {
		t.Fatal("未知服务组应让 config check 失败")
	}

	cfg.Services = []string{"steam"}
	must(t, config.Save(path, cfg))
	if err := configCheckCmd.RunE(configCheckCmd, nil); err != nil {
		t.Fatalf("合法配置应通过检查: %v", err)
	}
}
