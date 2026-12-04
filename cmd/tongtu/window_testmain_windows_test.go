//go:build windows

package main

import (
	"os"
	"testing"
)

// TestMain 把整套 Windows 界面测试的起点定在「日志」视图。
//
// 窗口的出厂默认是概览（用户双击 exe 看到的那一页），但绝大多数用例测的是日志区、
// 过滤框、站点与诊断面板——它们都要求日志控件处于可见、可排布的日志视图。概览自身
// 有专门的用例（TestUILayoutOverview / TestOverviewLogViewSwitch），会显式切过去。
// 这样既不用改六十多处用例，也不会让「默认概览」这件事悄悄失去覆盖。
// defaultOverviewOpen 记下出厂默认值，供 TestWindowDefaultsToOverview 断言：
// 测试改了起点，但「默认打开概览」这件事仍然被覆盖到。
var defaultOverviewOpen bool

func TestMain(m *testing.M) {
	lw.mu.Lock()
	defaultOverviewOpen = lw.view == uiViewOverview
	lw.view = uiViewLog
	lw.mu.Unlock()
	os.Exit(m.Run())
}
