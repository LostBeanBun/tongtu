//go:build darwin

package autostart

import (
	"context"
	"encoding/xml"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	runPlistName     = "com.tongtu.agent.plist"
	recoverPlistName = "com.tongtu.recover.plist"
	runLabel         = "com.tongtu.agent"
	recoverLabel     = "com.tongtu.recover"
)

var runLaunchctl = func(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "launchctl", args...).CombinedOutput()
}

// EnableRun 由 autostart_unix.go 统一实现，这里提供 LaunchAgent 钩子。

// runEntry 返回开机自启的 plist 路径与 Label。
func runEntry() (string, string, error) {
	p, err := plistPath(runPlistName)
	return p, runLabel, err
}

// recoverEntry 返回登录自愈的 plist 路径与 Label。
func recoverEntry() (string, string, error) {
	p, err := plistPath(recoverPlistName)
	return p, recoverLabel, err
}

func installEntry(path, label, cmdLine string) error {
	return writePlist(path, label, splitCmdArgs(cmdLine))
}

func removeEntry(path, label string) error {
	if err := removeIfExists(path); err != nil {
		return err
	}
	_, _ = runLaunchctl("bootout", launchDomain()+"/"+label)
	return nil
}

func readEntryCmd(path string) (string, error) { return readPlistCmd(path) }

func launchDomain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

func plistPath(name string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("无法确定用户主目录")
	}
	return filepath.Join(home, "Library", "LaunchAgents", name), nil
}

func writePlist(path, label string, args []string) error {
	if len(args) == 0 {
		return errors.New("自启命令不能为空")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	b.WriteString("\t<key>Label</key>\n\t<string>" + xmlEscape(label) + "</string>\n")
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	for _, a := range args {
		b.WriteString("\t\t<string>" + xmlEscape(a) + "</string>\n")
	}
	b.WriteString("\t</array>\n")
	b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	b.WriteString("</dict>\n</plist>\n")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(b.String()), 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	// 不在此处调用 launchctl bootstrap：LaunchAgents 中的 RunAtLoad=true 条目
	// 会在下次用户登录时由 launchd 自动加载；立刻 bootstrap 会马上重复拉起
	// 第二个主实例（agent）或立即执行 __recover 把自己清掉（recover）。
	return nil
}

func readPlistCmd(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		return "", err
	}
	dec := xml.NewDecoder(strings.NewReader(string(data)))
	var args []string
	inArray := false
	for {
		tok, err := dec.Token()
		if err != nil {
			break
		}
		switch el := tok.(type) {
		case xml.StartElement:
			if el.Name.Local == "array" {
				inArray = true
			} else if inArray && el.Name.Local == "string" {
				var s string
				if dec.DecodeElement(&s, &el) == nil {
					args = append(args, s)
				}
			}
		case xml.EndElement:
			if el.Name.Local == "array" {
				inArray = false
			}
		}
	}
	if len(args) == 0 {
		return "", nil
	}
	return strconv.Quote(args[0]) + " " + strings.Join(args[1:], " "), nil
}

func xmlEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func splitCmdArgs(cmdLine string) []string {
	s := strings.TrimSpace(cmdLine)
	if s == "" {
		return nil
	}
	if strings.HasPrefix(s, `"`) {
		if end := strings.Index(s[1:], `"`); end >= 0 {
			exe := s[1 : 1+end]
			rest := strings.Fields(s[1+end+1:])
			return append([]string{exe}, rest...)
		}
	}
	return strings.Fields(s)
}
