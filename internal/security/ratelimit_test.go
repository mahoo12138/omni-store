package security

import (
	"fmt"
	"testing"
	"time"
)

func TestWindowLimiterPrunesExpiredAndCapsMemory(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	rl := NewWindowLimiter(time.Hour, 2, 10)
	rl.SetNow(func() time.Time { return now })

	for i := 0; i < 25; i++ {
		now = now.Add(time.Millisecond)
		if ok, _ := rl.Allow(fmt.Sprintf("10.0.0.%d", i)); !ok {
			t.Fatalf("expected allow for new key %d", i)
		}
	}
	if rl.Len() > 10 {
		t.Fatalf("map exceeded maxKeys cap: len=%d want <= 10", rl.Len())
	}

	// 前进超过一个窗口后，周期清扫应删除全部过期键，仅保留当前新键。
	now = now.Add(2 * time.Hour)
	if ok, _ := rl.Allow("10.0.1.1"); !ok {
		t.Fatal("expected allow after window expiry")
	}
	if rl.Len() != 1 {
		t.Fatalf("expired keys were not swept: len=%d want 1", rl.Len())
	}
}

func TestWindowLimiterCheckAndRecord(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	rl := NewWindowLimiter(15*time.Minute, 2, 100)
	rl.SetNow(func() time.Time { return now })

	if ok, _ := rl.Check("1.2.3.4"); !ok {
		t.Fatal("fresh key should pass Check")
	}
	rl.Record("1.2.3.4")
	if ok, _ := rl.Check("1.2.3.4"); !ok {
		t.Fatal("1 failure should still pass Check")
	}
	rl.Record("1.2.3.4")
	if ok, retry := rl.Check("1.2.3.4"); ok || retry <= 0 {
		t.Fatalf("2 failures should block Check, got ok=%v retry=%v", ok, retry)
	}
	rl.Reset("1.2.3.4")
	if ok, _ := rl.Check("1.2.3.4"); !ok {
		t.Fatal("Reset should restore access")
	}

	// 验证 Allow 超限分支、空键规范化、默认参数钳位与 nil 接收者安全。
	if ok, _ := rl.Allow("  "); !ok {
		t.Fatal("first Allow for blank key should succeed")
	}
	if ok, _ := rl.Allow(""); !ok {
		t.Fatal("second Allow for blank key should succeed")
	}
	if ok, retry := rl.Allow(""); ok || retry <= 0 {
		t.Fatalf("third Allow should block with retryAfter, got ok=%v retry=%v", ok, retry)
	}

	clamped := NewWindowLimiter(0, 0, 0)
	clamped.SetNow(nil)
	if ok, _ := clamped.Allow("k"); !ok {
		t.Fatal("clamped limiter should allow initial call")
	}

	var nilRL *WindowLimiter
	if ok, _ := nilRL.Allow("k"); !ok {
		t.Fatal("nil limiter Allow should pass")
	}
	if ok, _ := nilRL.Check("k"); !ok {
		t.Fatal("nil limiter Check should pass")
	}
	nilRL.Record("k")
	nilRL.Reset("k")
}
