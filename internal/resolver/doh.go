package resolver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

type Config struct {
	Endpoints      []string
	Timeout        time.Duration
	CacheMin       time.Duration
	CacheMax       time.Duration
	RemoteHosts    []string
	RemoteHostsTTL time.Duration
	StaticHosts    map[string][]string
}

// Health 描述单个 DoH 端点的健康状态。
type Health struct {
	Endpoint  string    `json:"endpoint"`
	OK        bool      `json:"ok"`
	LastOK    time.Time `json:"last_ok,omitempty"`
	LastError string    `json:"last_error,omitempty"`
}

type endpointState struct {
	lastOK  time.Time
	lastTry time.Time
	err     error
}

type cacheEntry struct {
	ips []net.IP
	exp time.Time
}

type dohAnswer struct {
	Name string `json:"name"`
	Type int    `json:"type"`
	TTL  uint32 `json:"TTL"`
	Data string `json:"data"`
}

type dohMessage struct {
	Status int         `json:"Status"`
	Answer []dohAnswer `json:"Answer"`
}

// Resolver 按端点顺序轮询 DoH 服务，失败端点自动降权，全部失败时回退系统 DNS。
type Resolver struct {
	cfg    Config
	client *http.Client
	log    *slog.Logger
	remote *remoteHosts
	static map[string][]net.IP
	mu     sync.Mutex
	cache  map[string]cacheEntry
	order  []string // 端点故障转移顺序
	state  map[string]endpointState
}

// New 创建 Resolver。
func New(cfg Config, log *slog.Logger) *Resolver {
	if cfg.Timeout <= 0 {
		cfg.Timeout = 5 * time.Second
	}
	if cfg.CacheMin <= 0 {
		cfg.CacheMin = time.Minute
	}
	if cfg.CacheMax <= 0 || cfg.CacheMax < cfg.CacheMin {
		cfg.CacheMax = 10 * time.Minute
	}
	if cfg.RemoteHostsTTL <= 0 {
		cfg.RemoteHostsTTL = 30 * time.Minute
	}
	if log == nil {
		log = slog.Default()
	}
	var remote *remoteHosts
	if len(cfg.RemoteHosts) > 0 {
		remote = newRemoteHosts(cfg.RemoteHosts, cfg.RemoteHostsTTL, &http.Client{Timeout: 15 * time.Second}, log)
	}
	static := make(map[string][]net.IP, len(cfg.StaticHosts))
	for h, raw := range cfg.StaticHosts {
		host := normalizeHost(h)
		if host == "" {
			continue
		}
		for _, s := range raw {
			ip := net.ParseIP(strings.TrimSpace(s))
			if ip == nil || ip.To4() == nil || !validIP(ip) {
				continue
			}
			static[host] = append(static[host], ip.To4())
		}
	}
	return &Resolver{
		cfg:    cfg,
		client: &http.Client{Timeout: cfg.Timeout},
		log:    log,
		remote: remote,
		static: static,
		cache:  make(map[string]cacheEntry),
		order:  append([]string(nil), cfg.Endpoints...),
		state:  make(map[string]endpointState),
	}
}

func (r *Resolver) mergeRemote(host string, out []net.IP) []net.IP {
	var extra []net.IP
	extra = append(extra, r.static[host]...)
	if r.remote != nil {
		extra = append(extra, r.remote.ips(host)...)
	}
	if len(extra) == 0 {
		return out
	}
	seen := make(map[string]bool, len(extra)+len(out))
	merged := make([]net.IP, 0, len(extra)+len(out))
	for _, ip := range extra {
		k := ip.String()
		if seen[k] {
			continue
		}
		seen[k] = true
		merged = append(merged, ip)
	}
	for _, ip := range out {
		k := ip.String()
		if seen[k] {
			continue
		}
		seen[k] = true
		merged = append(merged, ip)
	}
	return merged
}

// Lookup 查询 host 的地址，带缓存：先查 A（IPv4），端点正常应答但没有 A 记录时
func (r *Resolver) Lookup(ctx context.Context, host string) ([]net.IP, error) {
	host = normalizeHost(host)
	if host == "" {
		return nil, fmt.Errorf("空主机名")
	}
	if ips, ok := r.fromCache(host); ok {
		return ips, nil
	}
	var errs []string
	for _, ep := range r.unionOrder() {
		ips, ttl, err := r.queryBest(ctx, ep, host)
		if err != nil {
			if isNoRecord(err) {
				r.markOK(ep)
				continue
			}
			r.markFail(ep, err)
			errs = append(errs, fmt.Sprintf("%s: %v", ep, err))
			continue
		}
		r.markOK(ep)
		r.store(host, ips, ttl)
		return ips, nil
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		if len(errs) == 0 {
			return nil, fmt.Errorf("DoH 无该域名记录且系统 DNS 失败: %w", err)
		}
		return nil, fmt.Errorf("DoH 解析失败且系统 DNS 失败 (%s): %w", strings.Join(errs, "; "), err)
	}
	if len(errs) > 0 {
		r.log.Warn("DoH 端点全部失败，已回退系统 DNS", "host", host, "errors", errs)
	} else {
		r.log.Warn("DoH 各端点均无该域名记录，已回退系统 DNS", "host", host)
	}
	return ips, nil
}

