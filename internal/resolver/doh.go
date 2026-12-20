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
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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
	LatencyMs int64     `json:"latency_ms,omitempty"` // 成功请求的平均耗时（EWMA）
}

// Stats 汇总解析器的缓存、合并与回退计数，供状态诊断使用。
type Stats struct {
	CacheHits       int64 `json:"cache_hits"`       // 命中 DNS 缓存
	CacheMisses     int64 `json:"cache_misses"`     // 未命中缓存、发起解析
	NegativeHits    int64 `json:"negative_hits"`    // 命中负缓存（近期确认解析失败的域名）
	Coalesced       int64 `json:"coalesced"`        // 并发解析被合并（直接等待同一次查询）
	SystemFallbacks int64 `json:"system_fallbacks"` // DoH 不可用/无记录后回退系统 DNS
}

type endpointState struct {
	lastOK  time.Time
	lastTry time.Time
	latency time.Duration // 成功请求耗时的指数滑动平均（EWMA）
	err     error
}

// flight 是一次进行中的同名解析（Lookup 或 LookupAllUncached），
// 后来者直接等待它的结果，避免同时打满所有 DoH 端点。
type flight struct {
	done     chan struct{}
	ips      []net.IP
	err      error
	canceled bool // 发起者被取消：等待者应重试，而不是收下取消错误
}

type statsCounters struct {
	cacheHits       atomic.Int64
	cacheMisses     atomic.Int64
	negativeHits    atomic.Int64
	coalesced       atomic.Int64
	systemFallbacks atomic.Int64
}

type cacheEntry struct {
	ips []net.IP
	exp time.Time
}

// negativeEntry 记录一次「确认解析失败」的短时负缓存：
// 只缓存所有 DoH 端点都明确回答无记录、且系统 DNS 也失败的域名，避免瞬时网络问题被放大。
type negativeEntry struct {
	err error
	exp time.Time
}

// negativeTTL 是负缓存的存活时间。取值保守：域名恢复后最多等这么久就会重新解析。
const negativeTTL = 10 * time.Second

// 缓存容量上限：长时间运行（尤其浏览器访问大量长尾域名）时，过期条目不会自己消失，
// 无上限会让 map 一直变大。达到上限时先清理过期条目，仍然满就淘汰一条随机条目。
const (
	maxCacheEntries    = 4096
	maxNegativeEntries = 1024
)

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
	mu     sync.RWMutex
	gen    uint64 // Reset 时递增，避免旧网络的在途结果污染新状态
	cache  map[string]cacheEntry
	neg    map[string]negativeEntry
	order  []string // 端点故障转移顺序
	state  map[string]endpointState

	flightMu   sync.Mutex
	lookups    map[string]*flight // 进行中的 Lookup（按主机名合并）
	allFlights map[string]*flight // 进行中的 LookupAllUncached

	stats statsCounters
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
		remote = newRemoteHosts(cfg.RemoteHosts, cfg.RemoteHostsTTL, &http.Client{
			Timeout:   15 * time.Second,
			Transport: &http.Transport{Proxy: nil},
		}, log)
	}
	static := make(map[string][]net.IP, len(cfg.StaticHosts))
	for h, raw := range cfg.StaticHosts {
		for _, s := range raw {
			addHostIP(static, h, s, true)
		}
	}
	return &Resolver{
		cfg: cfg,
		client: &http.Client{
			Timeout: cfg.Timeout,
			Transport: &http.Transport{
				Proxy:               nil, // DoH 必须直连，防止环境变量 HTTP_PROXY 指向自身造成死循环
				MaxIdleConns:        64,
				IdleConnTimeout:     90 * time.Second,
				TLSHandshakeTimeout: 5 * time.Second,
			},
		},
		log:        log,
		remote:     remote,
		static:     static,
		cache:      make(map[string]cacheEntry),
		neg:        make(map[string]negativeEntry),
		order:      append([]string(nil), cfg.Endpoints...),
		state:      make(map[string]endpointState),
		lookups:    make(map[string]*flight),
		allFlights: make(map[string]*flight),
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
	for _, list := range [][]net.IP{extra, out} {
		for _, ip := range list {
			k := ip.String()
			if seen[k] {
				continue
			}
			seen[k] = true
			merged = append(merged, ip)
		}
	}
	return merged
}

