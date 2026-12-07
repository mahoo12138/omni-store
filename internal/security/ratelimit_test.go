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
}