// LookupPublic 与 Lookup 相同，但只保留公网 IPv4（供预热直连与批量解析使用）。
func (r *Resolver) LookupPublic(ctx context.Context, host string) ([]net.IP, error) {
	ips, err := r.Lookup(ctx, host)
	if err != nil {
		return nil, err
	}
	out := publicV4(ips)
	if len(out) == 0 {
		return nil, fmt.Errorf("%s 未解析到公网 IPv4 地址", host)
	}
	return out, nil
}

func publicV4(ips []net.IP) []net.IP {
	out := make([]net.IP, 0, len(ips))
	for _, ip := range ips {
		v4 := ip.To4()
		if v4 == nil {
			continue
		}
		if ip.IsPrivate() || ip.IsLoopback() || ip.IsUnspecified() {
			continue
		}
		out = append(out, v4)
	}
	return out
}

// LookupAll 并查全部 DoH 端点并合并去重，返回干净候选 IP（命中缓存时直接返回）。
func (r *Resolver) LookupAll(ctx context.Context, host string) []net.IP {
	host = normalizeHost(host)
	if host == "" {
		return nil
	}
	if ips, ok := r.fromCache(host); ok && len(ips) > 0 {
		return r.mergeRemote(host, ips)
	}
	ips := r.LookupAllUncached(ctx, host)
	if len(ips) > 0 {
		r.store(host, ips, r.cfg.CacheMin)
	}
	return ips
}

const lookupGraceWindow = 2 * time.Second

// LookupAllUncached 并查全部端点并合并去重（忽略缓存，命中缓存时也强制重查）。
// 用于优选 IP 探测：需要真实可用的候选，而非可能过期的缓存。
func (r *Resolver) LookupAllUncached(ctx context.Context, host string) []net.IP {
	type result struct {
		ep  string
		ips []net.IP
		ttl time.Duration
		err error
	}
	order := r.unionOrder()
	resCh := make(chan result, len(order))
	for _, ep := range order {
		go func(ep string) {
			ips, ttl, err := r.queryBest(context.WithoutCancel(ctx), ep, host)
			resCh <- result{ep: ep, ips: ips, ttl: ttl, err: err}
		}(ep)
	}
	seen := make(map[string]bool, len(order))
	var out []net.IP
	var minTTL time.Duration
	account := func(res result) bool {
		if res.err != nil {
			if isNoRecord(res.err) {
				r.markOK(res.ep)
				return false
			}
			if !errors.Is(res.err, context.Canceled) {
				r.markFail(res.ep, res.err)
			}
			return false
		}
		if len(res.ips) == 0 {
			r.markOK(res.ep)
			return false
		}
		r.markOK(res.ep)
		return true
	}
	accountLate := func(pending int) {
		for i := 0; i < pending; i++ {
			account(<-resCh)
		}
	}
	var graceC <-chan time.Time
	var graceTimer *time.Timer
	collect := func(res result) {
		if !account(res) {
			return
		}
		for _, ip := range res.ips {
			key := ip.String()
			if seen[key] || !validIP(ip) {
				continue
			}
			seen[key] = true
			out = append(out, ip)
		}
		if res.ttl > 0 && (minTTL == 0 || res.ttl < minTTL) {
			minTTL = res.ttl
		}
		if graceC == nil {
			graceTimer = time.NewTimer(lookupGraceWindow)
			graceC = graceTimer.C
		}
	}
	read := 0
loop:
	for read < len(order) {
		if graceC == nil {
			select {
			case res := <-resCh:
				collect(res)
				read++
			case <-ctx.Done():
				break loop // 调用方取消：立刻收手，在途结果交给 accountLate 记账
			}
			continue
		}
		select {
		case res := <-resCh:
			collect(res)
			read++
		case <-graceC:
			break loop // 宽限期到：用已有结果返回
		case <-ctx.Done():
			break loop
		}
	}
	if graceTimer != nil {
		graceTimer.Stop()
	}
	if pending := len(order) - read; pending > 0 {
		go accountLate(pending)
	}
	out = r.mergeRemote(host, out)
	if len(out) == 0 {
		return nil
	}
	r.store(host, out, minTTL)
	return out
}

