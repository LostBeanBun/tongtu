package proxy

import (
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// HostStat 是单个目标主机的累计流量（按主机名聚合，不含端口）。
type HostStat struct {
	Host     string `json:"host"`
	Requests int64  `json:"requests"`
	Tunnels  int64  `json:"tunnels"`
	BytesIn  int64  `json:"bytes_in"`  // 下载
	BytesOut int64  `json:"bytes_out"` // 上传
}

type hostCounters struct {
	requests atomic.Int64
	tunnels  atomic.Int64
	bytesIn  atomic.Int64
	bytesOut atomic.Int64
}

// maxTrackedHosts 限制按主机统计的表大小，避免长时间运行后无界增长。
const maxTrackedHosts = 2000

// topHostsInSnapshot 是状态里最多返回的主机条数，避免 status / 界面被大量长尾域名撑爆。
const topHostsInSnapshot = 10

type hostTable struct {
	mu  sync.RWMutex
	m   map[string]*hostCounters
	max int
}

func newHostTable(max int) *hostTable {
	return &hostTable{m: make(map[string]*hostCounters), max: max}
}

// get 返回主机对应的计数器；表满时淘汰流量最小的条目。
func (t *hostTable) get(hostport string) *hostCounters {
	if t == nil {
		return nil
	}
	host := hostKey(hostport)
	if host == "" {
		return nil
	}
	t.mu.RLock()
	if c, ok := t.m[host]; ok {
		t.mu.RUnlock()
		return c
	}
	t.mu.RUnlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if c, ok := t.m[host]; ok {
		return c
	}
	if t.max > 0 && len(t.m) >= t.max {
		var victim string
		var smallest int64 = -1
		for h, c := range t.m {
			total := c.requests.Load() + c.bytesIn.Load() + c.bytesOut.Load()
			if smallest < 0 || total < smallest {
				victim, smallest = h, total
			}
		}
		if victim != "" {
			delete(t.m, victim)
		}
	}
	c := &hostCounters{}
	t.m[host] = c
	return c
}

// top 返回按流量从大到小排序的前 n 条；n <= 0 表示全部。
func (t *hostTable) top(n int) []HostStat {
	if t == nil {
		return nil
	}
	t.mu.RLock()
	out := make([]HostStat, 0, len(t.m))
	for host, c := range t.m {
		out = append(out, HostStat{
			Host:     host,
			Requests: c.requests.Load(),
			Tunnels:  c.tunnels.Load(),
			BytesIn:  c.bytesIn.Load(),
			BytesOut: c.bytesOut.Load(),
		})
	}
	t.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool {
		ti := out[i].BytesIn + out[i].BytesOut
		tj := out[j].BytesIn + out[j].BytesOut
		if ti != tj {
			return ti > tj
		}
		if out[i].Requests != out[j].Requests {
			return out[i].Requests > out[j].Requests
		}
		return out[i].Host < out[j].Host
	})
	if n > 0 && len(out) > n {
		out = out[:n]
	}
	return out
}

// hostKey 把 host:port 统一成小写主机名，确保同一站点的不同端口聚合在一起。
func hostKey(hostport string) string {
	h := stripPort(strings.TrimSpace(hostport))
	return strings.ToLower(strings.TrimSuffix(h, "."))
}
