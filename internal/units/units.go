// Package units 提供界面共用的时长与流量格式化：托盘提示、窗口状态、面板摘要
// 都从这里取，避免同一套进位规则散落在多个包里。
package units

import (
	"fmt"
	"strings"
)

const k = 1024

// 字节单位。托盘提示只到 T（单行标题再大也写不下）；窗口/面板状态多留 P/E，
// 免得极端累计流量把索引撑出界。
const shortUnits = "KMGT"
const fullUnits = "KMGTPE"

// Bytes 返回带空格和 iB 后缀的可读大小（"1.5 MiB"），用于窗口与面板的状态文字。
func Bytes(n int64) string {
	if n < k {
		return fmt.Sprintf("%d B", n)
	}
	v, unit := scale(n, fullUnits)
	return fmt.Sprintf("%.1f %ciB", v, unit)
}

// ShortBytes 返回紧凑写法（"1.5M"），用于托盘悬停提示这类单行场景。
func ShortBytes(n int64) string {
	if n < k {
		return fmt.Sprintf("%dB", n)
	}
	v, unit := scale(n, shortUnits)
	return strings.TrimSuffix(fmt.Sprintf("%.1f", v), ".0") + string(unit)
}

// scale 把 n 缩放到 1024 进制，返回缩放后的值和单位字母。
func scale(n int64, units string) (float64, byte) {
	div, exp := int64(k), 0
	for v := n / k; v >= k && exp < len(units)-1; v /= k {
		div *= k
		exp++
	}
	return float64(n) / float64(div), units[exp]
}

// Span 把秒数写成中文时长：不足 1 分钟用 subMin，capDay 控制超过一天后是否省略小时。
func Span(sec int64, subMin string, capDay bool) string {
	switch {
	case sec < 60:
		return subMin
	case sec < 3600:
		return fmt.Sprintf("%d 分钟", sec/60)
	case sec < 86400:
		if h, m := sec/3600, (sec%3600)/60; m == 0 {
			return fmt.Sprintf("%d 小时", h)
		} else {
			return fmt.Sprintf("%d 小时 %d 分", h, m)
		}
	default:
		d, h := sec/86400, (sec%86400)/3600
		if capDay || h == 0 {
			return fmt.Sprintf("%d 天", d)
		}
		return fmt.Sprintf("%d 天 %d 小时", d, h)
	}
}

// Uptime 用于「已运行 …」；负数按 0 处理。
func Uptime(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	return Span(sec, fmt.Sprintf("%d 秒", sec), false)
}

// PauseRemain 用于「… 后自动恢复」；不足 1 分钟写「不到 1 分钟」，超过一天只写天数。
func PauseRemain(sec int64) string {
	return Span(sec, "不到 1 分钟", true)
}
