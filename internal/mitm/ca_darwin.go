//go:build darwin

package mitm

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

func loginKeychainPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, "Library", "Keychains", "login.keychain-db")
}

func installedPlatform(ca *CA) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	args := []string{"find-certificate", "-a", "-Z", "-c", ca.CommonName()}
	if kc := loginKeychainPath(); kc != "" {
		args = append(args, kc)
	}
	out, err := exec.CommandContext(ctx, "security", args...).CombinedOutput()
	if err != nil {
		return false, nil
	}
	if !strings.Contains(strings.ToUpper(string(out)), ca.Thumbprint()) {
		return false, nil
	}
	certPath, _ := CertPaths(ca.dir)
	if _, statErr := os.Stat(certPath); statErr == nil {
		if vErr := exec.CommandContext(ctx, "security", "verify-cert", "-c", certPath).Run(); vErr != nil {
			return false, nil
		}
	}
	return true, nil
}

func installPlatform(_ *CA, certPath string) error {
	kc := loginKeychainPath()
	if kc == "" {
		return fmt.Errorf("无法定位 macOS 登录钥匙串路径")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	// 不传 -d（管理员域），真正安装到当前用户的登录钥匙串信任设置中。
	out, err := exec.CommandContext(ctx, "security", "add-trusted-cert",
		"-r", "trustRoot", "-k", kc, certPath).CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("安装证书超时：请在 macOS 授权弹窗中输入密码或使用触控 ID 确认；也可手动双击 %s 导入钥匙串并设为「始终信任」", certPath)
	}
	if err != nil {
		return fmt.Errorf("security add-trusted-cert 失败: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func certPresentInLoginKeychain(ctx context.Context, ca *CA, kc string) bool {
	args := []string{"find-certificate", "-a", "-Z", "-c", ca.CommonName()}
	if kc != "" {
		args = append(args, kc)
	}
	out, err := exec.CommandContext(ctx, "security", args...).CombinedOutput()
	if err != nil {
		return false
	}
	return strings.Contains(strings.ToUpper(string(out)), ca.Thumbprint())
}

func uninstallPlatform(ca *CA) error {
	kc := loginKeychainPath()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if !certPresentInLoginKeychain(ctx, ca, kc) {
		return nil
	}
	// -t 一并移除当前用户针对该证书的信任设置。
	args := []string{"delete-certificate", "-t", "-Z", ca.Thumbprint()}
	if kc != "" {
		args = append(args, kc)
	}
	out, err := exec.CommandContext(ctx, "security", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("security delete-certificate 失败: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
