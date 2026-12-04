//go:build windows

package main

import "testing"

// TestUILayoutSnapshot 覆盖给控制端口 /ui/layout 用的几何快照：
// 没画过窗口时是 nil，画过之后能按 ID 取到矩形，并且暂停后同一个按钮的标签会变成「恢复」。
// （真机脚本就是靠这份数据点按钮的；标签错了脚本会点到「恢复」却以为在「暂停」。）
func TestUILayoutSnapshot(t *testing.T) {
	uiSnapMu.Lock()
	old := uiSnap
	uiSnap = nil
	uiSnapMu.Unlock()
	t.Cleanup(func() {
		uiSnapMu.Lock()
		uiSnap = old
		uiSnapMu.Unlock()
	})

	if got := uiLayoutSnapshot(); got != nil {
		t.Fatalf("还没画过窗口时快照应为 nil，实际 %#v", got)
	}

	st := layoutStatus()
	l := computeUILayout(855, 481, 96, st, uiPanelState{}, fixedMeasure, fixedMeasure)
	recordUILayout(l, 855, 481, st)

	snap, ok := uiLayoutSnapshot().(uiSnapshot)
	if !ok {
		t.Fatalf("快照类型不符: %#v", uiLayoutSnapshot())
	}
	if snap.ClientW != 855 || snap.ClientH != 481 || snap.DPI != 96 {
		t.Errorf("客户区/DPI 不符: %dx%d @%d", snap.ClientW, snap.ClientH, snap.DPI)
	}
	if snap.Paused {
		t.Error("未暂停时快照不应标记为暂停")
	}
	if snap.View != "log" {
		t.Errorf("未打开面板时 view 应为 log，实际 %q", snap.View)
	}
	if len(snap.Regions) != len(l.Regions) {
		t.Fatalf("区域数量不符: 快照 %d，布局 %d", len(snap.Regions), len(l.Regions))
	}

	findPause := func(s uiSnapshot) (uiRegionSnapshot, bool) {
		for _, r := range s.Regions {
			if r.ID == uiIDPause {
				return r, true
			}
		}
		return uiRegionSnapshot{}, false
	}
	pause, ok := findPause(snap)
	if !ok {
		t.Fatal("快照里应包含暂停按钮（id=pause）")
	}
	if pause.Label != "暂停" {
		t.Errorf("运行中时暂停按钮标签 = %q，期望「暂停」", pause.Label)
	}
	if pause.Right <= pause.Left || pause.Bottom <= pause.Top {
		t.Errorf("按钮矩形不合法: %+v", pause)
	}

	// 暂停后重新布局：同一个 ID 的标签必须变成「恢复」，其余区域不得为负宽度。
	st.Paused = true
	st.Items = nil
	l2 := computeUILayout(855, 481, 96, st, uiPanelState{}, fixedMeasure, fixedMeasure)
	recordUILayout(l2, 855, 481, st)
	snap2 := uiLayoutSnapshot().(uiSnapshot)
	if !snap2.Paused {
		t.Error("暂停后快照应标记 Paused")
	}
	pause2, ok := findPause(snap2)
	if !ok {
		t.Fatal("暂停后快照里仍应包含暂停/恢复按钮")
	}
	if pause2.Label != "恢复" {
		t.Errorf("暂停后按钮标签 = %q，期望「恢复」", pause2.Label)
	}
	for _, r := range snap2.Regions {
		if r.Right < r.Left || r.Bottom < r.Top {
			t.Errorf("区域矩形为负: %+v", r)
		}
	}
}

// TestUILayoutSnapshotSitesPanel 面板打开时快照要标出来（日志控件已隐藏），并带上站点列表：
// 真机脚本据此判断当前该点哪一套控件，而不是照着旧快照点隐藏的日志区。
func TestUILayoutSnapshotSitesPanel(t *testing.T) {
	uiSnapMu.Lock()
	old := uiSnap
	uiSnapMu.Unlock()
	t.Cleanup(func() {
		uiSnapMu.Lock()
		uiSnap = old
		uiSnapMu.Unlock()
	})

	st := layoutStatus()
	panel := uiPanelState{Open: true, Sites: []uiSite{{Pattern: "a.com", MITM: true}, {Pattern: "b.com"}}}
	l := computeUILayout(855, 481, 96, st, panel, fixedMeasure, fixedMeasure)
	recordUILayout(l, 855, 481, st)

	snap := uiLayoutSnapshot().(uiSnapshot)
	if !snap.SitesOpen {
		t.Error("面板打开时快照应标记 sites_open")
	}
	if snap.View != "sites" {
		t.Errorf("站点面板打开时 view 应为 sites，实际 %q", snap.View)
	}
	if len(snap.Sites) != 2 || snap.Sites[0] != "a.com" || snap.Sites[1] != "b.com" {
		t.Errorf("快照里的站点列表不对：%v", snap.Sites)
	}

	// 回到日志模式：标记消失，站点列表清空
	l2 := computeUILayout(855, 481, 96, st, uiPanelState{}, fixedMeasure, fixedMeasure)
	recordUILayout(l2, 855, 481, st)
	snap2 := uiLayoutSnapshot().(uiSnapshot)
	if snap2.SitesOpen || len(snap2.Sites) != 0 {
		t.Errorf("日志模式下不该标记面板：%+v", snap2)
	}
}