// Lookup 查询 host 的地址，带缓存：先查 A（IPv4），端点正常应答但没有 A 记录时
// 再查 AAAA。并发查询同一域名会合并成一次上游请求。
func (r *Resolver) Lookup(ctx context.Context, host string) ([]net.IP, error) {
	host = normalizeHost(host)
	if host == "" {
		return nil, fmt.Errorf("空主机名")
	}
	if ips, ok := r.fromCache(host); ok {
		r.stats.cacheHits.Add(1)
		return ips, nil
	}
	if err, ok := r.negativeFromCache(host); ok {
		r.stats.negativeHits.Add(1)
		return nil, err
	}
	r.stats.cacheMisses.Add(1)
	for {
		fl, leader := r.join(flightLookup, host)
		if !leader {
			r.stats.coalesced.Add(1)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-fl.done:
				if fl.canceled {
					// 发起者被取消（例如浏览器提前断开），等待者不能跟着失败：
					// 自己重新发起一次，避免把取消当成解析结果。
					continue
				}
				return cloneIPs(fl.ips), fl.err
			}
		}
		ips, err := r.lookupUncoalesced(ctx, host)
		r.finish(flightLookup, host, fl, ips, err, ctx.Err() != nil)
		return ips, err
	}
}

func (r *Resolver) lookupUncoalesced(ctx context.Context, host string) ([]net.IP, error) {
	gen := r.currentGen()
	var errs []string
	for _, ep := range r.unionOrder() {
		ips, ttl, err := r.queryBest(ctx, ep, host, gen)
		if err != nil {
			if isNoRecord(err) {
				r.markOKGen(gen, ep)
				continue
			}
			if ctx.Err() != nil {
				// 调用方取消不是端点故障，不降权、不记错误。
				return nil, ctx.Err()
			}
			r.markFailGen(gen, ep, err)
			errs = append(errs, fmt.Sprintf("%s: %v", ep, err))
			continue
		}
		r.markOKGen(gen, ep)
		r.storeGen(gen, host, ips, ttl)
		return ips, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	r.stats.systemFallbacks.Add(1)
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		var final error
		if len(errs) == 0 {
			final = fmt.Errorf("DoH 无该域名记录且系统 DNS 失败: %w", err)
		} else {
			final = fmt.Errorf("DoH 解析失败且系统 DNS 失败 (%s): %w", strings.Join(errs, "; "), err)
		}
		if len(errs) == 0 {
			// 所有端点都明确说“没有记录”，系统 DNS 也认同：这是确定的解析失败，
			// 短时负缓存可以避免同一无效域名反复打满所有端点。
			r.storeNegativeGen(gen, host, final)
		}
		return nil, final
	}
	if len(errs) > 0 {
		r.log.Warn("DoH 端点全部失败，已回退系统 DNS", "host", host, "errors", errs)
	} else {
		r.log.Warn("DoH 各端点均无该域名记录，已回退系统 DNS", "host", host)
	}
	return ips, nil
}

type flightKind uint8

const (
	flightLookup flightKind = iota
	flightAll
)

func (r *Resolver) flightMapLocked(kind flightKind) map[string]*flight {
	if kind == flightAll {
		return r.allFlights
	}
	return r.lookups
}

func (r *Resolver) join(kind flightKind, host string) (*flight, bool) {
	r.flightMu.Lock()
	defer r.flightMu.Unlock()
	m := r.flightMapLocked(kind)
	if fl := m[host]; fl != nil {
		return fl, false
	}
	fl := &flight{done: make(chan struct{})}
	m[host] = fl
	return fl, true
}

func (r *Resolver) finish(kind flightKind, host string, fl *flight, ips []net.IP, err error, canceled bool) {
	r.flightMu.Lock()
	m := r.flightMapLocked(kind)
	if m[host] == fl {
		delete(m, host)
	}
	r.flightMu.Unlock()
	fl.ips, fl.err, fl.canceled = cloneIPs(ips), err, canceled
	close(fl.done)
}

func cloneIPs(ips []net.IP) []net.IP {
	if ips == nil {
		return nil
	}
	out := make([]net.IP, len(ips))
	copy(out, ips)
	return out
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
		r.stats.cacheHits.Add(1)
		return r.mergeRemote(host, ips)
	}
	if _, ok := r.negativeFromCache(host); ok {
		r.stats.negativeHits.Add(1)
		return nil
	}
	r.stats.cacheMisses.Add(1)
	return r.LookupAllUncached(ctx, host)
}

const lookupGraceWindow = 2 * time.Second

// LookupAllUncached 并查全部端点并合并去重（忽略缓存，命中缓存时也强制重查）。
// 用于优选 IP 探测：需要真实可用的候选，而非可能过期的缓存。
// 并发查询同一域名会合并成一次探测。
func (r *Resolver) LookupAllUncached(ctx context.Context, host string) []net.IP {
	host = normalizeHost(host)
	if host == "" {
		return nil
	}
	for {
		fl, leader := r.join(flightAll, host)
		if !leader {
			r.stats.coalesced.Add(1)
			select {
			case <-ctx.Done():
				return nil
			case <-fl.done:
				if fl.canceled {
					continue // 发起者被取消：自己重新探测
				}
				return cloneIPs(fl.ips)
			}
		}
		ips, canceled := r.lookupAllUncached(ctx, host)
		r.finish(flightAll, host, fl, ips, nil, canceled)
		return ips
	}
}

