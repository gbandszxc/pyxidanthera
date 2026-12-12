package agent

import (
	"context"
	"testing"
	"time"
)

func TestRetryPolicyAllows(t *testing.T) {
	policy := NewRetryPolicy(2, 1_000, 120_000)
	if !policy.Allows(0) || !policy.Allows(1) || policy.Allows(2) {
		t.Fatal("重试次数语义不符")
	}
	policy = NewRetryPolicy(1, 0, 0)
	if policy.BaseMS != 1 || policy.MaxMS != 1 {
		t.Fatalf("基线与上限必须至少为 1：%+v", policy)
	}
}

func TestNextDelayRetryAfterWinsAndOverMaxMeansPause(t *testing.T) {
	for _, retries := range []uint32{0, 1, 2, 16, 32} {
		for _, maxMS := range []uint64{1, 1000, 120000} {
			policy := NewRetryPolicy(retries, 1, maxMS)
			limit := time.Duration(maxMS) * time.Millisecond
			for attempt := range retries + 2 {
				delay, ok := NextDelay(policy, attempt, nil)
				if ok != (attempt < retries) || ok && (delay < time.Millisecond || delay > limit) {
					t.Fatalf("退避越界：第 %d 次，策略 %+v，得到 %v/%v", attempt, policy, delay, ok)
				}
				for _, after := range []time.Duration{0, limit - 1, limit, limit + 1} {
					delay, ok := NextDelay(policy, attempt, &after)
					if ok != (attempt < retries && after <= limit) || ok && delay != after {
						t.Fatalf("第 %d 次，策略 %+v，Retry-After %v，得到 %v/%v", attempt, policy, after, delay, ok)
					}
				}
			}
		}
	}
}

func TestJitterStaysWithinQuarterAndGrowsExponentially(t *testing.T) {
	policy := NewRetryPolicy(5, 1_000, 120_000)
	for attempt := range 5 {
		delay, ok := NextDelay(policy, uint32(attempt), nil)
		if !ok {
			t.Fatalf("attempt %d 应还有重试", attempt)
		}
		millis := uint64(delay.Milliseconds())
		base := uint64(1_000) << attempt
		if millis < base*3/4 || millis > base*5/4 {
			t.Fatalf("attempt %d: %d 应落在 %d 的 ±25%%", attempt, millis, base)
		}
		basisPoints := JitterBasisPoints(uint32(attempt))
		if basisPoints < -2_500 || basisPoints > 2_500 {
			t.Fatalf("抖动越界：%d", basisPoints)
		}
	}
	capped, ok := NextDelay(policy, 4, nil)
	if !ok {
		t.Fatal("attempt 4 应还有重试")
	}
	expected := uint64(16_000) * uint64(int64(10_000)+int64(JitterBasisPoints(4))) / 10_000
	if uint64(capped.Milliseconds()) != expected {
		t.Fatalf("远未到上限时应按指数增长：got %d want %d", capped.Milliseconds(), expected)
	}
	slow := NewRetryPolicy(10, 60_000, 120_000)
	capped, ok = NextDelay(slow, 5, nil)
	if !ok || capped > 120*time.Second {
		t.Fatalf("必须被上限夹住：%v %v", capped, ok)
	}
}

func TestBackoffCancellationInterrupts(t *testing.T) {
	policy := NewRetryPolicy(2, 30_000, 60_000)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan bool, 1)
	go func() {
		_, ok := Backoff(ctx, policy, 0, nil)
		done <- ok
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()
	select {
	case ok := <-done:
		if ok {
			t.Fatal("取消应立即中断退避")
		}
	case <-time.After(time.Second):
		t.Fatal("取消应立即中断退避")
	}
}

func TestBackoffWaitsAndReturnsDelay(t *testing.T) {
	policy := NewRetryPolicy(1, 1, 10)
	delay, ok := Backoff(context.Background(), policy, 0, nil)
	if !ok || delay <= 0 {
		t.Fatalf("应完成一次退避：%v %v", delay, ok)
	}
}
