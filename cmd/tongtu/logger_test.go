package main

import (
	"log/slog"
	"testing"
)

func TestParseLogLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"debug":   slog.LevelDebug,
		"info":    slog.LevelInfo,
		"warn":    slog.LevelWarn,
		"warning": slog.LevelWarn,
		"error":   slog.LevelError,
		"":        slog.LevelInfo,
		"verbose": slog.LevelInfo,
	}
	for in, want := range cases {
		if got := parseLogLevel(in); got != want {
			t.Errorf("parseLogLevel(%q) = %v，期望 %v", in, got, want)
		}
	}
}

func TestSetLogLevel(t *testing.T) {
	old := logLevel.Level()
	t.Cleanup(func() { logLevel.Set(old) })

	logLevel.Set(slog.LevelInfo)
	if !setLogLevel("debug") {
		t.Fatal("从 info 调到 debug 应报告变化")
	}
	if got := logLevel.Level(); got != slog.LevelDebug {
		t.Fatalf("日志级别 = %v，期望 debug", got)
	}
	if setLogLevel("debug") {
		t.Fatal("级别没变时不应报告变化")
	}
	setLogLevel("warning")
	if got := logLevel.Level(); got != slog.LevelWarn {
		t.Fatalf("日志级别 = %v，期望 warn", got)
	}
	setLogLevel("verbose")
	if got := logLevel.Level(); got != slog.LevelInfo {
		t.Fatalf("未知级别应回落到 info，实际 %v", got)
	}
}
