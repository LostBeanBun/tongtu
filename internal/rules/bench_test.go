package rules

import "testing"

var benchHosts = []string{
	"steamcommunity.com",
	"api.github.com",
	"raw.githubusercontent.com",
	"avatars.githubusercontent.com",
	"example.com",
	"notsteamcommunity.com",
}

func BenchmarkSetMatch(b *testing.B) {
	set, err := Load([]string{"steam", "github"})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		set.Match(benchHosts[i%len(benchHosts)])
	}
}

func BenchmarkMatchPatterns(b *testing.B) {
	patterns := []string{
		"steamcommunity.com", "*.steamcommunity.com", "*.steampowered.com",
		"*.steamstatic.com", "*.github.com", "*.githubusercontent.com",
		"github.githubassets.com", "*.github.io",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		MatchPatterns(benchHosts[i%len(benchHosts)], patterns)
	}
}

func BenchmarkMatcherMatch(b *testing.B) {
	patterns := []string{
		"steamcommunity.com", "*.steamcommunity.com", "*.steampowered.com",
		"*.steamstatic.com", "*.github.com", "*.githubusercontent.com",
		"github.githubassets.com", "*.github.io",
	}
	m := NewMatcher(patterns)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		m.Match(benchHosts[i%len(benchHosts)])
	}
}
