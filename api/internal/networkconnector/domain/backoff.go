package domain

import "time"

// Backoff 计算第 attempts 次失败后的指数退避时长：base * 2^(attempts-1)，上限 max。
// attempts <= 0 按 1 处理（返回 base）。
func Backoff(attempts int, base, max time.Duration) time.Duration {
	if base <= 0 {
		base = 5 * time.Second
	}
	if max <= 0 {
		max = 5 * time.Minute
	}
	if max < base {
		max = base
	}
	if attempts < 1 {
		attempts = 1
	}
	d := base
	for i := 1; i < attempts; i++ {
		if d >= max {
			return max
		}
		// 防止 duration 溢出：剩余可翻倍空间不足时直接返回上限。
		if d > max/2 {
			return max
		}
		d *= 2
	}
	if d > max {
		d = max
	}
	return d
}
