//go:build darwin

package sysproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"strings"
	"time"
)

type darwinServiceState struct {
	Service       string   `json:"service"`
	WebEnabled    bool     `json:"web_enabled"`
	WebServer     string   `json:"web_server"`
	WebPort       string   `json:"web_port"`
	SecureEnabled bool     `json:"secure_enabled"`
	SecureServer  string   `json:"secure_server"`
	SecurePort    string   `json:"secure_port"`
	Bypass        []string `json:"bypass,omitempty"`
}

var darwinRequiredBypass = []string{"localhost", "127.0.0.1", "::1"}

var runNetworksetup = func(args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "networksetup", args...).CombinedOutput()
}

func listDarwinServices() ([]string, error) {
	out, err := runNetworksetup("-listallnetworkservices")
	if err != nil {
		return nil, fmt.Errorf("执行 networksetup 失败: %w: %s", err, strings.TrimSpace(string(out)))
	}
	var services []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "An asterisk") || strings.HasPrefix(line, "*") {
			continue
		}
		services = append(services, line)
	}
	if len(services) == 0 {
		return nil, errors.New("未找到可用的 macOS 网络服务")
	}
	return services, nil
}

func parseNetworksetupProxy(out string) (enabled bool, server, port string) {
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		switch k {
		case "Enabled":
			enabled = strings.EqualFold(v, "Yes")
		case "Server":
			server = v
		case "Port":
			port = v
		}
	}
	return enabled, server, port
}

func readDarwinService(svc string) (darwinServiceState, error) {
	st := darwinServiceState{Service: svc}
	webOut, err := runNetworksetup("-getwebproxy", svc)
	if err != nil {
		return st, err
	}
	st.WebEnabled, st.WebServer, st.WebPort = parseNetworksetupProxy(string(webOut))
	secOut, err := runNetworksetup("-getsecurewebproxy", svc)
	if err != nil {
		return st, err
	}
	st.SecureEnabled, st.SecureServer, st.SecurePort = parseNetworksetupProxy(string(secOut))
	bypOut, err := runNetworksetup("-getproxybypassdomains", svc)
	if err == nil {
		for _, line := range strings.Split(string(bypOut), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "There aren't any") {
				continue
			}
			st.Bypass = append(st.Bypass, line)
		}
	}
	return st, nil
}

func platformReadValues() (*Values, error) {
	services, err := listDarwinServices()
	if err != nil {
		return nil, err
	}
	var states []darwinServiceState
	for _, svc := range services {
		st, err := readDarwinService(svc)
		if err != nil {
			continue
		}
		states = append(states, st)
	}
	if len(states) == 0 {
		return nil, errors.New("无法读取 macOS 网络服务代理状态")
	}
	extra, err := json.Marshal(states)
	if err != nil {
		return nil, err
	}
	v := &Values{
		ProxyEnable: ptr(uint(0)),
		Extra:       extra,
	}
	for _, st := range states {
		if st.WebEnabled && st.WebServer != "" && st.WebPort != "" {
			v.ProxyEnable = ptr(uint(1))
			v.ProxyServer = ptr(net.JoinHostPort(st.WebServer, st.WebPort))
			if len(st.Bypass) > 0 {
				v.ProxyOverride = ptr(strings.Join(st.Bypass, ","))
			}
			break
		}
		if st.SecureEnabled && st.SecureServer != "" && st.SecurePort != "" {
			v.ProxyEnable = ptr(uint(1))
			v.ProxyServer = ptr(net.JoinHostPort(st.SecureServer, st.SecurePort))
			if len(st.Bypass) > 0 {
				v.ProxyOverride = ptr(strings.Join(st.Bypass, ","))
			}
			break
		}
	}
	return v, nil
}

