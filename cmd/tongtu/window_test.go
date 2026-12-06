package main

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"
	"tongtu/internal/app"
	"tongtu/internal/config"
	"tongtu/internal/rules"
)

func TestWindowStatusKey(t *testing.T) {
	base := windowStatus{
		Title:  "通途 Tongtu 0.1.0",
		State:  "运行中",
		Items:  []windowStatusItem{{Label: "系统代理", On: true}, {Label: "无SNI反代", On: false}},
		Detail: []string{"服务组 steam"},
	}
	same := base
	same.Items = []windowStatusItem{{Label: "系统代理", On: true}, {Label: "无SNI反代", On: false}}
	if same.key() != base.key() {
		t.Error("内容相同的两份状态指纹应当一致")
	}
	for name, mutate := range map[string]func(s *windowStatus){
		"标题":   func(s *windowStatus) { s.Title = "别的标题" },
		"状态词":  func(s *windowStatus) { s.State = "已停止" },
		"开关":   func(s *windowStatus) { s.Items[1].On = true },
		"开关名":  func(s *windowStatus) { s.Items[0].Label = "代理" },
		"开关条目": func(s *windowStatus) { s.Items = s.Items[:1] },
		"右侧信息": func(s *windowStatus) { s.Detail = []string{"服务组 github"} },
		"服务组":  func(s *windowStatus) { s.Services = []string{"steam"} },
		"自启":   func(s *windowStatus) { s.Autostart = true },
	} {
		s := base
		s.Items = append([]windowStatusItem(nil), base.Items...)
		mutate(&s)
		if s.key() == base.key() {
			t.Errorf("%s 变化后状态指纹不应相同", name)
		}
	}
}

func TestStatusLevel(t *testing.T) {
	for _, c := range []struct {
		running bool
		modes   []modeWish
		want    windowStateLevel
	}{
		{false, nil, stateOff},
		{false, []modeWish{{true, false}}, stateOff},
		{true, []modeWish{{true, true}, {true, true}}, stateOK},
		{true, []modeWish{{false, false}, {true, true}}, stateOK},
		{true, []modeWish{{true, true}, {true, false}}, stateDegraded},
		{true, []modeWish{{false, false}, {true, false}}, stateDegraded},
		{true, nil, stateOK},
	} {
		check(t, statusLevel(c.running, c.modes...) == c.want, "statusLevel 期望 %d", c.want)
	}
}

func newWindowTestApp(t *testing.T) (*app.App, *config.Config) {
	t.Helper()
	rs, err := rules.Load([]string{"steam"})
	must(t, err)
	cfg := config.Default()
	cfg.Listen = "127.0.0.1:0"
	a := app.New(app.Options{Config: cfg, Rules: rs, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	must(t, a.Start())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = a.Shutdown(ctx)
	})
	return a, cfg
}

func TestWindowStatusOfDegraded(t *testing.T) {
	a, cfg := newWindowTestApp(t)
	cfg.SystemProxy, cfg.MITM.Enabled = false, true
	st := windowStatusOf(a, cfg)
	check(t, st.Level == stateDegraded && st.State == "部分生效" && len(st.Items) == 2 && !st.Items[1].On, "降级状态异常: %+v", st)
	cfg.MITM.Enabled = false
	st = windowStatusOf(a, cfg)
	check(t, st.Level == stateOK && st.State == "运行中" && st.Title != "" && len(st.Detail) > 0, "正常状态异常: %+v", st)
}

func TestWindowStatusOfNoSysproxy(t *testing.T) {
	a, cfg := newWindowTestApp(t)
	st := windowStatusOf(a, cfg)
	check(t, st.Level == stateOK && st.State == "运行中" && len(st.Items) > 0 && st.Items[0].Label == "系统代理" && !st.Items[0].On, "--no-sysproxy 状态异常: %+v", st)
}

func rec(level slog.Level, msg string, attrs ...slog.Attr) slog.Record {
	r := slog.NewRecord(time.Date(2026, 10, 17, 14, 37, 55, 0, time.Local), level, msg, 0)
	r.AddAttrs(attrs...)
	return r
}

func TestFormatRecordShortStaysOneLine(t *testing.T) {
	lines := formatRecord(rec(slog.LevelInfo, "无 SNI 反代已就绪", slog.Int("domains", 6)), nil, "")
	check(t, len(lines) == 1, "短记录应当只占一行，实际 %d 行", len(lines))
	text := lines[0].plain()
	check(t, text == "14:37:55  信息  无 SNI 反代已就绪  ·  domains=6" && !strings.Contains(text, "time=") && !strings.Contains(text, "level="), "显示排版不符：%q", text)
	check(t, lines[0].Spans[2].Text == "信息" && lines[0].Spans[2].Style == styleMuted, "信息级别样式异常: %+v", lines[0].Spans[2])
}

func TestFormatRecordLongAttrWraps(t *testing.T) {
	err := `listen tcp 127.0.0.1:19180: bind: Only one usage of each socket address (protocol/network address/port) is normally permitted.`
	lines := formatRecord(rec(slog.LevelError, "接管系统代理失败（下次启动会按配置重试）", slog.String("err", err)), nil, "")
	check(t, len(lines) == 2 && lines[0].plain() == "14:37:55  错误  接管系统代理失败（下次启动会按配置重试）" && strings.HasPrefix(lines[1].plain(), logIndent+"· err="+err[:12]), "长属性换行排版异常")
	check(t, lines[0].Spans[2].Style == styleDanger && lines[0].Spans[2].Bold, "错误级别样式异常: %+v", lines[0].Spans[2])
}

