package main

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"
	"tongtu/internal/app"
	"tongtu/internal/selfcheck"
	"unicode"
)

const (
	uiIDSys  = "sys"
	uiIDMITM = "mitm"
)

type windowActions struct {
	ToggleMode    func(id string, on bool) error
	ToggleService func(name string, on bool) error
	SetAutostart  func(on bool) error
	OpenConfig    func() error
	CopyAddr      func() error
	Quit          func()
	Refresh       func()
	SelfTest      func(ctx context.Context) []selfcheck.Row
	EnsureCert    func() (bool, error)
	StopAll       func() error
	PauseFor      func(d time.Duration) error
	Resume        func() error
	ProxyAddr     func() string
	CheckUpdate   func()
}

type windowStateLevel int

const (
	stateOK windowStateLevel = iota
	stateDegraded
	stateOff
)

type modeWish struct{ want, have bool }

func statusLevel(running bool, modes ...modeWish) windowStateLevel {
	if !running {
		return stateOff
	}
	for _, m := range modes {
		if m.want && !m.have {
			return stateDegraded
		}
	}
	return stateOK
}

type windowStatus struct {
	Title, State                                string
	Level                                       windowStateLevel
	Items                                       []windowStatusItem
	Detail, Services                            []string
	Paused, Autostart                           bool
	UptimeSec, ActiveTunnels, BytesIn, BytesOut int64
}

type windowStatusItem struct {
	Label, Action string
	On            bool
}

