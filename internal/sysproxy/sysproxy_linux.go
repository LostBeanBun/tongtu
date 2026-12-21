//go:build linux

package sysproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const linuxCmdTimeout = 5 * time.Second

func runLinuxCmd(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), linuxCmdTimeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).CombinedOutput()
}

func outputLinuxCmd(name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), linuxCmdTimeout)
	defer cancel()
	return exec.CommandContext(ctx, name, args...).Output()
}

type linuxProxyState struct {
	Backend      string `json:"backend"` // "gnome" | "kde"
	Mode         string `json:"mode,omitempty"`
	HTTPHost     string `json:"http_host,omitempty"`
	HTTPPort     int    `json:"http_port,omitempty"`
	HTTPSHost    string `json:"https_host,omitempty"`
	HTTPSPort    int    `json:"https_port,omitempty"`
	IgnoreHosts  string `json:"ignore_hosts,omitempty"`
	KDEProxyType string `json:"kde_proxy_type,omitempty"`
	KDEHTTP      string `json:"kde_http,omitempty"`
	KDEHTTPS     string `json:"kde_https,omitempty"`
	KDENoProxy   string `json:"kde_no_proxy,omitempty"`
}

var (
	linuxBackendOnce sync.Once
	linuxBackendVal  string
)

func detectLinuxBackend() string {
	linuxBackendOnce.Do(func() {
		de := strings.ToLower(os.Getenv("XDG_CURRENT_DESKTOP") + " " + os.Getenv("DESKTOP_SESSION"))
		hasKDE := kdeWriteBin() != "" && kdeReadBin() != ""
		if strings.Contains(de, "kde") || strings.Contains(de, "plasma") {
			if hasKDE {
				linuxBackendVal = "kde"
				return
			}
		}
		if hasGnomeProxySchema() {
			linuxBackendVal = "gnome"
			return
		}
		if hasKDE {
			linuxBackendVal = "kde"
		}
	})
	return linuxBackendVal
}

func hasGnomeProxySchema() bool {
	if _, err := exec.LookPath("gsettings"); err != nil {
		return false
	}
	_, err := runLinuxCmd("gsettings", "get", "org.gnome.system.proxy", "mode")
	return err == nil
}

func kdeWriteBin() string {
	for _, b := range []string{"kwriteconfig6", "kwriteconfig5"} {
		if _, err := exec.LookPath(b); err == nil {
			return b
		}
	}
	return ""
}

func kdeReadBin() string {
	for _, b := range []string{"kreadconfig6", "kreadconfig5"} {
		if _, err := exec.LookPath(b); err == nil {
			return b
		}
	}
	return ""
}

