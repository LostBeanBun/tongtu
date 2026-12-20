//go:build windows

package mitm

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

func hiddenCmd(ctx context.Context, name string, args ...string) *exec.Cmd {
	const createNoWindow = 0x08000000
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: createNoWindow, HideWindow: true}
	return cmd
}

func installedPlatform(ca *CA) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := hiddenCmd(ctx, "certutil", "-user", "-store", "Root", ca.Thumbprint()).CombinedOutput()
	if err != nil {
		return false, nil
	}
	return strings.Contains(strings.ToUpper(string(out)), ca.Thumbprint()), nil
}

func installPlatform(_ *CA, certPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	out, err := hiddenCmd(ctx, "certutil", "-user", "-addstore", "Root", certPath).CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("安装证书超时：可能弹出了需要点击确认的系统对话框\n  请重试并留意屏幕；或手动安装：双击 %s → 「安装证书」→ 存储位置选「当前用户」→ 「将所有的证书都放入下列存储」→「受信任的根证书颁发机构」", certPath)
	}
	if err != nil {
		return fmt.Errorf("certutil 安装失败: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func uninstallPlatform(ca *CA) error {
	if ok, err := installedPlatform(ca); err != nil || !ok {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	out, err := hiddenCmd(ctx, "certutil", "-user", "-delstore", "Root", ca.Thumbprint()).CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return fmt.Errorf("删除证书超时：可能弹出了需要点击确认的系统对话框，请重试并留意屏幕")
	}
	if err != nil {
		return fmt.Errorf("certutil 删除失败: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