func platformEnable(addr string, prev *Values) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("无效代理地址 %q: %w", addr, err)
	}
	var prevStates []darwinServiceState
	if prev != nil && len(prev.Extra) > 0 {
		_ = json.Unmarshal(prev.Extra, &prevStates)
	}
	bypassBySvc := make(map[string][]string, len(prevStates))
	var services []string
	for _, st := range prevStates {
		services = append(services, st.Service)
		bypassBySvc[st.Service] = st.Bypass
	}
	if len(services) == 0 {
		services, err = listDarwinServices()
		if err != nil {
			return err
		}
	}
	var applied int
	var lastErr error
	for _, svc := range services {
		var serviceErr error
		for _, args := range [][]string{
			{"-setwebproxy", svc, host, port}, {"-setsecurewebproxy", svc, host, port},
			{"-setproxybypassdomains", svc},
			{"-setwebproxystate", svc, "on"}, {"-setsecurewebproxystate", svc, "on"},
		} {
			if args[0] == "-setproxybypassdomains" {
				args = append(args, mergeDarwinBypass(bypassBySvc[svc])...)
			}
			out, runErr := runNetworksetup(args...)
			if runErr != nil {
				serviceErr = fmt.Errorf("%s %s: %w: %s", svc, args[0], runErr, strings.TrimSpace(string(out)))
				break
			}
		}
		if serviceErr != nil {
			lastErr = serviceErr
			continue
		}
		applied++
	}
	if applied != len(services) {
		if lastErr != nil {
			return fmt.Errorf("仅接管 %d/%d 个 macOS 网络服务: %w", applied, len(services), lastErr)
		}
		return errors.New("未能完整接管所有 macOS 网络服务")
	}
	return nil
}

func platformRetarget(addr string, live, _ *Values) error {
	return platformEnable(addr, live)
}

func platformRestore(target *Values) error {
	var states []darwinServiceState
	if target != nil && len(target.Extra) > 0 {
		if err := json.Unmarshal(target.Extra, &states); err != nil {
			return err
		}
	}
	if len(states) == 0 {
		services, err := listDarwinServices()
		if err != nil {
			return err
		}
		var errs []error
		succeeded := 0
		for _, svc := range services {
			wOut, wErr := runNetworksetup("-setwebproxystate", svc, "off")
			sOut, sErr := runNetworksetup("-setsecurewebproxystate", svc, "off")
			if wErr != nil {
				errs = append(errs, fmt.Errorf("%s 关闭 HTTP 代理失败: %w: %s", svc, wErr, strings.TrimSpace(string(wOut))))
			}
			if sErr != nil {
				errs = append(errs, fmt.Errorf("%s 关闭 HTTPS 代理失败: %w: %s", svc, sErr, strings.TrimSpace(string(sOut))))
			}
			if wErr == nil && sErr == nil {
				succeeded++
			}
		}
		if succeeded == 0 && len(errs) > 0 {
			return errors.Join(errs...)
		}
		return nil
	}
	var lastErr error
	apply := func(service, operation string, args ...string) {
		out, err := runNetworksetup(args...)
		if err != nil {
			lastErr = errors.Join(lastErr, fmt.Errorf("%s %s 失败: %w: %s", service, operation, err, strings.TrimSpace(string(out))))
		}
	}
	for _, st := range states {
		if st.WebServer != "" && st.WebPort != "" && st.WebPort != "0" {
			apply(st.Service, "设置 HTTP 代理", "-setwebproxy", st.Service, st.WebServer, st.WebPort)
		}
		webState := "off"
		if st.WebEnabled {
			webState = "on"
		}
		apply(st.Service, "还原 HTTP 代理", "-setwebproxystate", st.Service, webState)
		if st.SecureServer != "" && st.SecurePort != "" && st.SecurePort != "0" {
			apply(st.Service, "设置 HTTPS 代理", "-setsecurewebproxy", st.Service, st.SecureServer, st.SecurePort)
		}
		secState := "off"
		if st.SecureEnabled {
			secState = "on"
		}
		apply(st.Service, "还原 HTTPS 代理", "-setsecurewebproxystate", st.Service, secState)
		if len(st.Bypass) == 0 {
			apply(st.Service, "还原绕过列表", "-setproxybypassdomains", st.Service, "Empty")
		} else {
			args := append([]string{"-setproxybypassdomains", st.Service}, st.Bypass...)
			apply(st.Service, "还原绕过列表", args...)
		}
	}
	return lastErr
}

func mergeDarwinBypass(existing []string) []string {
	seen := make(map[string]bool, len(existing)+len(darwinRequiredBypass))
	var out []string
	add := func(s string) {
		if s == "" {
			return
		}
		low := strings.ToLower(s)
		if seen[low] {
			return
		}
		seen[low] = true
		out = append(out, s)
	}
	for _, s := range existing {
		add(s)
	}
	for _, s := range darwinRequiredBypass {
		add(s)
	}
	return out
}
