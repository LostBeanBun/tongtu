package units

import "testing"

func TestPauseRemainAndUptime(t *testing.T) {
	for _, c := range []struct {
		sec  int64
		want string
	}{{-1, "不到 1 分钟"}, {0, "不到 1 分钟"}, {30, "不到 1 分钟"}, {60, "1 分钟"}, {59 * 60, "59 分钟"}, {3600, "1 小时"}, {3660, "1 小时 1 分"}, {2 * 3600, "2 小时"}, {86400, "1 天"}} {
		if got := PauseRemain(c.sec); got != c.want {
			t.Errorf("PauseRemain(%d) = %q，期望 %q", c.sec, got, c.want)
		}
	}
	for _, c := range []struct {
		sec  int64
		want string
	}{{-5, "0 秒"}, {0, "0 秒"}, {59, "59 秒"}, {60, "1 分钟"}, {3599, "59 分钟"}, {3600, "1 小时"}, {3660, "1 小时 1 分"}, {86399, "23 小时 59 分"}, {86400, "1 天"}, {90000, "1 天 1 小时"}, {3*86400 + 4*3600 + 7*60, "3 天 4 小时"}} {
		if got := Uptime(c.sec); got != c.want {
			t.Errorf("Uptime(%d) = %q，期望 %q", c.sec, got, c.want)
		}
	}
}

func TestShortBytes(t *testing.T) {
	for _, c := range []struct {
		in   int64
		want string
	}{
		{0, "0B"},
		{1, "1B"},
		{1023, "1023B"},
		{1024, "1K"},
		{1536, "1.5K"},
		{340 * 1024, "340K"},
		{1 << 20, "1M"},
		{1572864, "1.5M"},
		{1 << 30, "1G"},
		{1 << 40, "1T"},
		{1 << 50, "1024T"}, // 提示行只到 T，超过后不再往上
	} {
		if got := ShortBytes(c.in); got != c.want {
			t.Errorf("ShortBytes(%d) = %q，期望 %q", c.in, got, c.want)
		}
	}
}

func TestBytes(t *testing.T) {
	for _, c := range []struct {
		in   int64
		want string
	}{
		{0, "0 B"},
		{1023, "1023 B"},
		{1024, "1.0 KiB"},
		{1536, "1.5 KiB"},
		{1 << 20, "1.0 MiB"},
		{1 << 30, "1.0 GiB"},
		{1 << 40, "1.0 TiB"},
		{1 << 50, "1.0 PiB"}, // 大流量不再因单位表太短而越界
		{1<<63 - 1, "8.0 EiB"},
	} {
		if got := Bytes(c.in); got != c.want {
			t.Errorf("Bytes(%d) = %q，期望 %q", c.in, got, c.want)
		}
	}
}
