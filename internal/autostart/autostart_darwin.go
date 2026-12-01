//go:build darwin

package autostart

import (
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	runPlistName     = "com.tongtu.agent.plist"
	recoverPlistName = "com.tongtu.recover.plist"
	runLabel         = "com.tongtu.agent"
	recoverLabel     = "com.tongtu.recover"
)

var runLaunchctl = func(args ...string) ([]byte, error) {
	return exec.Command("launchctl", args...).CombinedOutput()
}

// Info 描述当前的开机自启配置。
type Info struct {
	RunCmd string `json:"run_cmd"`
}

// CommandLine 生成自启命令行："<exe>" start --hidden。
func CommandLine(exe string) string {
	return `"` + exe + `" start --hidden`
}

// RecoverCommand 生成「断电自愈」命令行："<exe>" __recover。
func RecoverCommand(exe string) string {
	return `"` + exe + `" __recover`
}

// EnableRun 写入 ~/Library/LaunchAgents/com.tongtu.agent.plist（登录时自动启动）。
func EnableRun(cmdLine string) error {
	p, err := plistPath(runPlistName)
	if err != nil {
		return err
	}
	return writePlist(p, runLabel, splitCmdArgs(cmdLine))
}

// DisableRun 移除开机自启 LaunchAgent（不存在时无操作）。
func DisableRun() error {
	p, err := plistPath(runPlistName)
	if err != nil {
		return err
	}
	if err := removeIfExists(p); err != nil {
		return err
	}
	_, _ = runLaunchctl("bootout", launchDomain(), runLabel)
	return nil
}

// RunCommand 读取当前开机自启命令（未设置返回空串）。
func RunCommand() (string, error) {
	p, err := plistPath(runPlistName)
	if err != nil {
		return "", err
	}
	return readPlistCmd(p)
}

// Query 读取当前开机自启配置。
func Query() (Info, error) {
	rc, err := RunCommand()
	if err != nil {
		return Info{}, err
	}
	return Info{RunCmd: rc}, nil
}

// SetRunOnce 登记登录自愈 LaunchAgent（值相同时跳过写入）。
func SetRunOnce(cmdLine string) error {
	p, err := plistPath(recoverPlistName)
	if err != nil {
		return err
	}
	if cur, err := readPlistCmd(p); err == nil && cur == cmdLine {
		return nil
	}
	return writePlist(p, recoverLabel, splitCmdArgs(cmdLine))
}

// ClearRunOnce 移除登录自愈 LaunchAgent。
func ClearRunOnce() error {
	p, err := plistPath(recoverPlistName)
	if err != nil {
		return err
	}
	if err := removeIfExists(p); err != nil {
		return err
	}
	// plist 删除后立即从当前 launchd domain 卸载，避免本次登录期间仍再次触发。
	_, _ = runLaunchctl("bootout", launchDomain(), recoverLabel)
	return nil
}

func launchDomain() string { return "gui/" + strconv.Itoa(os.Getuid()) }

// RunOnceCommand 读取登录自愈命令。
func RunOnceCommand() (string, error) {
	p, err := plistPath(recoverPlistName)
	if err != nil {
		return "", err
	}
	return readPlistCmd(p)
}

func plistPath(name string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "", errors.New("无法确定用户主目录")
	}
	return filepath.Join(home, "Library", "LaunchAgents", name), nil
}

func removeIfExists(path string) error {
	err := os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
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
	// 文件可能已被 launchd 加载（例如命令路径更新）；先卸载旧定义，再载入新定义。
	_, _ = runLaunchctl("bootout", launchDomain(), label)
	if out, err := runLaunchctl("bootstrap", launchDomain(), path); err != nil {
		return fmt.Errorf("加载 LaunchAgent %s 失败: %w: %s", label, err, strings.TrimSpace(string(out)))
	}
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
	// 解析 <array><string>...</string></array> 中的 ProgramArguments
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