// TestUILayoutSnapshotOverview 概览打开时快照要标记 overview_open，
// 并且不能同时标成站点 / 诊断面板（三种视图互斥）。
func TestUILayoutSnapshotOverview(t *testing.T) {
	uiSnapMu.Lock()
	old := uiSnap
	uiSnapMu.Unlock()
	t.Cleanup(func() {
		uiSnapMu.Lock()
		uiSnap = old
		uiSnapMu.Unlock()
	})

	st := layoutStatus()
	panel := uiPanelState{Open: true, Kind: uiPanelOverview}
	l := computeUILayout(855, 481, 96, st, panel, fixedMeasure, fixedMeasure)
	recordUILayout(l, 855, 481, st)

	snap := uiLayoutSnapshot().(uiSnapshot)
	if !snap.OverviewOpen {
		t.Error("概览打开时快照应标记 overview_open")
	}
	if snap.View != "overview" {
		t.Errorf("概览打开时 view 应为 overview，实际 %q", snap.View)
	}
	if snap.SitesOpen || snap.ProbeOpen {
		t.Errorf("概览不该同时标成站点 / 诊断面板：%+v", snap)
	}
	// 脚本要能按 ID 点到「日志」标签回到日志视图。
	found := false
	for _, r := range snap.Regions {
		if r.ID == uiIDLogView && r.Label == "日志" && r.Right > r.Left {
			found = true
			break
		}
	}
	if !found {
		t.Error("概览快照里应有可点的「日志」标签")
	}
}

// TestUILayoutSnapshotProbePanel 诊断面板打开时快照要标明视图与目标域名，
// 并且不能再标成站点面板（两者互斥）。
func TestUILayoutSnapshotProbePanel(t *testing.T) {
	uiSnapMu.Lock()
	old := uiSnap
	uiSnapMu.Unlock()
	t.Cleanup(func() {
		uiSnapMu.Lock()
		uiSnap = old
		uiSnapMu.Unlock()
	})

	st := layoutStatus()
	panel := uiPanelState{Open: true, Kind: uiPanelProbe, ProbeHost: "github.com", ProbeBusy: true}
	l := computeUILayout(855, 481, 96, st, panel, fixedMeasure, fixedMeasure)
	recordUILayout(l, 855, 481, st)

	snap := uiLayoutSnapshot().(uiSnapshot)
	if !snap.ProbeOpen || snap.ProbeHost != "github.com" {
		t.Errorf("快照应标记诊断面板与目标域名：%+v", snap)
	}
	if snap.View != "probe" {
		t.Errorf("诊断面板打开时 view 应为 probe，实际 %q", snap.View)
	}
	if !snap.ProbeBusy || snap.ProbeVerdict != "" {
		t.Errorf("诊断中快照应标记 busy 且没有结论：%+v", snap)
	}
	if snap.SitesOpen || len(snap.Sites) != 0 {
		t.Errorf("诊断面板不该同时标成站点面板：%+v", snap)
	}

	// 诊断结束：脚本要能从快照里看出「不再 busy」以及结论，而不是等服务端日志
	// （这条提示只出现在状态条，几秒后就消失）。
	panel.ProbeBusy = false
	panel.ProbeVerdict = "可用"
	l2 := computeUILayout(855, 481, 96, st, panel, fixedMeasure, fixedMeasure)
	recordUILayout(l2, 855, 481, st)
	snap2 := uiLayoutSnapshot().(uiSnapshot)
	if snap2.ProbeBusy || snap2.ProbeVerdict != "可用" {
		t.Errorf("诊断结束后快照应带上结论：%+v", snap2)
	}
}
