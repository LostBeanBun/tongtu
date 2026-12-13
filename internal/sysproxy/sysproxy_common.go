package sysproxy

import (
	"encoding/json"
	"errors"
)

// ErrUnsupported 表示当前环境不支持系统代理接管。
var ErrUnsupported = errors.New("当前环境不支持系统代理接管")

// ErrStateCorrupt 表示代理状态文件存在但内容无法解析——多半是断电 / 强杀正好落在写入途中。
// 此时原值已经找不回来，只能做「至少别让网络瘫着」的兜底（见 disableCorruptState）。
var ErrStateCorrupt = errors.New("系统代理状态文件已损坏")

// ErrHeldByPeer 表示系统代理正被另一个仍在运行的通途实例持有。
var ErrHeldByPeer = errors.New("系统代理正被另一个仍在运行的通途实例持有")

// Values 保存系统代理状态快照（指针区分「不存在」与「零值」）。
// Extra 保存平台明细（如 Linux 的 GNOME / KDE 原值）。
type Values struct {
	ProxyEnable   *uint           `json:"proxy_enable,omitempty"`
	ProxyServer   *string         `json:"proxy_server,omitempty"`
	ProxyOverride *string         `json:"proxy_override,omitempty"`
	Extra         json.RawMessage `json:"extra,omitempty"`
}

// Outcome 说明 Disable 实际做了什么。
type Outcome int

const (
	Restored Outcome = iota
	NotHeld
	DisabledDeadProxy
)

func ptr[T any](v T) *T { return &v }
