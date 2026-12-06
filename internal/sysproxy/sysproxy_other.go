//go:build !windows && !darwin && !linux

package sysproxy

import "errors"

// ErrUnsupported 表示当前平台不支持系统代理接管。
var ErrUnsupported = errors.New("系统代理接管仅支持 Windows")

// ErrHeldByPeer 占位（与 Windows 版同名同义，供跨平台代码引用）。
var ErrHeldByPeer = errors.New("系统代理正被另一个仍在运行的通途实例持有")

// Values 是平台无关的占位类型，字段形状与 Windows 版一致
// （指针区分「不存在」与「零值」），跨平台代码才能按同一形状读取。
type Values struct {
	ProxyEnable   *uint
	ProxyServer   *string
	ProxyOverride *string
}

// StatePath 返回占位路径。
func StatePath() string { return "" }

// SavedAddr 非 Windows 平台没有系统代理接管状态。
func SavedAddr() (string, bool) { return "", false }

// Enable 在非 Windows 平台返回 ErrUnsupported。
func Enable(addr string) (*Values, error) { return nil, ErrUnsupported }

// Outcome 说明 Disable 实际做了什么（非 Windows 平台的占位实现）。
type Outcome int

const (
	Restored Outcome = iota
	NotHeld
	DisabledDeadProxy
)

// Disable 在非 Windows 平台返回 ErrUnsupported。
func Disable(saved *Values, heldAddr string) (Outcome, error) { return NotHeld, ErrUnsupported }

// Retarget 在非 Windows 平台返回 ErrUnsupported（没有系统代理可换口）。
func Retarget(addr string) (bool, error) { return false, ErrUnsupported }

// Active 始终返回 false。
func Active() bool { return false }

// Held 在非 Windows 平台始终报告「未持有」。
func Held(addr string) (bool, error) { return false, nil }

// LiveState 在非 Windows 平台返回 ErrUnsupported。
func LiveState() (*Values, error) { return nil, ErrUnsupported }