func gsettingsGet(schema, key string) string {
	out, err := outputLinuxCmd("gsettings", "get", schema, key)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func unquoteGVariant(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'' {
		return s[1 : len(s)-1]
	}
	return s
}

func platformReadValues() (*Values, error) {
	backend := detectLinuxBackend()
	switch backend {
	case "gnome":
		return readGnomeValues()
	case "kde":
		return readKDEValues()
	default:
		return nil, fmt.Errorf("%w（未检测到 GNOME gsettings 或 KDE kwriteconfig，请使用 --no-sysproxy）", ErrUnsupported)
	}
}

func readGnomeValues() (*Values, error) {
	mode := unquoteGVariant(gsettingsGet("org.gnome.system.proxy", "mode"))
	httpHost := unquoteGVariant(gsettingsGet("org.gnome.system.proxy.http", "host"))
	httpPort, _ := strconv.Atoi(gsettingsGet("org.gnome.system.proxy.http", "port"))
	httpsHost := unquoteGVariant(gsettingsGet("org.gnome.system.proxy.https", "host"))
	httpsPort, _ := strconv.Atoi(gsettingsGet("org.gnome.system.proxy.https", "port"))
	ignore := gsettingsGet("org.gnome.system.proxy", "ignore-hosts")
	st := linuxProxyState{
		Backend:     "gnome",
		Mode:        mode,
		HTTPHost:    httpHost,
		HTTPPort:    httpPort,
		HTTPSHost:   httpsHost,
		HTTPSPort:   httpsPort,
		IgnoreHosts: ignore,
	}
	extra, _ := json.Marshal(st)
	v := &Values{ProxyEnable: ptr(uint(0)), Extra: extra}
	if mode == "manual" {
		switch {
		case httpHost != "" && httpPort > 0:
			v.ProxyEnable = ptr(uint(1))
			v.ProxyServer = ptr(net.JoinHostPort(httpHost, strconv.Itoa(httpPort)))
		case httpsHost != "" && httpsPort > 0:
			v.ProxyEnable = ptr(uint(1))
			v.ProxyServer = ptr(net.JoinHostPort(httpsHost, strconv.Itoa(httpsPort)))
		}
	}
	if ignore != "" {
		v.ProxyOverride = ptr(ignore)
	}
	return v, nil
}

func readKDEValues() (*Values, error) {
	bin := kdeReadBin()
	read := func(key string) string {
		out, err := outputLinuxCmd(bin, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", key)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(out))
	}
	st := linuxProxyState{
		Backend:      "kde",
		KDEProxyType: read("ProxyType"),
		KDEHTTP:      read("httpProxy"),
		KDEHTTPS:     read("httpsProxy"),
		KDENoProxy:   read("NoProxyFor"),
	}
	extra, _ := json.Marshal(st)
	v := &Values{ProxyEnable: ptr(uint(0)), Extra: extra}
	rawKDE := st.KDEHTTP
	if rawKDE == "" {
		rawKDE = st.KDEHTTPS
	}
	if st.KDEProxyType == "1" && rawKDE != "" {
		addr := strings.TrimPrefix(strings.TrimPrefix(rawKDE, "http://"), "https://")
		addr = strings.ReplaceAll(addr, " ", ":")
		v.ProxyEnable = ptr(uint(1))
		v.ProxyServer = ptr(addr)
	}
	if st.KDENoProxy != "" {
		v.ProxyOverride = ptr(st.KDENoProxy)
	}
	return v, nil
}

func platformEnable(addr string, prev *Values) error {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("无效代理地址 %q: %w", addr, err)
	}
	var prevState linuxProxyState
	backend := detectLinuxBackend()
	if prev != nil && len(prev.Extra) > 0 {
		if json.Unmarshal(prev.Extra, &prevState) == nil && prevState.Backend != "" {
			backend = prevState.Backend
		}
	}
	switch backend {
	case "gnome":
		ignoreHosts := mergeGnomeIgnoreHosts(prevState.IgnoreHosts)
		cmds := [][]string{
			{"gsettings", "set", "org.gnome.system.proxy.http", "host", host},
			{"gsettings", "set", "org.gnome.system.proxy.http", "port", portStr},
			{"gsettings", "set", "org.gnome.system.proxy.https", "host", host},
			{"gsettings", "set", "org.gnome.system.proxy.https", "port", portStr},
			{"gsettings", "set", "org.gnome.system.proxy", "ignore-hosts", ignoreHosts},
			{"gsettings", "set", "org.gnome.system.proxy", "mode", "manual"},
		}
		for _, args := range cmds {
			if out, err := runLinuxCmd(args[0], args[1:]...); err != nil {
				return fmt.Errorf("%s 失败: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
			}
		}
		return nil
	case "kde":
		bin := kdeWriteBin()
		if bin == "" {
			return errors.New("未找到 kwriteconfig5 / kwriteconfig6")
		}
		proxyURL := "http://" + addr
		writes := [][2]string{
			{"ProxyType", "1"},
			{"httpProxy", proxyURL},
			{"httpsProxy", proxyURL},
			{"NoProxyFor", mergeKDENoProxy(prevState.KDENoProxy)},
		}
		for _, kv := range writes {
			if out, err := runLinuxCmd(bin, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", kv[0], kv[1]); err != nil {
				return fmt.Errorf("%s 失败: %w: %s", bin, err, strings.TrimSpace(string(out)))
			}
		}
		notifyKDEReload()
		return nil
	default:
		return ErrUnsupported
	}
}

func platformRetarget(addr string, live, _ *Values) error {
	return platformEnable(addr, live)
}

func mergeGnomeIgnoreHosts(existing string) string {
	required := []string{"localhost", "127.0.0.0/8", "::1"}
	seen := make(map[string]bool)
	var items []string
	add := func(s string) {
		s = strings.TrimSpace(strings.Trim(s, "'\""))
		if s == "" {
			return
		}
		low := strings.ToLower(s)
		if seen[low] {
			return
		}
		seen[low] = true
		items = append(items, s)
	}
	trimmed := strings.TrimSpace(existing)
	if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
		for _, part := range strings.Split(trimmed[1:len(trimmed)-1], ",") {
			add(part)
		}
	}
	for _, r := range required {
		add(r)
	}
	quoted := make([]string, len(items))
	for i, s := range items {
		quoted[i] = "'" + strings.ReplaceAll(s, "'", "") + "'"
	}
	return "[" + strings.Join(quoted, ", ") + "]"
}

func mergeKDENoProxy(existing string) string {
	required := []string{"localhost", "127.0.0.1", "::1"}
	seen := make(map[string]bool)
	var items []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		low := strings.ToLower(s)
		if seen[low] {
			return
		}
		seen[low] = true
		items = append(items, s)
	}
	for _, part := range strings.Split(existing, ",") {
		add(part)
	}
	for _, r := range required {
		add(r)
	}
	return strings.Join(items, ",")
}

