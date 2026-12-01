//go:build !windows && !darwin && !linux

package mitm

import "fmt"

func installedPlatform(*CA) (bool, error) {
	return false, fmt.Errorf("当前系统暂不支持证书存储检测")
}

func installPlatform(*CA, string) error {
	return fmt.Errorf("当前系统暂不支持自动安装证书")
}

func uninstallPlatform(*CA) error {
	return fmt.Errorf("当前系统暂不支持自动卸载证书")
}
