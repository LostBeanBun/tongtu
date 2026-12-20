#ifndef TONGTU_WINDOW_DARWIN_H
#define TONGTU_WINDOW_DARWIN_H

// macOS 原生面板的 C 接口。所有函数都可以从任意 goroutine 调用：
// 内部会切到主线程再操作 AppKit。
//
// 开关与动作使用整型 id，Go 侧（window_darwin.go）负责映射到具体行为。

enum {
	TT_TOGGLE_SYS = 1,
	TT_TOGGLE_MITM = 2,
	TT_TOGGLE_STEAM = 3,
	TT_TOGGLE_GITHUB = 4,
	TT_TOGGLE_AUTO = 5,
};

enum {
	TT_ACTION_SELFTEST = 1,
	TT_ACTION_CONFIG = 2,
	TT_ACTION_COPY = 3,
	TT_ACTION_QUIT = 4,
};

// 状态等级与 Go 侧 windowStateLevel 对齐（0 正常 / 1 降级 / 2 停止）。
enum {
	TT_LEVEL_OK = 0,
	TT_LEVEL_DEGRADED = 1,
	TT_LEVEL_OFF = 2,
};

void tt_ui_init(void);
void tt_ui_close(void);
void tt_ui_show(void);
void tt_ui_toggle(void);
void tt_ui_toggle_at_status(void);

// 主线程是否已接管 AppKit（托盘事件循环已启动）。未就绪时对话框退回 osascript，
// 避免在主循环还没跑起来时 dispatch_sync 死锁。
int tt_ui_ready(void);

// 原生 NSAlert。yes_no=1 时返回 6（确定）/ 0（取消）；否则返回 1。
// style：0 警告 / 1 错误 / 2 信息。
int tt_alert(const char *title, const char *msg, int yes_no, int style);

// paused：总开关是否处于「已暂停」；state/detail 为 UTF-8 文本。
void tt_ui_update(int paused, int level, const char *state, const char *detail,
                  int sys_on, int mitm_on, int steam_on, int github_on, int auto_on);

#endif
