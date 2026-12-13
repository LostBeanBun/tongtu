//go:build !windows && !darwin && !linux

package sysproxy

// StatePath 返回占位路径。
func StatePath() string { return "" }

// SavedAddr 非 Windows 平台没有系统代理接管状态。
func SavedAddr() (string, bool) { return "", false }

// Enable 在非 Windows 平台返回 ErrUnsupported。
func Enable(addr string) (*Values, error) { return nil, ErrUnsupported }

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