// ResolveSet 并发解析一组主机名，返回 host -> 公网 IP 列表（解析失败的键不出现）。
func (r *Resolver) ResolveSet(ctx context.Context, hosts []string, workers int) map[string][]net.IP {
	if workers <= 0 {
		workers = 8
	}
	out := make(map[string][]net.IP, len(hosts))
	var mu sync.Mutex
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	for _, h := range hosts {
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			ips, err := r.LookupPublic(ctx, h)
			if err != nil || len(ips) == 0 {
				r.log.Warn("解析失败", "host", h, "err", err)
				return
			}
			mu.Lock()
			out[h] = ips
			mu.Unlock()
		}(h)
	}
	wg.Wait()
	return out
}

// Health 返回各 DoH 端点健康状态（按当前轮询顺序）。
func (r *Resolver) Health() []Health {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]Health, 0, len(r.order))
	for _, ep := range r.order {
		st := r.state[ep]
		h := Health{Endpoint: ep, OK: st.err == nil && !st.lastOK.IsZero(), LastOK: st.lastOK}
		if st.err != nil {
			h.LastError = st.err.Error()
		}
		out = append(out, h)
	}
	return out
}

// Reset 丢弃与旧网络绑定的解析状态：DNS 缓存、端点故障顺序与故障标记、远程 hosts 缓存。
func (r *Resolver) Reset() {
	r.mu.Lock()
	r.cache = make(map[string]cacheEntry)
	r.order = append([]string(nil), r.cfg.Endpoints...)
	r.state = make(map[string]endpointState)
	r.mu.Unlock()
	if r.remote != nil {
		r.remote.invalidate()
	}
	r.client.CloseIdleConnections()
}

const (
	qtypeA            = "A"
	qtypeAAAA         = "AAAA"
	rrTypeA           = 1
	rrTypeAAAA        = 28
	dnsStatusNXDomain = 3
)

var (
	errNoRecords = errors.New("无该类型记录")
	errNXDomain  = errors.New("域名不存在 (NXDOMAIN)")
)

func isNoRecord(err error) bool {
	return errors.Is(err, errNoRecords) || errors.Is(err, errNXDomain)
}

func (r *Resolver) query(ctx context.Context, endpoint, host, qtype string) ([]net.IP, time.Duration, error) {
	qctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(qctx, http.MethodGet, endpoint+"?name="+url.QueryEscape(host)+"&type="+qtype, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/dns-json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, 0, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, 0, err
	}
	var msg dohMessage
	if err := json.Unmarshal(body, &msg); err != nil {
		return nil, 0, fmt.Errorf("响应解析失败: %w", err)
	}
	if msg.Status == dnsStatusNXDomain {
		return nil, 0, fmt.Errorf("%w: %s", errNXDomain, host)
	}
	if msg.Status != 0 {
		return nil, 0, fmt.Errorf("DNS rcode %d", msg.Status)
	}
	rrType := rrTypeA
	if qtype == qtypeAAAA {
		rrType = rrTypeAAAA
	}
	var ips []net.IP
	var minTTL time.Duration
	for _, a := range msg.Answer {
		if a.Type != rrType {
			continue
		}
		ip := net.ParseIP(a.Data)
		if !validIP(ip) {
			continue
		}
		if rrType == rrTypeA {
			ip = ip.To4()
		}
		ips = append(ips, ip)
		if ttl := time.Duration(a.TTL) * time.Second; ttl > 0 && (minTTL == 0 || ttl < minTTL) {
			minTTL = ttl
		}
	}
	if len(ips) == 0 {
		return nil, 0, fmt.Errorf("无 %s 记录: %w", qtype, errNoRecords)
	}
	if minTTL < r.cfg.CacheMin {
		minTTL = r.cfg.CacheMin
	} else if minTTL > r.cfg.CacheMax {
		minTTL = r.cfg.CacheMax
	}
	return ips, minTTL, nil
}

func (r *Resolver) queryBest(ctx context.Context, endpoint, host string) ([]net.IP, time.Duration, error) {
	ips, ttl, err := r.query(ctx, endpoint, host, qtypeA)
	if !errors.Is(err, errNoRecords) {
		return ips, ttl, err
	}
	return r.query(ctx, endpoint, host, qtypeAAAA)
}

func (r *Resolver) fromCache(host string) ([]net.IP, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.cache[host]
	if !ok || !e.exp.After(time.Now()) {
		return nil, false
	}
	out := make([]net.IP, len(e.ips))
	copy(out, e.ips)
	return out, true
}

