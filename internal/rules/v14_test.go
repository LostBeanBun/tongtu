package rules

import (
	"strings"
	"testing"
)

func TestMatcherExcludeRules(t *testing.T) {
	patterns := []string{"*.example.com", "!direct.example.com", "!*.internal.example.com", "*.*.bad.example"}
	m := NewMatcher(patterns)
	cases := []struct {
		host string
		want bool
	}{
		{"example.com", true},
		{"www.example.com", true},
		{"direct.example.com", false},
		{"api.internal.example.com", false},
		{"internal.example.com", false},
		{"a.b.bad.example", false},
	}
	for _, tc := range cases {
		if got := m.Match(tc.host); got != tc.want {
			t.Errorf("Matcher.Match(%q) = %v, want %v", tc.host, got, tc.want)
		}
		if got := MatchPatterns(tc.host, patterns); got != tc.want {
			t.Errorf("MatchPatterns(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestGeneratePAC(t *testing.T) {
	rs, err := Load([]string{"steam", "github"})
	if err != nil {
		t.Fatal(err)
	}
	rs.AddPatterns([]string{"my.site.com", "!direct.steamcommunity.com"})
	pac := rs.GeneratePAC("127.0.0.1:19180")
	for _, want := range []string{
		`PROXY 127.0.0.1:19180; DIRECT`,
		`"steamcommunity.com"`,
		`"githubcopilot.com"`,
		`"steamcdn-a.akamaihd.net"`,
		`"my.site.com"`,
		`"direct.steamcommunity.com"`,
		`function FindProxyForURL(url, host)`,
	} {
		if !strings.Contains(pac, want) {
			t.Errorf("PAC 缺少 %q:\n%s", want, pac)
		}
	}
}
