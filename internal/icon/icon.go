// Package icon 提供通途的应用图标（托盘与窗口共用）。
//
// Windows 使用 ICO（内含多尺寸），Linux 托盘使用彩色 PNG，
// macOS 菜单栏使用透明底单色模板 PNG（随系统深浅色自适应反色）。
package icon

import (
	_ "embed"
	"runtime"
)

//go:embed icon.ico
var ICO []byte

//go:embed icon.png
var PNG []byte

//go:embed icon_template.png
var TemplatePNG []byte

// Tray 返回适合当前操作系统托盘的常规图标字节。
func Tray() []byte {
	if runtime.GOOS == "windows" {
		return ICO
	}
	return PNG
}

// Template 返回 macOS 菜单栏模板图标字节。
func Template() []byte {
	return TemplatePNG
}
