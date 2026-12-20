//go:build windows

package clipboard

import (
	"fmt"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	openClipboard    = user32.NewProc("OpenClipboard")
	closeClipboard   = user32.NewProc("CloseClipboard")
	emptyClipboard   = user32.NewProc("EmptyClipboard")
	setClipboardData = user32.NewProc("SetClipboardData")
	globalAlloc      = kernel32.NewProc("GlobalAlloc")
	globalFree       = kernel32.NewProc("GlobalFree")
	globalLock       = kernel32.NewProc("GlobalLock")
	globalUnlock     = kernel32.NewProc("GlobalUnlock")
	rtlMoveMemory    = kernel32.NewProc("RtlMoveMemory")
)

const (
	cfUnicodeText = 13
	gmemMoveable  = 0x0002
)

// Copy 使用原生 Win32 Clipboard API 把文本写入剪贴板（CF_UNICODETEXT），
// 无需拉起 PowerShell，不写临时文件，也不存在外部进程阻塞风险。
func Copy(text string) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	utf16, err := windows.UTF16FromString(text)
	if err != nil {
		return fmt.Errorf("编码剪贴板文本失败: %w", err)
	}
	size := uintptr(len(utf16) * 2)

	var opened bool
	var lastErr error
	for i := 0; i < 10; i++ {
		r, _, e := openClipboard.Call(0)
		if r != 0 {
			opened = true
			break
		}
		lastErr = e
		time.Sleep(15 * time.Millisecond)
	}
	if !opened {
		return fmt.Errorf("打开剪贴板失败: %w", lastErr)
	}
	defer closeClipboard.Call()

	if r, _, e := emptyClipboard.Call(); r == 0 {
		return fmt.Errorf("清空剪贴板失败: %w", e)
	}
	hMem, _, e := globalAlloc.Call(gmemMoveable, size)
	if hMem == 0 {
		return fmt.Errorf("分配剪贴板内存失败: %w", e)
	}
	ptr, _, e := globalLock.Call(hMem)
	if ptr == 0 {
		globalFree.Call(hMem)
		return fmt.Errorf("锁定剪贴板内存失败: %w", e)
	}
	rtlMoveMemory.Call(ptr, uintptr(unsafe.Pointer(&utf16[0])), size)
	globalUnlock.Call(hMem)

	if r, _, e := setClipboardData.Call(cfUnicodeText, hMem); r == 0 {
		globalFree.Call(hMem)
		return fmt.Errorf("写入剪贴板失败: %w", e)
	}
	// SetClipboardData 成功后系统接管 hMem 所有权，不能调用 GlobalFree。
	return nil
}
