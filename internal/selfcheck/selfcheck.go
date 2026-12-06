// Package selfcheck 对「加速是否真的生效」做一次端到端体检。
package selfcheck

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"tongtu/internal/resolver"
	"tongtu/internal/rules"
)

// DefaultHosts 是默认的体检域名：Steam 与 GitHub 及其主要附属站点。
var DefaultHosts = []string{
	"steamcommunity.com",
	"www.steamcommunity.com",
	"help.steamcommunity.com",
	"store.steampowered.com",
	"login.steampowered.com",
	"cdn.steamstatic.com",
	"avatars.steamstatic.com",
	"github.com",
	"api.github.com",
	"codeload.github.com",
	"raw.githubusercontent.com",
	"objects.githubusercontent.com",
	"avatars.githubusercontent.com",
	"gist.githubusercontent.com",
	"gist.github.com",
}

// Verdict 是单个域名的体检结论。
type Verdict int

const (
	VerdictOK Verdict = iota
	VerdictDirectOnly
	VerdictFail
)

// Word 返回结论的中文说法（命令行与窗口共用同一套措辞）。
func (v Verdict) Word() string {
	switch v {
	case VerdictOK:
		return "可用"
	case VerdictDirectOnly:
		return "仅直连"
	default:
		return "不通"
	}
}

// Row 是一个域名的体检结果（纯数据，便于单测与多处复用）。
type Row struct {
	Host        string
	IP          string // 干净解析出的首选 IP（有多个候选时形如 "1.2.3.4 +2"）
	DNSMs       int64
	DNSOK       bool
	TCP         string // "42ms" / "不可达"
	TCPOK       bool
	Direct      string // "HTTP 200" / "失败: 超时"
	DirectOK    bool
	Proxy       string // 同上；未测时为空
	ProxyOK     bool
	ProxyTested bool
	MITM        string // "✓" / "–" / "未启用"
	Verdict     Verdict
}

// Describe 把一行的各列串成一句人话。
func (r Row) Describe() string {
	var parts []string
	if r.DNSOK {
		parts = append(parts, fmt.Sprintf("解析 %s（%dms）", r.IP, r.DNSMs))
		parts = append(parts, "TCP "+r.TCP)
	} else {
		parts = append(parts, "解析失败")
	}
	parts = append(parts, "直连 "+r.Direct)
	if r.ProxyTested {
		parts = append(parts, "经代理 "+r.Proxy)
	}
	if r.MITM != "" && r.MITM != "未启用" {
		parts = append(parts, "反代 "+r.MITM)
	}
	return strings.Join(parts, " · ")
}

// Summary 汇总一次体检：每种结论各多少个域名。
func Summary(rows []Row) string {
	if len(rows) == 0 {
		return "没有可体检的域名"
	}
	var ok, direct, fail, untested, noDNS int
	for _, r := range rows {
		switch r.Verdict {
		case VerdictOK:
			ok++
		case VerdictDirectOnly:
			direct++
		default:
			fail++
		}
		if !r.ProxyTested {
			untested++
		}
		if !r.DNSOK {
			noDNS++
		}
	}
	s := fmt.Sprintf("%d 个域名：%d 可用", len(rows), ok)
	if direct > 0 {
		s += fmt.Sprintf(" · %d 仅直连", direct)
	}
	if fail > 0 {
		s += fmt.Sprintf(" · %d 不通", fail)
	}
	if untested == len(rows) {
		if noDNS == len(rows) {
			s += "（解析失败，未测经代理）"
		} else {
			s += "（本地代理未运行，只测了直连）"
		}
	}
	return s
}

// Prober 是一次体检所需的全部输入。
type Prober struct {
	Res          *resolver.Resolver
	Listen       string // 本地代理地址（经代理测试用）
	ProxyUp      bool   // 本地代理是否在运行
	MITMOn       bool   // 无 SNI 反代是否启用
	MITMPatterns []string
	Timeout      time.Duration // 单个域名的总超时（<=0 时用 20 秒）
}

// Run 逐个域名体检；ctx 取消时立刻收手（已测出的行照常返回）。
func (p *Prober) Run(ctx context.Context, hosts []string) []Row {
	rows := make([]Row, 0, len(hosts))
	for _, h := range hosts {
		if ctx.Err() != nil {
			break
		}
		rows = append(rows, p.probe(ctx, h))
	}
	return rows
}

func (p *Prober) probe(ctx context.Context, host string) Row {
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r := Row{Host: host, MITM: mitmMark(p.MITMOn, p.MITMPatterns, host)}
	t0 := time.Now()
	ips := p.Res.LookupAll(ctx, host)
	r.DNSMs = time.Since(t0).Milliseconds()
	if len(ips) == 0 {
		r.Direct, r.Proxy = "未测（解析失败）", "未测（解析失败）"
		r.Verdict = VerdictFail
		return r
	}
	r.DNSOK = true
	r.IP = ips[0].String()
	if len(ips) > 1 {
		r.IP = fmt.Sprintf("%s +%d", ips[0], len(ips)-1)
	}
	t1 := time.Now()
	if conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort(ips[0].String(), "443")); err == nil {
		r.TCPOK = true
		r.TCP = fmt.Sprintf("%dms", time.Since(t1).Milliseconds())
		_ = conn.Close()
	} else {
		r.TCP = "不可达"
	}
	if s, err := httpsDirect(ctx, host); err != nil {
		r.Direct = "失败: " + shortErr(err)
	} else {
		r.DirectOK, r.Direct = true, s
	}
	if p.ProxyUp {
		r.ProxyTested = true
		if s, err := httpsViaProxy(ctx, p.Listen, host); err != nil {
			r.Proxy = "失败: " + shortErr(err)
		} else {
			r.ProxyOK, r.Proxy = true, s
		}
	}
	switch {
	case r.ProxyOK:
		r.Verdict = VerdictOK
	case !p.ProxyUp && r.DirectOK:
		r.Verdict = VerdictOK // 本地代理没跑：直连通就是「能用」，只是没加速
	case r.DirectOK:
		r.Verdict = VerdictDirectOnly
	default:
		r.Verdict = VerdictFail
	}
	return r
}

func mitmMark(mitmOn bool, patterns []string, host string) string {
	if !mitmOn {
		return "未启用"
	}
	if rules.MatchPatterns(host, patterns) {
		return "✓"
	}
	return "–"
}

func httpsDirect(ctx context.Context, host string) (string, error) {
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:               nil, // 关键：绕开系统代理与本地代理，看真实直连结果
			TLSHandshakeTimeout: 8 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 10 * time.Second,
	}
	return doHTTPS(ctx, client, host)
}

func httpsViaProxy(ctx context.Context, proxyAddr, host string) (string, error) {
	u, err := url.Parse("http://" + proxyAddr)
	if err != nil {
		return "", err
	}
	client := &http.Client{
		Transport: &http.Transport{
			Proxy:               http.ProxyURL(u),
			TLSHandshakeTimeout: 8 * time.Second,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 10 * time.Second,
	}
	return doHTTPS(ctx, client, host)
}

func doHTTPS(ctx context.Context, client *http.Client, host string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+"/", nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
	return fmt.Sprintf("HTTP %d", resp.StatusCode), nil
}

func shortErr(err error) string {
	s := strings.ReplaceAll(err.Error(), "\n", " ")
	if len(s) > 48 {
		s = s[:48] + "…"
	}
	return s
}
