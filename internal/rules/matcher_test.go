package rules

import "testing"

func TestMatcherParityWithMatchPatterns(t *testing.T) {
	patterns := []string{
		"example.com",
		"*.wild.com",
		"*.deep.wild.com",
		" Mixed.Case.COM ",
		"example.com.", // 尾部点
		"*.wild.com",   // 重复
	}
	m := NewMatcher(patterns)
	hosts := []string{
		"example.com", "EXAMPLE.COM", "example.com.", "sub.example.com",
		"wild.com", "a.wild.com", "a.b.wild.com", "notwild.com", "wild.com.evil.com",
		"deep.wild.com", "x.deep.wild.com", "deep.wild.com.evil.com",
		"mixed.case.com", "sub.mixed.case.com", "", "example.com.evil.com",
	}
	for _, h := range hosts {
		if got, want := m.Match(h), MatchPatterns(h, patterns); got != want {
			t.Errorf("Matcher.Match(%q) = %v，MatchPatterns = %v", h, got, want)
		}
	}
}

func TestMatcherRejectsInnerWildcards(t *testing.T) {
	m := NewMatcher([]string{"foo.*.com", "*.ok.com"})
	if m.Match("foo.bar.com") {
		t.Error("内部通配不应被当成模式支持")
	}
	if !m.Match("x.ok.com") {
		t.Error("合法后缀通配应继续生效")
	}
}

func TestSetMatchUsesRebuiltMatcher(t *testing.T) {
	set, err := Load([]string{"steam"})
	if err != nil {
		t.Fatal(err)
	}
	if set.Match("my.example") {
		t.Fatal("未添加前不应命中")
	}
	set.AddPatterns([]string{"*.my.example"})
	if !set.Match("my.example") {
		t.Fatal("通配应匹配裸域")
	}
	if !set.Match("a.my.example") {
		t.Fatal("通配应匹配子域")
	}
	if set.Match("notmy.example") {
		t.Fatal("不应误伤同尾缀域名")
	}
	if n := set.Matcher().Len(); n == 0 {
		t.Fatal("编译结果不应为空")
	}
}
