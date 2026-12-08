// 有限恢复：退避策略与可取消等待（对应 Rust agent/recovery.rs）。
//
// 失败分类与 HTTP 判定已由 internal/llm（FailureClass / ClassifyHTTP）提供，
// 本文件只保留运行层自有的重试次数、指数退避与确定性抖动。
package agent

import (
	"context"
	"math"
	"math/bits"
	"time"
)

// RetryPolicy 是重试策略：Retries 不含首次；退避从 BaseMS 指数增长，上限 MaxMS。
type RetryPolicy struct {
	Retries uint32
	BaseMS  uint64
	MaxMS   uint64
}

// DefaultRetryPolicy 返回默认策略（2 次重试，1s 起，120s 封顶）。
func DefaultRetryPolicy() RetryPolicy {
	return RetryPolicy{Retries: 2, BaseMS: 1_000, MaxMS: 120_000}
}

// NewRetryPolicy 构造策略；低于 1 的基线与上限收敛到合法值。
func NewRetryPolicy(retries uint32, baseMS, maxMS uint64) RetryPolicy {
	if baseMS < 1 {
		baseMS = 1
	}
	if maxMS < baseMS {
		maxMS = baseMS
	}
	return RetryPolicy{Retries: retries, BaseMS: baseMS, MaxMS: maxMS}
}

// Allows 判断是否还允许第 `attempt` 次重试（attempt 从 0 开始）。
func (p RetryPolicy) Allows(attempt uint32) bool { return attempt < p.Retries }

// JitterBasisPoints 返回确定性抖动：由 attempt 推导 −25%..+25% 的基点，
// 同一 attempt 恒等，便于测试与复现。
func JitterBasisPoints(attempt uint32) int32 {
	mixed := attempt*2_654_435_761 + 1_013_904_223
	return int32(int64(mixed%5_001) - 2_500)
}

// NextDelay 计算下一次退避延迟（纯函数，便于单测）。
//
// retryAfter 优先：服务明确要求等待时按它执行；超过 MaxMS 返回 false
// （调用方暂停，而不是提前重发）。重试次数用尽也返回 false。
func NextDelay(policy RetryPolicy, attempt uint32, retryAfter *time.Duration) (time.Duration, bool) {
	if !policy.Allows(attempt) {
		return 0, false
	}
	if retryAfter != nil {
		if *retryAfter > durationFromMillis(policy.MaxMS) {
			return 0, false
		}
		return *retryAfter, true
	}
	exponent := attempt
	if exponent > 16 {
		exponent = 16
	}
	base := saturatingMul64(policy.BaseMS, uint64(1)<<exponent)
	jitter := int64(JitterBasisPoints(attempt))
	adjusted := scaleBasisPoints(base, jitter)
	minimum := uint64(1)
	maximum := policy.MaxMS
	if maximum < minimum {
		maximum = minimum
	}
	if adjusted < minimum {
		adjusted = minimum
	}
	if adjusted > maximum {
		adjusted = maximum
	}
	return durationFromMillis(adjusted), true
}

// Backoff 等待下一次退避；可被 ctx 取消中断。返回 false 表示不应再重试
// （次数用尽或服务要求暂停）。
func Backoff(ctx context.Context, policy RetryPolicy, attempt uint32, retryAfter *time.Duration) (time.Duration, bool) {
	delay, ok := NextDelay(policy, attempt, retryAfter)
	if !ok {
		return 0, false
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return 0, false
	case <-timer.C:
		return delay, true
	}
}

func durationFromMillis(millis uint64) time.Duration {
	if millis > uint64(math.MaxInt64)/uint64(time.Millisecond) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(millis) * time.Millisecond
}

func saturatingMul64(a, b uint64) uint64 {
	high, low := bits.Mul64(a, b)
	if high != 0 {
		return math.MaxUint64
	}
	return low
}

// scaleBasisPoints 计算 base × (10000 + jitter) / 10000（128 位中间值，
// 与 Rust i128 语义一致），溢出时饱和。
func scaleBasisPoints(base uint64, jitter int64) uint64 {
	factor := uint64(int64(10_000) + jitter)
	high, low := bits.Mul64(base, factor)
	if high >= 10_000 {
		return math.MaxUint64
	}
	quotient, _ := bits.Div64(high, low, 10_000)
	return quotient
}
