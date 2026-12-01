//go:build linux

package mitm

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type linuxTrustStore struct {
	certDest  string
	updateCmd []string
}

func detectLinuxTrustStore() (linuxTrustStore, bool) {
	candidates := []struct {
		dir string
		dst string
		cmd []string
	}{
		{"/usr/local/share/ca-certificates", "/usr/local/share/ca-certificates/tongtu-ca.crt", []string{"update-ca-certificates"}},
		{"/etc/pki/ca-trust/source/anchors", "/etc/pki/ca-trust/source/anchors/tongtu-ca.crt", []string{"update-ca-trust", "extract"}},
		{"/etc/ca-certificates/trust-source/anchors", "/etc/ca-certificates/trust-source/anchors/tongtu-ca.crt", []string{"trust", "extract-compat"}},
	}
	for _, c := range candidates {
		if _, err := os.Stat(c.dir); err == nil {
			if _, err := exec.LookPath(c.cmd[0]); err == nil {
				return linuxTrustStore{certDest: c.dst, updateCmd: c.cmd}, true
			}
		}
	}
	return linuxTrustStore{}, false
}

func installedPlatform(ca *CA) (bool, error) {
	store, ok := detectLinuxTrustStore()
	if !ok {
		return false, fmt.Errorf("未识别的 Linux 证书信任库")
	}
	data, err := os.ReadFile(store.certDest)
	if err != nil {
		return false, nil
	}
	return bytes.Equal(bytes.TrimSpace(data), bytes.TrimSpace(ca.PEM())), nil
}

func installPlatform(_ *CA, certPath string) error {
	store, ok := detectLinuxTrustStore()
	if !ok {
		return fmt.Errorf("未找到受支持的 Linux 证书信任库（需手动安装 %s）", certPath)
	}
	script := fmt.Sprintf("cp %q %q && chmod 644 %q && %s",
		certPath, store.certDest, store.certDest, strings.Join(store.updateCmd, " "))
	if err := runPrivilegedShell(script); err != nil {
		return fmt.Errorf("安装系统根证书失败: %v\n  可手动执行: sudo cp %q %q && sudo %s",
			err, certPath, store.certDest, strings.Join(store.updateCmd, " "))
	}
	syncNSSDB(certPath, true)
	return nil
}

func uninstallPlatform(_ *CA) error {
	store, ok := detectLinuxTrustStore()
	if !ok {
		return nil
	}
	script := fmt.Sprintf("rm -f %q && %s", store.certDest, strings.Join(store.updateCmd, " "))
	if err := runPrivilegedShell(script); err != nil {
		return fmt.Errorf("卸载系统根证书失败: %v", err)
	}
	syncNSSDB("", false)
	return nil
}

func runPrivilegedShell(script string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	if os.Geteuid() == 0 {
		out, err := exec.CommandContext(ctx, "sh", "-c", script).CombinedOutput()
		if err != nil {
			return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	if _, err := exec.LookPath("pkexec"); err == nil {
		out, err := exec.CommandContext(ctx, "pkexec", "sh", "-c", script).CombinedOutput()
		if err == nil {
			return nil
		}
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	if _, err := exec.LookPath("sudo"); err == nil {
		out, err := exec.CommandContext(ctx, "sudo", "-n", "sh", "-c", script).CombinedOutput()
		if err == nil {
			return nil
		}
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return fmt.Errorf("需要管理员权限（未找到 pkexec 或免密 sudo）")
}

// syncNSSDB 尝试将证书同步到 Chrome / Edge / Chromium 使用的 ~/.pki/nssdb。
func syncNSSDB(certPath string, add bool) {
	if _, err := exec.LookPath("certutil"); err != nil {
		return
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return
	}
	nssDir := filepath.Join(home, ".pki", "nssdb")
	if _, err := os.Stat(nssDir); err != nil {
		return
	}
	db := "sql:" + nssDir
	if add {
		_ = exec.Command("certutil", "-d", db, "-A", "-t", "C,,", "-n", "Tongtu Local CA", "-i", certPath).Run()
	} else {
		_ = exec.Command("certutil", "-d", db, "-D", "-n", "Tongtu Local CA").Run()
	}
}