func (s windowStatus) key() string {
	var b strings.Builder
	b.WriteString(s.Title + "|" + s.State + "|" + strconv.Itoa(int(s.Level)) + "|")
	for _, it := range s.Items {
		b.WriteString(it.Label)
		if it.On {
			b.WriteByte('1')
		} else {
			b.WriteByte('0')
		}
		b.WriteByte(',')
	}
	b.WriteString("|" + strings.Join(s.Detail, "\x1f") + "|" + strings.Join(s.Services, ",") + "|")
	if s.Paused {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	if s.Autostart {
		b.WriteByte('1')
	} else {
		b.WriteByte('0')
	}
	b.WriteString("|" + strconv.FormatInt(s.UptimeSec, 10) + "|" + strconv.FormatInt(s.ActiveTunnels, 10) + "|" +
		strconv.FormatInt(s.BytesIn, 10) + "|" + strconv.FormatInt(s.BytesOut, 10))
	return b.String()
}

const selfCheckTimeout = 3 * time.Minute

func runSelfCheck(ctx context.Context, a *app.App) []selfcheck.Row {
	ctx, cancel := context.WithTimeout(ctx, selfCheckTimeout)
	defer cancel()
	return a.ProbeAll(ctx, selfcheck.DefaultHosts)
}

type logSink interface {
	addLines([]string)
	addSummary(title string, rows []summaryRow)
}

const (
	logTimeLayout = "15:04:05"
	logIndent     = "                "
	logLineBudget = 78
	logAttrSep    = "  ·  "
	uiEmptyHint   = "（暂无日志 · 新的运行记录会显示在这里）"
)

func levelWord(l slog.Level) string {
	switch {
	case l < slog.LevelInfo:
		return "调试"
	case l < slog.LevelWarn:
		return "信息"
	case l < slog.LevelError:
		return "警告"
	default:
		return "错误"
	}
}

func formatRecord(r slog.Record, extra []slog.Attr, prefix string) []string {
	attrs := attrStrings(extra, prefix)
	r.Attrs(func(a slog.Attr) bool { attrs = append(attrs, attrString(a, prefix)...); return true })
	head := r.Time.Format(logTimeLayout) + "  " + levelWord(r.Level) + "  " + sanitize(r.Message)
	if len(attrs) == 0 {
		return []string{head}
	}
	joined := strings.Join(attrs, logAttrSep)
	if len(logIndent)+displayWidth(r.Message)+displayWidth(joined)+len(logAttrSep) <= logLineBudget {
		return []string{head + logAttrSep + joined}
	}
	lines := make([]string, 0, 1+len(attrs))
	lines = append(lines, head)
	for _, a := range attrs {
		lines = append(lines, logIndent+"· "+a)
	}
	return lines
}

type summaryMark int

const (
	markInfo summaryMark = iota
	markOK
	markWarn
)

type summaryRow struct {
	Mark         summaryMark
	Label, Value string
}

func renderSummary(title string, rows []summaryRow) []string {
	if title == "" && len(rows) == 0 {
		return nil
	}
	out := make([]string, 0, len(rows)+1)
	if title != "" {
		out = append(out, title)
	}
	for _, r := range rows {
		mark := "·"
		if r.Mark == markOK {
			mark = "✓"
		} else if r.Mark == markWarn {
			mark = "！"
		}
		out = append(out, "  "+mark+" "+r.Label+"　"+r.Value)
	}
	return out
}

func renderSummaryText(title string, rows []summaryRow) string {
	var b strings.Builder
	for _, l := range renderSummary(title, rows) {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return b.String()
}

type logHandlers []slog.Handler

func (hs logHandlers) Enabled(ctx context.Context, l slog.Level) bool {
	for _, h := range hs {
		if h.Enabled(ctx, l) {
			return true
		}
	}
	return false
}
func (hs logHandlers) Handle(ctx context.Context, r slog.Record) error {
	var firstErr error
	for _, h := range hs {
		if h.Enabled(ctx, r.Level) {
			if err := h.Handle(ctx, r); err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	return firstErr
}
func (hs logHandlers) WithAttrs(as []slog.Attr) slog.Handler {
	out := make(logHandlers, len(hs))
	for i, h := range hs {
		out[i] = h.WithAttrs(as)
	}
	return out
}
func (hs logHandlers) WithGroup(name string) slog.Handler {
	if name == "" {
		return hs
	}
	out := make(logHandlers, len(hs))
	for i, h := range hs {
		out[i] = h.WithGroup(name)
	}
	return out
}

type windowHandler struct {
	sink   logSink
	level  slog.Leveler
	attrs  []slog.Attr
	prefix string
}

func newWindowHandler(sink logSink, level slog.Leveler) *windowHandler {
	return &windowHandler{sink: sink, level: level}
}
func (h *windowHandler) Enabled(_ context.Context, l slog.Level) bool {
	return h.sink != nil && l >= h.level.Level()
}
func (h *windowHandler) Handle(_ context.Context, r slog.Record) error {
	if h.sink != nil {
		h.sink.addLines(formatRecord(r, h.attrs, h.prefix))
	}
	return nil
}
func (h *windowHandler) WithAttrs(as []slog.Attr) slog.Handler {
	if len(as) == 0 {
		return h
	}
	c := *h
	c.attrs = append([]slog.Attr(nil), h.attrs...)
	if h.prefix != "" {
		for _, a := range as {
			a.Key = h.prefix + a.Key
			c.attrs = append(c.attrs, a)
		}
	} else {
		c.attrs = append(c.attrs, as...)
	}
	return &c
}
func (h *windowHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return h
	}
	c := *h
	c.prefix += name + "."
	return &c
}

func attrStrings(as []slog.Attr, prefix string) []string {
	var out []string
	for _, a := range as {
		out = append(out, attrString(a, prefix)...)
	}
	return out
}
func attrString(a slog.Attr, prefix string) []string {
	a.Value = a.Value.Resolve()
	key := prefix + a.Key
	if key == "" {
		return nil
	}
	if a.Value.Kind() == slog.KindGroup {
		var out []string
		for _, ga := range a.Value.Group() {
			out = append(out, attrString(ga, key+".")...)
		}
		return out
	}
	return []string{key + "=" + sanitize(valueString(a.Value))}
}
func valueString(v slog.Value) string {
	switch v.Kind() {
	case slog.KindString:
		return v.String()
	case slog.KindTime:
		return v.Time().Format(time.RFC3339)
	case slog.KindDuration:
		return v.Duration().String()
	case slog.KindAny:
		if err, ok := v.Any().(error); ok {
			return err.Error()
		}
		return fmt.Sprint(v.Any())
	default:
		return v.String()
	}
}
func sanitize(s string) string {
	if !strings.ContainsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' || r == '\t' || (unicode.IsControl(r) && r != '\x1b') }) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
func displayWidth(s string) int {
	w := 0
	for _, r := range s {
		if r >= 0x1100 {
			w += 2
		} else {
			w++
		}
	}
	return w
}