func (r *Resolver) lookupAllUncached(ctx context.Context, host string) ([]net.IP, bool) {
	type result struct {
		ep  string
		ips []net.IP
		ttl time.Duration
		err error
	}
	gen := r.currentGen()
	order := r.unionOrder()
	resCh := make(chan result, len(order))
	for _, ep := range order {
		go func(ep string) {
			ips, ttl, err := r.queryBest(context.WithoutCancel(ctx), ep, host, gen)
			resCh <- result{ep: ep, ips: ips, ttl: ttl, err: err}
		}(ep)
	}
	seen := make(map[string]bool, len(order))
	var out []net.IP
	var minTTL time.Duration
	hadTransportErr := false
	account := func(res result) bool {
		if res.err != nil {
			if isNoRecord(res.err) {
				r.markOKGen(gen, res.ep)
				return false
			}
			if !errors.Is(res.err, context.Canceled) {
				hadTransportErr = true
				r.markFailGen(gen, res.ep, res.err)
			}
			return false
		}
		if len(res.ips) == 0 {
			r.markOKGen(gen, res.ep)
			return false
		}
		r.markOKGen(gen, res.ep)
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
	canceled := ctx.Err() != nil
	if len(out) == 0 {
		if !canceled && !hadTransportErr && len(order) > 0 && read == len(order) {
			r.storeNegativeGen(gen, host, fmt.Errorf("DoH 无该域名记录: %s", host))
		}
		return nil, canceled
	}
	ttl := minTTL
	if ttl < r.cfg.CacheMin {
		ttl = r.cfg.CacheMin
	} else if ttl > r.cfg.CacheMax {
		ttl = r.cfg.CacheMax
	}
	r.storeGen(gen, host, out, ttl)
	return out, canceled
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
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]Health, 0, len(r.order))
	for _, ep := range r.order {
		st := r.state[ep]
		h := Health{Endpoint: ep, OK: st.err == nil && !st.lastOK.IsZero(), LastOK: st.lastOK}
		if st.latency > 0 {
			h.LatencyMs = int64((st.latency + 500*time.Microsecond) / time.Millisecond)
			if h.LatencyMs == 0 {
				h.LatencyMs = 1 // 亚毫秒成功也要能看出端点确实被测过
			}
		}
		if st.err != nil {
			h.LastError = st.err.Error()
		}
		out = append(out, h)
	}
	return out
}

// Stats 返回累计的缓存与回退计数。
func (r *Resolver) Stats() Stats {
	return Stats{
		CacheHits:       r.stats.cacheHits.Load(),
		CacheMisses:     r.stats.cacheMisses.Load(),
		NegativeHits:    r.stats.negativeHits.Load(),
		Coalesced:       r.stats.coalesced.Load(),
		SystemFallbacks: r.stats.systemFallbacks.Load(),
	}
}

// Reset 丢弃与旧网络绑定的解析状态：DNS 缓存、端点故障顺序与故障标记、远程 hosts 缓存。
func (r *Resolver) Reset() {
	r.mu.Lock()
	r.gen++
	r.cache = make(map[string]cacheEntry)
	r.neg = make(map[string]negativeEntry)
	r.order = append([]string(nil), r.cfg.Endpoints...)
	r.state = make(map[string]endpointState)
	r.mu.Unlock()
	r.flightMu.Lock()
	r.lookups = make(map[string]*flight)
	r.allFlights = make(map[string]*flight)
	r.flightMu.Unlock()
	if r.remote != nil {
		r.remote.invalidate()
	}
	r.client.CloseIdleConnections()
}

func (r *Resolver) currentGen() uint64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.gen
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

