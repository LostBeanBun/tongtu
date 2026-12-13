//go:build darwin || linux || windows

package sysproxy

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

// stateFile 是崩溃恢复用的落盘结构：接管前的原值 + 本轮接管的地址。
type stateFile struct {
	Saved   Values    `json:"saved"`
	Addr    string    `json:"addr"`
	SavedAt time.Time `json:"saved_at"`
}

// SavedAddr 返回状态文件里记录的接管地址（上一轮 Enable 写入的代理地址）。
func SavedAddr() (string, bool) {
	data, err := os.ReadFile(StatePath())
	if err != nil {
		return "", false
	}
	var sf stateFile
	if err := json.Unmarshal(data, &sf); err != nil || sf.Addr == "" {
		return "", false
	}
	return sf.Addr, true
}

func readState(path string) (*stateFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var sf stateFile
	if err := json.Unmarshal(data, &sf); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrStateCorrupt, err)
	}
	if sf.Addr == "" {
		return nil, ErrStateCorrupt
	}
	return &sf, nil
}

func writeState(path string, sf stateFile) error {
	data, err := json.Marshal(sf)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func peerHoldsSystemProxy(live *Values, st *stateFile, myAddr string, listening func(string) bool) bool {
	if st == nil || st.Addr == "" || st.Addr == myAddr {
		return false
	}
	return heldIn(live, st.Addr) && listening(st.Addr)
}

// addrListening 判断本机代理地址是否仍在监听（只接受回环地址）。
func addrListening(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	if err != nil || port == "" {
		return false
	}
	switch strings.ToLower(host) {
	case "localhost", "::1":
	default:
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			return false
		}
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, port), 300*time.Millisecond)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}
