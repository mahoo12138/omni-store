package security

import (
	"strings"
	"sync"
	"time"
)

const (
	defaultLimiterMaxKeys       = 10000
	defaultLimiterSweepInterval = time.Minute
)

type windowEntry struct {
	timestamps []time.Time
	lastSeen   time.Time
}

// WindowLimiter 是有界滑动窗口限流器：定期裁剪全量过期记录，超过容量上限时淘汰最旧键，
// 防止高基数 IP / 凭据探测引发内存泄漏或全表扫描锁竞争。
type WindowLimiter struct {
	mu            sync.Mutex
	window        time.Duration
	maxPerKey     int
	maxKeys       int
	sweepInterval time.Duration
	entries       map[string]windowEntry
	lastSweep     time.Time
	now           func() time.Time
}

// NewWindowLimiter 创建滑动窗口限流器。maxPerKey <= 0 或 window <= 0 时不限制。
func NewWindowLimiter(window time.Duration, maxPerKey, maxKeys int) *WindowLimiter {
	if maxKeys <= 0 {
		maxKeys = defaultLimiterMaxKeys
	}
	return &WindowLimiter{
		window:        window,
		maxPerKey:     maxPerKey,
		maxKeys:       maxKeys,
		sweepInterval: defaultLimiterSweepInterval,
		entries:       make(map[string]windowEntry),
		now:           time.Now,
	}
}

// SetNow 仅供测试注入时钟。
func (l *WindowLimiter) SetNow(fn func() time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if fn == nil {
		l.now = time.Now
		return
	}
	l.now = fn
}

// Len 返回当前跟踪的键数量（主要用于测试与观测）。
func (l *WindowLimiter) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.entries)
}

// Allow 检查并立即记入一次请求；超限时返回 allowed=false 与建议重试等待时间。
func (l *WindowLimiter) Allow(key string) (bool, time.Duration) {
	if l == nil || l.maxPerKey <= 0 || l.window <= 0 {
		return true, 0
	}
	key = normalizeLimiterKey(key)
	now := l.now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()
	l.maybeSweepLocked(now, cutoff)

	entry := pruneWindowEntry(l.entries[key], cutoff)
	if len(entry.timestamps) >= l.maxPerKey {
		retryAfter := entry.timestamps[0].Add(l.window).Sub(now)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		l.storeLocked(key, entry)
		return false, retryAfter
	}

	if _, exists := l.entries[key]; !exists && len(l.entries) >= l.maxKeys {
		l.evictOldestLocked()
	}
	entry.timestamps = append(entry.timestamps, now)
	entry.lastSeen = now
	l.entries[key] = entry
	return true, 0
}

// Check 仅检查该键当前是否已触达上限（不记入本次请求），适合配合 Record 做失败速率限制。
func (l *WindowLimiter) Check(key string) (bool, time.Duration) {
	if l == nil || l.maxPerKey <= 0 || l.window <= 0 {
		return true, 0
	}
	key = normalizeLimiterKey(key)
	now := l.now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()
	l.maybeSweepLocked(now, cutoff)

	entry, exists := l.entries[key]
	if !exists {
		return true, 0
	}
	entry = pruneWindowEntry(entry, cutoff)
	l.storeLocked(key, entry)
	if len(entry.timestamps) >= l.maxPerKey {
		retryAfter := entry.timestamps[0].Add(l.window).Sub(now)
		if retryAfter < time.Second {
			retryAfter = time.Second
		}
		return false, retryAfter
	}
	return true, 0
}

// Record 记入一次事件（如认证失败）。
func (l *WindowLimiter) Record(key string) {
	if l == nil || l.maxPerKey <= 0 || l.window <= 0 {
		return
	}
	key = normalizeLimiterKey(key)
	now := l.now()
	cutoff := now.Add(-l.window)

	l.mu.Lock()
	defer l.mu.Unlock()
	l.maybeSweepLocked(now, cutoff)

	entry := pruneWindowEntry(l.entries[key], cutoff)
	if _, exists := l.entries[key]; !exists && len(l.entries) >= l.maxKeys {
		l.evictOldestLocked()
	}
	entry.timestamps = append(entry.timestamps, now)
	entry.lastSeen = now
	l.entries[key] = entry
}

// Reset 清除该键的失败记录（如认证成功时调用）。
func (l *WindowLimiter) Reset(key string) {
	if l == nil {
		return
	}
	key = normalizeLimiterKey(key)
	l.mu.Lock()
	delete(l.entries, key)
	l.mu.Unlock()
}

func normalizeLimiterKey(key string) string {
	key = strings.TrimSpace(key)
	if key == "" {
		return "unknown"
	}
	return key
}

func pruneWindowEntry(entry windowEntry, cutoff time.Time) windowEntry {
	kept := entry.timestamps[:0]
	for _, ts := range entry.timestamps {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	entry.timestamps = kept
	return entry
}

func (l *WindowLimiter) storeLocked(key string, entry windowEntry) {
	if len(entry.timestamps) == 0 {
		delete(l.entries, key)
		return
	}
	l.entries[key] = entry
}

func (l *WindowLimiter) maybeSweepLocked(now, cutoff time.Time) {
	if !l.lastSweep.IsZero() && now.Before(l.lastSweep.Add(l.sweepInterval)) {
		return
	}
	for k, entry := range l.entries {
		l.storeLocked(k, pruneWindowEntry(entry, cutoff))
	}
	l.lastSweep = now
}

func (l *WindowLimiter) evictOldestLocked() {
	var oldestKey string
	var oldest time.Time
	first := true
	for k, entry := range l.entries {
		if first || entry.lastSeen.Before(oldest) {
			oldestKey, oldest, first = k, entry.lastSeen, false
		}
	}
	if !first {
		delete(l.entries, oldestKey)
	}
}
