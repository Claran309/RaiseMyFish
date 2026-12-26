// Package growth 实现 V4-M4 两阶段异步成长巩固编排引擎（无锁推理、租约心跳、预算与安全熔断）。
package growth

import (
	"fmt"
	"sync"
	"time"

	c "RaiseMyFish/internal/core/cognition"
)

// DailyBudgetPool 管理 GrowthService 独立的日 Token 预算池（强制 <= 15% 日总预算）。
type DailyBudgetPool struct {
	mu           sync.Mutex
	dailyCap     int64
	maxRunInput  int
	maxRunOutput int
	dayKey       string
	usedTokens   int64
}

// NewDailyBudgetPool 构造独立的成长服务预算池，自动钳位 <= 15% 日预算与 40k/8k 单次硬上限。
func NewDailyBudgetPool(totalDailyBudget int64, share float64, maxRunInput, maxRunOutput int) *DailyBudgetPool {
	if maxRunInput <= 0 || maxRunInput > c.DefaultPhase2MaxInputTokens {
		maxRunInput = c.DefaultPhase2MaxInputTokens
	}
	if maxRunOutput <= 0 || maxRunOutput > c.DefaultPhase2MaxOutputTokens {
		maxRunOutput = c.DefaultPhase2MaxOutputTokens
	}
	return &DailyBudgetPool{
		dailyCap:     c.ComputeGrowthDailyCap(totalDailyBudget, share),
		maxRunInput:  maxRunInput,
		maxRunOutput: maxRunOutput,
	}
}

// DailyCap 返回生效后的成长服务日 Token 硬上限。
func (p *DailyBudgetPool) DailyCap() int64 {
	return p.dailyCap
}

// MaxRunInput 返回单次运行输入 Token 硬上限（<= 40,000）。
func (p *DailyBudgetPool) MaxRunInput() int {
	return p.maxRunInput
}

// MaxRunOutput 返回单次运行输出 Token 硬上限（<= 8,000）。
func (p *DailyBudgetPool) MaxRunOutput() int {
	return p.maxRunOutput
}

// Used 返回指定自然日（UTC）已消耗的成长 Token 总量。
func (p *DailyBudgetPool) Used(now time.Time) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.dayKey != now.UTC().Format(time.DateOnly) {
		return 0
	}
	return p.usedTokens
}

// Remaining 返回当日剩余可用成长 Token 预算。
func (p *DailyBudgetPool) Remaining(now time.Time) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rotateLocked(now)
	rem := p.dailyCap - p.usedTokens
	if rem < 0 {
		return 0
	}
	return rem
}

// AllowRun 校验预计输入/输出是否在单次硬上限与日预算余额内。
func (p *DailyBudgetPool) AllowRun(now time.Time, estIn, estOut int) error {
	if estIn < 0 || estOut < 0 {
		return fmt.Errorf("%w: 非法估算 token (%d/%d)", c.ErrGrowthBudgetExceeded, estIn, estOut)
	}
	if estIn > p.maxRunInput {
		return fmt.Errorf("%w: 输入估算 %d 超过单次上限 %d", c.ErrGrowthBudgetExceeded, estIn, p.maxRunInput)
	}
	if estOut > p.maxRunOutput {
		return fmt.Errorf("%w: 输出估算 %d 超过单次上限 %d", c.ErrGrowthBudgetExceeded, estOut, p.maxRunOutput)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rotateLocked(now)
	if p.dailyCap <= 0 || p.usedTokens >= p.dailyCap || p.usedTokens+int64(estIn+estOut) > p.dailyCap {
		return fmt.Errorf("%w: 日成长预算不足 (used=%d need=%d cap=%d)", c.ErrGrowthBudgetExceeded, p.usedTokens, estIn+estOut, p.dailyCap)
	}
	return nil
}

// Consume 记录一次真实推理消耗并校验是否突破单次或日预算上限。
func (p *DailyBudgetPool) Consume(now time.Time, runIn, runOut, deltaIn, deltaOut int) error {
	if deltaIn < 0 {
		deltaIn = 0
	}
	if deltaOut < 0 {
		deltaOut = 0
	}
	p.mu.Lock()
	p.rotateLocked(now)
	p.usedTokens += int64(deltaIn + deltaOut)
	used := p.usedTokens
	capVal := p.dailyCap
	p.mu.Unlock()

	if runIn > p.maxRunInput {
		return fmt.Errorf("%w: 累计输入 %d 超过单次硬上限 %d", c.ErrGrowthBudgetExceeded, runIn, p.maxRunInput)
	}
	if runOut > p.maxRunOutput {
		return fmt.Errorf("%w: 累计输出 %d 超过单次硬上限 %d", c.ErrGrowthBudgetExceeded, runOut, p.maxRunOutput)
	}
	if capVal <= 0 || used > capVal {
		return fmt.Errorf("%w: 日成长预算耗尽 (used=%d cap=%d)", c.ErrGrowthBudgetExceeded, used, capVal)
	}
	return nil
}

func (p *DailyBudgetPool) rotateLocked(now time.Time) {
	day := now.UTC().Format(time.DateOnly)
	if p.dayKey != day {
		p.dayKey = day
		p.usedTokens = 0
	}
}