func (r *Resolver) query(ctx context.Context, endpoint, host, qtype string, gen uint64) ([]net.IP, time.Duration, error) {
	qctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(qctx, http.MethodGet, endpoint+"?name="+url.QueryEscape(host)+"&type="+qtype, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Accept", "application/dns-json")
	start := time.Now()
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
	r.recordLatencyGen(gen, endpoint, time.Since(start))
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
			if ip == nil {
				continue
			}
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

func (r *Resolver) queryBest(ctx context.Context, endpoint, host string, gen uint64) ([]net.IP, time.Duration, error) {
	ips, ttl, err := r.query(ctx, endpoint, host, qtypeA, gen)
	if !errors.Is(err, errNoRecords) {
		return ips, ttl, err
	}
	return r.query(ctx, endpoint, host, qtypeAAAA, gen)
}

func (r *Resolver) fromCache(host string) ([]net.IP, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.cache[host]
	if !ok || !e.exp.After(time.Now()) {
		return nil, false
	}
	out := make([]net.IP, len(e.ips))
	copy(out, e.ips)
	return out, true
}

func (r *Resolver) store(host string, ips []net.IP, ttl time.Duration) {
	r.storeGen(r.currentGen(), host, ips, ttl)
}

func (r *Resolver) storeGen(gen uint64, host string, ips []net.IP, ttl time.Duration) {
	cp := make([]net.IP, len(ips))
	copy(cp, ips)
	now := time.Now()
	r.mu.Lock()
	if r.gen != gen {
		r.mu.Unlock()
		return
	}
	if len(r.cache) >= maxCacheEntries {
		r.trimCacheLocked(now)
	}
	r.cache[host] = cacheEntry{ips: cp, exp: now.Add(ttl)}
	delete(r.neg, host)
	r.mu.Unlock()
}

// trimCacheLocked 在缓存满时腾位置：先限量清理过期条目（避免每次新域名都全表扫描），
// 若仍然是满的，就随机淘汰一条（map 遍历起点随机，长期效果接近均匀）。
func (r *Resolver) trimCacheLocked(now time.Time) {
	removed := 0
	for host, e := range r.cache {
		if e.exp.After(now) {
			continue
		}
		delete(r.cache, host)
		if removed++; removed >= 64 {
			break
		}
	}
	if len(r.cache) < maxCacheEntries {
		return
	}
	for host := range r.cache {
		delete(r.cache, host)
		break
	}
}

func (r *Resolver) negativeFromCache(host string) (error, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e, ok := r.neg[host]
	if !ok || !e.exp.After(time.Now()) {
		delete(r.neg, host)
		return nil, false
	}
	return e.err, true
}

func (r *Resolver) storeNegative(host string, err error) {
	r.storeNegativeGen(r.currentGen(), host, err)
}

func (r *Resolver) storeNegativeGen(gen uint64, host string, err error) {
	r.mu.Lock()
	if r.gen != gen {
		r.mu.Unlock()
		return
	}
	if len(r.neg) >= maxNegativeEntries {
		for k := range r.neg {
			delete(r.neg, k)
			break
		}
	}
	r.neg[host] = negativeEntry{err: err, exp: time.Now().Add(negativeTTL)}
	r.mu.Unlock()
}

func (r *Resolver) snapshotOrder() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.order...)
}

func (r *Resolver) markFailGen(gen uint64, endpoint string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen != gen {
		return
	}
	st := r.state[endpoint]
	st.err = err
	st.lastTry = time.Now()
	r.state[endpoint] = st
	for i, v := range r.order {
		if v == endpoint && i < len(r.order)-1 {
			copy(r.order[i:], r.order[i+1:])
			r.order[len(r.order)-1] = endpoint
			break
		}
	}
}

func (r *Resolver) markOKGen(gen uint64, endpoint string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen != gen {
		return
	}
	st := r.state[endpoint]
	st.lastOK = time.Now()
	st.lastTry = st.lastOK
	st.err = nil
	r.state[endpoint] = st
}

// recordLatencyGen 用指数滑动平均（新样本占 1/5）记录成功请求的耗时，
// 供 Health 展示，也用于把更快的端点排到前面。
func (r *Resolver) recordLatencyGen(gen uint64, endpoint string, d time.Duration) {
	if d <= 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen != gen {
		return
	}
	st := r.state[endpoint]
	if st.latency <= 0 {
		st.latency = d
	} else {
		st.latency = (st.latency*4 + d) / 5
	}
	r.state[endpoint] = st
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
	// 已测出延迟的端点按快慢排序；还没测过的保持配置顺序排在后面，
	// 这样首次启动仍然按用户写下的优先级探测，之后自动优先更快的端点。
	sort.SliceStable(healthy, func(i, j int) bool {
		li, lj := r.state[healthy[i]].latency, r.state[healthy[j]].latency
		switch {
		case li == 0:
			return false
		case lj == 0:
			return true
		default:
			return li < lj
		}
	})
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
		for _, host := range fields[1:] {
			if addHostIP(out, host, fields[0], false) {
				count++
			}
		}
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

// addHostIP 规范化并追加一条「主机名 -> IPv4」记录，返回是否新增。
// 外部远程 hosts（allowPrivate=false）拒绝私网地址，防止上游源被污染后将流量导流至局域网。
func addHostIP(out map[string][]net.IP, host, raw string, allowPrivate bool) bool {
	host = normalizeHost(host)
	ip := net.ParseIP(strings.TrimSpace(raw))
	if host == "" || ip == nil || ip.To4() == nil || !validIP(ip) {
		return false
	}
	if !allowPrivate && ip.IsPrivate() {
		return false
	}
	ip = ip.To4()
	if hasIP(out[host], ip) {
		return false
	}
	out[host] = append(out[host], ip)
	return true
}
