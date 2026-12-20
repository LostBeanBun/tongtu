package update

import "testing"

func TestCompareSemverPreRelease(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.4.0-rc.2", "1.4.0-rc.10", -1},
		{"1.4.0-rc.10", "1.4.0-rc.2", 1},
		{"1.4.0-1", "1.4.0-alpha", -1},
		{"1.4.0-alpha", "1.4.0-alpha.1", -1},
		{"1.4.0-rc.10", "1.4.0", -1},
		{"1.4.0-rc.2", "1.4.0-rc.2", 0},
	}
	for _, tc := range cases {
		got, err := Compare(tc.a, tc.b)
		if err != nil {
			t.Fatalf("Compare(%q, %q) err: %v", tc.a, tc.b, err)
		}
		if got != tc.want {
			t.Errorf("Compare(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
	if _, err := Compare("1.4.0-", "1.4.0"); err == nil {
		t.Error("空预发布标识 1.4.0- 应返回错误")
	}
}

func TestSanitizeReleaseURL(t *testing.T) {
	const repo = "LostBeanBun/tongtu"
	const fallback = "https://github.com/LostBeanBun/tongtu/releases"
	if got := sanitizeReleaseURL("https://github.com/LostBeanBun/tongtu/releases/tag/v1.4.0", repo); got != "https://github.com/LostBeanBun/tongtu/releases/tag/v1.4.0" {
		t.Errorf("合法 URL 被改写: %q", got)
	}
	for _, bad := range []string{
		"https://evil.example/LostBeanBun/tongtu/releases",
		"https://github.com/other/repo/releases",
		"http://github.com/LostBeanBun/tongtu/releases",
		"javascript:alert(1)",
	} {
		if got := sanitizeReleaseURL(bad, repo); got != fallback {
			t.Errorf("不安全 URL %q 应回落到 %q，实际 %q", bad, fallback, got)
		}
	}
}
