// Package imagebed 实现登录用户图床和匿名公共图床（README §17）。
package imagebed

import (
	"strings"
	"sync"
	"time"
)

const (
	rateLimitWindow        = time.Hour
	rateLimitMaxKeys       = 10000
	rateLimitSweepInterval = time.Minute
)

// RateLimiter 是匿名图床的进程内 IP 限流器（README §17.6）。
// 内存计数，服务重启后清空；采用定期全量过期裁剪 + 容量上限最旧淘汰，防止高基数 IP 导致内存泄漏或锁竞争。
type RateLimiter struct {
	mu            sync.Mutex
	perHour       int
	maxKeys       int
	sweepInterval time.Duration
	counts        map[string][]time.Time
	lastSeen      map[string]time.Time
	lastSweep     time.Time
	now           func() time.Time
}

// NewRateLimiter 创建限流器。perHour <= 0 表示不限流。
func NewRateLimiter(perHour int) *RateLimiter {
	return &RateLimiter{
		perHour:       perHour,
		maxKeys:       rateLimitMaxKeys,
		sweepInterval: rateLimitSweepInterval,
		counts:        make(map[string][]time.Time),
		lastSeen:      make(map[string]time.Time),
		now:           time.Now,
	}
}

// Allow 判断该 IP 是否允许再上传一张。允许时立即计数。
func (rl *RateLimiter) Allow(ip string) bool {
	if rl.perHour <= 0 {
		return true
	}
	ip = strings.TrimSpace(ip)
	if ip == "" {
		ip = "unknown"
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()

	if rl.now == nil {
		rl.now = time.Now
	}
	if rl.maxKeys <= 0 {
		rl.maxKeys = rateLimitMaxKeys
	}
	if rl.sweepInterval <= 0 {
		rl.sweepInterval = rateLimitSweepInterval
	}
	if rl.counts == nil {
		rl.counts = make(map[string][]time.Time)
	}
	if rl.lastSeen == nil {
		rl.lastSeen = make(map[string]time.Time)
	}

	now := rl.now()
	cutoff := now.Add(-rateLimitWindow)

	if rl.lastSweep.IsZero() || !now.Before(rl.lastSweep.Add(rl.sweepInterval)) {
		rl.sweepLocked(cutoff)
		rl.lastSweep = now
	}

	kept := pruneTimestamps(rl.counts[ip], cutoff)
	if len(kept) >= rl.perHour {
		rl.counts[ip] = kept
		rl.lastSeen[ip] = now
		return false
	}

	if _, exists := rl.counts[ip]; !exists && len(rl.counts) >= rl.maxKeys {
		// 达到容量上限时先淘汰已过期项；若仍满则按最久未活跃淘汰。
		rl.sweepLocked(cutoff)
		rl.lastSweep = now
		if len(rl.counts) >= rl.maxKeys {
			rl.evictOldestLocked()
		}
	}

	rl.counts[ip] = append(kept, now)
	rl.lastSeen[ip] = now
	return true
}

func pruneTimestamps(list []time.Time, cutoff time.Time) []time.Time {
	kept := list[:0]
	for _, t := range list {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	return kept
}

func (rl *RateLimiter) sweepLocked(cutoff time.Time) {
	for k, v := range rl.counts {
		kept := pruneTimestamps(v, cutoff)
		if len(kept) == 0 {
			delete(rl.counts, k)
			delete(rl.lastSeen, k)
			continue
		}
		rl.counts[k] = kept
	}
}

func (rl *RateLimiter) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	first := true
	for k, v := range rl.counts {
		seen := rl.lastSeen[k]
		if seen.IsZero() && len(v) > 0 {
			seen = v[len(v)-1]
		}
		if first || seen.Before(oldest) {
			oldestKey, oldest, first = k, seen, false
		}
	}
	if !first {
		delete(rl.counts, oldestKey)
		delete(rl.lastSeen, oldestKey)
	}
}
