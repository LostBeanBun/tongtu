package rules

import "strings"

// Matcher 是预编译的域名白名单。
//
// 旧实现每次匹配都会把每条模式重新 ToLower / TrimSpace / TrimSuffix 一遍，
// 再逐条比较后缀；一个请求（尤其是每次 CONNECT）都要扫全部模式。
// Matcher 在构造时只规范化一次，之后每次匹配是「一次 host 规范化 + 哈希查找
// + 少量后缀比较」，适合放在代理请求热路径上。
type Matcher struct {
	exact    map[string]struct{}
	suffixes []suffixRule
}

type suffixRule struct {
	base   string // example.com，匹配裸域
	dotted string // .example.com，匹配子域
}

// NewMatcher 编译一组域名模式（支持 "*.example.com"，含裸域）。
// 空模式与重复模式会被忽略。
func NewMatcher(patterns []string) *Matcher {
	m := &Matcher{}
	seenSuffix := make(map[string]struct{}, len(patterns))
	for _, raw := range patterns {
		p := normalize(raw)
		if p == "" {
			continue
		}
		if base, ok := strings.CutPrefix(p, "*."); ok {
			if base == "" || strings.ContainsRune(base, '*') {
				continue // 只支持 "*.example.com" 这种前缀通配
			}
			if _, dup := seenSuffix[base]; dup {
				continue
			}
			seenSuffix[base] = struct{}{}
			m.suffixes = append(m.suffixes, suffixRule{base: base, dotted: "." + base})
			continue
		}
		if m.exact == nil {
			m.exact = make(map[string]struct{}, len(patterns))
		}
		m.exact[p] = struct{}{}
	}
	return m
}

// Match 判断 host（含端口时请先剥离）是否命中白名单。
func (m *Matcher) Match(host string) bool {
	if m == nil {
		return false
	}
	host = normalize(host)
	if host == "" {
		return false
	}
	if _, ok := m.exact[host]; ok {
		return true
	}
	for i := range m.suffixes {
		r := &m.suffixes[i]
		if host == r.base || strings.HasSuffix(host, r.dotted) {
			return true
		}
	}
	return false
}

// Len 返回编译后的模式条数（精确规则 + 后缀规则），用于测试与诊断。
func (m *Matcher) Len() int {
	if m == nil {
		return 0
	}
	return len(m.exact) + len(m.suffixes)
}

// matcher 缓存 Set 的编译结果；AddPatterns 会整体替换，读路径无锁。
func (s *Set) cachedMatcher() *Matcher {
	if m := s.matcher.Load(); m != nil {
		return m
	}
	m := NewMatcher(s.patterns())
	s.matcher.CompareAndSwap(nil, m)
	return m
}

func (s *Set) patterns() []string {
	n := len(s.custom)
	for i := range s.services {
		n += len(s.services[i].Domains)
	}
	out := make([]string, 0, n)
	for i := range s.services {
		out = append(out, s.services[i].Domains...)
	}
	out = append(out, s.custom...)
	return out
}

// Matcher 返回当前规则集的编译结果（调用方不可修改）。
func (s *Set) Matcher() *Matcher { return s.cachedMatcher() }