func (r *Resolver) store(host string, ips []net.IP, ttl time.Duration) {
	cp := make([]net.IP, len(ips))
	copy(cp, ips)
	r.mu.Lock()
	r.cache[host] = cacheEntry{ips: cp, exp: time.Now().Add(ttl)}
	r.mu.Unlock()
}

func (r *Resolver) snapshotOrder() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.order...)
}

func (r *Resolver) markFail(endpoint string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state[endpoint] = endpointState{err: err, lastTry: time.Now()}
	for i, v := range r.order {
		if v == endpoint && i < len(r.order)-1 {
			copy(r.order[i:], r.order[i+1:])
			r.order[len(r.order)-1] = endpoint
			break
		}
	}
}

func (r *Resolver) markOK(endpoint string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.state[endpoint] = endpointState{lastOK: time.Now(), lastTry: time.Now()}
}

const breakerCooldown = 90 * time.Second

func (r *Resolver) unionOrder() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	all := append([]string(nil), r.order...)
	now := time.Now()
	healthy := make([]string, 0, len(all))
	for _, ep := range all {
		st := r.state[ep]
		if st.err != nil && !st.lastTry.IsZero() && now.Sub(st.lastTry) < breakerCooldown {
			continue
		}
		healthy = append(healthy, ep)
	}
	if len(healthy) == 0 {
		return all
	}
	return healthy
}

func normalizeHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(h))
	return strings.TrimSuffix(h, ".")
}

func validIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return !ip.IsLoopback() && !ip.IsUnspecified() && !ip.IsMulticast() && !ip.IsLinkLocalUnicast()
}

type remoteHosts struct {
	urls     []string
	ttl      time.Duration
	client   *http.Client
	log      *slog.Logger
	mu       sync.Mutex
	entries  map[string][]net.IP
	fetched  time.Time
	fetching bool
	gen      uint64
}

func newRemoteHosts(urls []string, ttl time.Duration, client *http.Client, log *slog.Logger) *remoteHosts {
	if log == nil {
		log = slog.Default()
	}
	return &remoteHosts{urls: urls, ttl: ttl, client: client, log: log, entries: map[string][]net.IP{}}
}

func (rh *remoteHosts) ips(host string) []net.IP {
	rh.mu.Lock()
	defer rh.mu.Unlock()
	if len(rh.urls) > 0 && !rh.fetching && (rh.fetched.IsZero() || time.Since(rh.fetched) > rh.ttl) {
		rh.fetching = true
		gen := rh.gen
		go rh.refresh(gen)
	}
	out := rh.entries[host]
	if len(out) == 0 {
		return nil
	}
	cp := make([]net.IP, len(out))
	copy(cp, out)
	return cp
}

func (rh *remoteHosts) invalidate() {
	rh.mu.Lock()
	rh.gen++
	rh.entries = map[string][]net.IP{}
	rh.fetched = time.Time{}
	rh.fetching = false
	rh.mu.Unlock()
	rh.client.CloseIdleConnections()
}

func (rh *remoteHosts) refresh(gen uint64) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	entries := make(map[string][]net.IP)
	got := 0
	for _, u := range rh.urls {
		data, err := rh.fetch(ctx, u)
		if err != nil {
			rh.log.Warn("远程 hosts 源获取失败", "url", u, "err", err)
			continue
		}
		n := parseHosts(data, entries)
		rh.log.Info("远程 hosts 源已加载", "url", u, "entries", n)
		got++
	}
	rh.mu.Lock()
	defer rh.mu.Unlock()
	if gen != rh.gen {
		return
	}
	rh.fetching = false
	if got == 0 {
		rh.fetched = time.Now().Add(-rh.ttl / 2)
		return
	}
	rh.entries = entries
	rh.fetched = time.Now()
}

func (rh *remoteHosts) fetch(ctx context.Context, url string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "tongtu/1.0")
	resp, err := rh.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	return string(body), nil
}

func parseHosts(text string, out map[string][]net.IP) int {
	count := 0
	sc := bufio.NewScanner(strings.NewReader(text))
	sc.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for sc.Scan() {
		line := sc.Text()
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		ip := net.ParseIP(fields[0])
		if ip == nil || ip.To4() == nil || !validIP(ip) {
			continue
		}
		host := normalizeHost(fields[1])
		if host == "" {
			continue
		}
		if hasIP(out[host], ip.To4()) {
			continue
		}
		out[host] = append(out[host], ip.To4())
		count++
	}
	return count
}

func hasIP(ips []net.IP, ip net.IP) bool {
	for _, v := range ips {
		if v.Equal(ip) {
			return true
		}
	}
	return false
}