func TestFormatRecordSanitizesNewlines(t *testing.T) {
	lines := formatRecord(rec(slog.LevelWarn, "第一行\n第二行\t带制表"), nil, "")
	check(t, len(lines) == 1 && !strings.ContainsAny(lines[0].plain(), "\n\t"), "换行应被压平")
}

func TestFormatRecordGroupsAndValues(t *testing.T) {
	r := rec(slog.LevelInfo, "混合属性", slog.Bool("on", true), slog.Duration("耗时", 1500*time.Millisecond), slog.Group("proxy", slog.Int("active", 3)))
	var b strings.Builder
	for _, l := range formatRecord(r, []slog.Attr{slog.String("阶段", "接管")}, "启动.") {
		b.WriteString(l.plain())
		b.WriteByte('\n')
	}
	text := b.String()
	for _, want := range []string{"on=true", "耗时=1.5s", "proxy.active=3", "启动.阶段=接管"} {
		check(t, strings.Contains(text, want), "属性 %q 缺失：%q", want, text)
	}
}

func TestLevelWordsAndStyles(t *testing.T) {
	for _, tc := range []struct {
		level slog.Level
		word  string
		style logStyle
	}{
		{slog.LevelDebug, "调试", styleFaint},
		{slog.LevelInfo, "信息", styleMuted},
		{slog.LevelWarn, "警告", styleWarn},
		{slog.LevelError, "错误", styleDanger},
	} {
		w, st := levelMeta(tc.level)
		check(t, w == tc.word && st == tc.style, "%v 级别或样式异常: %q %d", tc.level, w, st)
	}
}

func TestRenderSummary(t *testing.T) {
	rows := []summaryRow{
		{Mark: markOK, Label: "系统代理", Value: "已接管"},
		{Mark: markWarn, Label: "无SNI反代", Value: "未生效（详见日志）"},
		{Mark: markInfo, Label: "服务组", Value: "steam、github"},
	}
	lines := renderSummary("通途已启动", rows)
	check(t, len(lines) == 4 && lines[0].Spans[0].Style == styleAccent && lines[0].Spans[0].Bold, "摘要标题或行数异常")
	plain := renderSummaryText("通途已启动", rows)
	for _, want := range []string{"通途已启动\n", "  ✓ 系统代理　已接管", "  ！ 无SNI反代　未生效（详见日志）", "  · 服务组　steam、github"} {
		check(t, strings.Contains(plain, want), "摘要缺少 %q：\n%s", want, plain)
	}
	check(t, lines[1].Spans[1].Text == "✓" && lines[1].Spans[1].Style == styleOK, "✓ 样式异常")
	check(t, lines[2].Spans[1].Text == "！" && lines[2].Spans[1].Style == styleWarn && lines[2].Spans[1].Bold, "！样式异常")
	check(t, lines[3].Spans[1].Text == "·" && lines[3].Spans[1].Style == styleMuted, "· 样式异常")
}

func TestWindowHandlerRendersWindowHandler(t *testing.T) {
	sink := &recordingSink{}
	h := newWindowHandler(sink, slog.LevelWarn)
	ctx := context.Background()
	check(t, !h.Enabled(ctx, slog.LevelInfo) && h.Enabled(ctx, slog.LevelError), "级别过滤异常")
	_ = h.Handle(ctx, rec(slog.LevelError, "出错了"))
	check(t, len(sink.lines) == 1 && strings.Contains(sink.lines[0].plain(), "错误  出错了"), "记录未渲染进显示层")
	h2 := h.WithAttrs([]slog.Attr{slog.String("模块", "反代")})
	_ = h2.Handle(ctx, rec(slog.LevelError, "又出错了"))
	check(t, strings.Contains(sink.lines[1].plain(), "模块=反代"), "WithAttrs 属性缺失")
}

func TestLogHandlersFanout(t *testing.T) {
	sink := &recordingSink{}
	hs := logHandlers{slog.NewTextHandler(&discardWriter{}, &slog.HandlerOptions{Level: slog.LevelInfo}), newWindowHandler(sink, slog.LevelDebug)}
	ctx := context.Background()
	check(t, hs.Enabled(ctx, slog.LevelDebug), "Fanout Enabled 异常")
	must(t, hs.Handle(ctx, rec(slog.LevelDebug, "调试信息")))
	check(t, len(sink.lines) == 1 && sink.lines[0].Spans[2].Text == "调试", "窗口未收到调试记录")
}

func TestDisplayWidthAndSanitize(t *testing.T) {
	check(t, displayWidth("服务组 steam") == 12 && displayWidth("") == 0, "displayWidth 异常")
	check(t, sanitize("a\nb\r\nc\td") == "a b  c d" && sanitize("正常") == "正常", "sanitize 异常")
}

type recordingSink struct{ lines []logLine }

func (s *recordingSink) addLines(lines []logLine) { s.lines = append(s.lines, lines...) }
func (s *recordingSink) addSummary(title string, rows []summaryRow) {
	s.lines = append(s.lines, renderSummary(title, rows)...)
}
func (s *recordingSink) recentText(n int) string {
	lines := s.lines
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.plain())
		b.WriteByte('\n')
	}
	return b.String()
}

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func check(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