func platformRestore(target *Values) error {
	var st linuxProxyState
	if target != nil && len(target.Extra) > 0 {
		_ = json.Unmarshal(target.Extra, &st)
	}
	if st.Backend == "" {
		st.Backend = detectLinuxBackend()
	}
	switch st.Backend {
	case "gnome":
		mode := st.Mode
		if mode == "" {
			mode = "none"
		}
		var errs []error
		setG := func(args ...string) {
			if out, err := runLinuxCmd("gsettings", args...); err != nil {
				errs = append(errs, fmt.Errorf("gsettings %s 失败: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out))))
			}
		}
		if st.HTTPHost != "" {
			setG("set", "org.gnome.system.proxy.http", "host", st.HTTPHost)
		}
		if st.HTTPPort > 0 {
			setG("set", "org.gnome.system.proxy.http", "port", strconv.Itoa(st.HTTPPort))
		}
		if st.HTTPSHost != "" {
			setG("set", "org.gnome.system.proxy.https", "host", st.HTTPSHost)
		}
		if st.HTTPSPort > 0 {
			setG("set", "org.gnome.system.proxy.https", "port", strconv.Itoa(st.HTTPSPort))
		}
		if st.IgnoreHosts != "" {
			setG("set", "org.gnome.system.proxy", "ignore-hosts", st.IgnoreHosts)
		}
		setG("set", "org.gnome.system.proxy", "mode", mode)
		return errors.Join(errs...)
	case "kde":
		bin := kdeWriteBin()
		if bin == "" {
			return errors.New("未找到 kwriteconfig5 / kwriteconfig6")
		}
		ptype := st.KDEProxyType
		if ptype == "" {
			ptype = "0"
		}
		var errs []error
		for _, kv := range [][2]string{
			{"httpProxy", st.KDEHTTP},
			{"httpsProxy", st.KDEHTTPS},
			{"NoProxyFor", st.KDENoProxy},
			{"ProxyType", ptype},
		} {
			if out, err := runLinuxCmd(bin, "--file", "kioslaverc", "--group", "Proxy Settings", "--key", kv[0], kv[1]); err != nil {
				errs = append(errs, fmt.Errorf("还原 KDE %s 失败: %w: %s", kv[0], err, strings.TrimSpace(string(out))))
			}
		}
		notifyKDEReload()
		return errors.Join(errs...)
	default:
		return ErrUnsupported
	}
}

func notifyKDEReload() {
	if _, err := exec.LookPath("dbus-send"); err == nil {
		_, _ = runLinuxCmd("dbus-send", "--type=signal", "/KIO/Scheduler",
			"org.kde.KIO.Scheduler.reparseConfiguration", "string:")
	}
}
