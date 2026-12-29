// Package growth 实现 V4-M4 两阶段异步成长巩固编排引擎（无锁推理、租约心跳、预算与安全熔断）。
package growth

import (
	"fmt"
	"sync"
	"time"

	c "RaiseMyFish/internal/core/cognition"
)

type budgetWindow struct {
	used     int64
	reserved int64
}

// BudgetReservation 表示一次已原子预留的日/小时 Token 预算凭证，必须通过 Settle 或 Release 结清。
type BudgetReservation struct {
	dayKey  string
	hourKey string
	estIn   int
	estOut  int
	settled bool
}

// EstimatedInput 返回本次预留的输入估算 Token。
func (r *BudgetReservation) EstimatedInput() int {
	if r == nil {
		return 0
	}
	return r.estIn
}

// EstimatedOutput 返回本次预留的输出估算 Token。
func (r *BudgetReservation) EstimatedOutput() int {
	if r == nil {
		return 0
	}
	return r.estOut
}

// DailyBudgetPool 管理 GrowthService 独立的日/小时双窗口 Token 预算池（强制 <= 15% 预算占比与单轮 40k/8k 硬上限），
// 所有 LLM 调用前必须通过 Reserve 原子预留，结束后经 Settle 按实际用量结算并释放未用预留。
type DailyBudgetPool struct {
	mu              sync.Mutex
	dailyCap        int64
	hourlyCap       int64
	maxRunInput     int
	maxRunOutput    int
	dayWindows      map[string]*budgetWindow
	hourWindows     map[string]*budgetWindow
	minRetainedDay  string
	minRetainedHour string
}

// NewBudgetPool 构造带日/小时双窗口的成长服务预算池，自动钳位 <= 15% 占比与 40k/8k 单次硬上限。
func NewBudgetPool(totalDailyBudget, totalHourlyBudget int64, share float64, maxRunInput, maxRunOutput int) *DailyBudgetPool {
	if maxRunInput <= 0 || maxRunInput > c.DefaultPhase2MaxInputTokens {
		maxRunInput = c.DefaultPhase2MaxInputTokens
	}
	if maxRunOutput <= 0 || maxRunOutput > c.DefaultPhase2MaxOutputTokens {
		maxRunOutput = c.DefaultPhase2MaxOutputTokens
	}
	dailyCap := c.ComputeGrowthDailyCap(totalDailyBudget, share)
	hourlyCap := c.ComputeGrowthHourlyCap(totalHourlyBudget, share, dailyCap, int64(maxRunInput+maxRunOutput))
	return &DailyBudgetPool{
		dailyCap:     dailyCap,
		hourlyCap:    hourlyCap,
		maxRunInput:  maxRunInput,
		maxRunOutput: maxRunOutput,
		dayWindows:   make(map[string]*budgetWindow),
		hourWindows:  make(map[string]*budgetWindow),
	}
}

// NewDailyBudgetPool 构造独立的成长服务预算池（默认小时上限按日上限与单轮上限推导）。
func NewDailyBudgetPool(totalDailyBudget int64, share float64, maxRunInput, maxRunOutput int) *DailyBudgetPool {
	return NewBudgetPool(totalDailyBudget, 0, share, maxRunInput, maxRunOutput)
}

// DailyCap 返回生效后的成长服务日 Token 硬上限。
func (p *DailyBudgetPool) DailyCap() int64 {
	return p.dailyCap
}

// HourlyCap 返回生效后的成长服务小时 Token 硬上限。
func (p *DailyBudgetPool) HourlyCap() int64 {
	return p.hourlyCap
}

// MaxRunInput 返回单次运行输入 Token 硬上限（<= 40,000）。
func (p *DailyBudgetPool) MaxRunInput() int {
	return p.maxRunInput
}

// MaxRunOutput 返回单次运行输出 Token 硬上限（<= 8,000）。
func (p *DailyBudgetPool) MaxRunOutput() int {
	return p.maxRunOutput
}

// Used 返回指定自然日（UTC）已结算消耗的成长 Token 总量。
func (p *DailyBudgetPool) Used(now time.Time) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w, ok := p.dayWindows[dayWindowKey(now)]; ok {
		return w.used
	}
	return 0
}

// HourlyUsed 返回指定自然小时（UTC）已结算消耗的成长 Token 总量。
func (p *DailyBudgetPool) HourlyUsed(now time.Time) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w, ok := p.hourWindows[hourWindowKey(now)]; ok {
		return w.used
	}
	return 0
}

// Reserved 返回指定时刻日/小时窗口内正在途的预留 Token 总量。
func (p *DailyBudgetPool) Reserved(now time.Time) (dayReserved, hourReserved int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w, ok := p.dayWindows[dayWindowKey(now)]; ok {
		dayReserved = w.reserved
	}
	if w, ok := p.hourWindows[hourWindowKey(now)]; ok {
		hourReserved = w.reserved
	}
	return dayReserved, hourReserved
}

// DailyRemaining 返回当日剩余可预留成长 Token 预算。
func (p *DailyBudgetPool) DailyRemaining(now time.Time) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.dayWindows[dayWindowKey(now)]
	var taken int64
	if w != nil {
		taken = w.used + w.reserved
	}
	rem := p.dailyCap - taken
	if rem < 0 {
		return 0
	}
	return rem
}

// HourlyRemaining 返回当前小时剩余可预留成长 Token 预算。
func (p *DailyBudgetPool) HourlyRemaining(now time.Time) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	w := p.hourWindows[hourWindowKey(now)]
	var taken int64
	if w != nil {
		taken = w.used + w.reserved
	}
	rem := p.hourlyCap - taken
	if rem < 0 {
		return 0
	}
	return rem
}

// Remaining 返回当前时刻日/小时双窗口中更严格的剩余可用成长 Token 预算。
func (p *DailyBudgetPool) Remaining(now time.Time) int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	var dTaken, hTaken int64
	if dw := p.dayWindows[dayWindowKey(now)]; dw != nil {
		dTaken = dw.used + dw.reserved
	}
	if hw := p.hourWindows[hourWindowKey(now)]; hw != nil {
		hTaken = hw.used + hw.reserved
	}
	dRem := p.dailyCap - dTaken
	hRem := p.hourlyCap - hTaken
	rem := min(dRem, hRem)
	if rem < 0 {
		return 0
	}
	return rem
}

// Reserve 在发起任何 LLM 调用前原子预留日/小时双窗口与单轮硬上限额度（拒绝零估算）。
func (p *DailyBudgetPool) Reserve(now time.Time, priorRunIn, priorRunOut, estIn, estOut int) (*BudgetReservation, error) {
	if priorRunIn < 0 || priorRunOut < 0 || estIn < 0 || estOut < 0 {
		return nil, fmt.Errorf("%w: 非法预算参数 (prior=%d/%d est=%d/%d)", c.ErrGrowthBudgetExceeded, priorRunIn, priorRunOut, estIn, estOut)
	}
	if estIn+estOut <= 0 {
		return nil, fmt.Errorf("%w: 预留估算不得为零", c.ErrGrowthBudgetExceeded)
	}
	if priorRunIn+estIn > p.maxRunInput {
		return nil, fmt.Errorf("%w: 输入估算 %d+%d 超过单次上限 %d", c.ErrGrowthBudgetExceeded, priorRunIn, estIn, p.maxRunInput)
	}
	if priorRunOut+estOut > p.maxRunOutput {
		return nil, fmt.Errorf("%w: 输出估算 %d+%d 超过单次上限 %d", c.ErrGrowthBudgetExceeded, priorRunOut, estOut, p.maxRunOutput)
	}

	dKey := dayWindowKey(now)
	hKey := hourWindowKey(now)
	need := int64(estIn + estOut)

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.dailyCap <= 0 || p.hourlyCap <= 0 {
		return nil, fmt.Errorf("%w: 成长预算上限为零 (daily=%d hourly=%d)", c.ErrGrowthBudgetExceeded, p.dailyCap, p.hourlyCap)
	}
	if dKey < p.minRetainedDay || hKey < p.minRetainedHour {
		return nil, fmt.Errorf("%w: 时钟回拨至 %s，早于预算保留边界（日 %s，小时 %s）", c.ErrGrowthBudgetExceeded, hKey, p.minRetainedDay, p.minRetainedHour)
	}
	// 含当前 UTC 窗口，水位只前进。每次预留也回收刚结清的过期窗口。
	p.minRetainedDay = max(p.minRetainedDay, dayWindowKey(now.UTC().AddDate(0, 0, -6)))
	p.minRetainedHour = max(p.minRetainedHour, hourWindowKey(now.Add(-47*time.Hour)))
	pruneBudgetWindows(p.dayWindows, p.minRetainedDay)
	pruneBudgetWindows(p.hourWindows, p.minRetainedHour)
	dw := p.getOrCreateWindowLocked(p.dayWindows, dKey)
	hw := p.getOrCreateWindowLocked(p.hourWindows, hKey)
	if dw.used+dw.reserved+need > p.dailyCap {
		return nil, fmt.Errorf("%w: 日成长预算不足 (used=%d reserved=%d need=%d cap=%d)", c.ErrGrowthBudgetExceeded, dw.used, dw.reserved, need, p.dailyCap)
	}
	if hw.used+hw.reserved+need > p.hourlyCap {
		return nil, fmt.Errorf("%w: 小时成长预算不足 (used=%d reserved=%d need=%d cap=%d)", c.ErrGrowthBudgetExceeded, hw.used, hw.reserved, need, p.hourlyCap)
	}

	dw.reserved += need
	hw.reserved += need
	return &BudgetReservation{
		dayKey:  dKey,
		hourKey: hKey,
		estIn:   estIn,
		estOut:  estOut,
	}, nil
}

// Settle 结算一次真实 LLM 调用的实际用量，释放原窗口预留并记入实际（或未知时的保守预估）消耗。
// 返回本次记账的实际输入/输出 Token 与可能的超限错误。
func (p *DailyBudgetPool) Settle(res *BudgetReservation, priorRunIn, priorRunOut, actualIn, actualOut int, unknown bool) (settledIn, settledOut int, err error) {
	if res == nil {
		return 0, 0, fmt.Errorf("%w: 缺少预算预留凭证", c.ErrGrowthBudgetExceeded)
	}
	if actualIn < 0 {
		actualIn = 0
	}
	if actualOut < 0 {
		actualOut = 0
	}
	if unknown {
		actualIn = res.estIn
		actualOut = res.estOut
	} else {
		// 仅返回单侧正 usage 时，缺失维度按本次预留值保守结算，防止零值漏扣。
		if actualIn <= 0 {
			actualIn = res.estIn
		}
		if actualOut <= 0 {
			actualOut = res.estOut
		}
	}

	p.mu.Lock()
	if res.settled {
		p.mu.Unlock()
		return 0, 0, nil
	}
	res.settled = true
	estTotal := int64(res.estIn + res.estOut)
	actTotal := int64(actualIn + actualOut)

	dw := p.getOrCreateWindowLocked(p.dayWindows, res.dayKey)
	hw := p.getOrCreateWindowLocked(p.hourWindows, res.hourKey)
	dw.reserved = max(0, dw.reserved-estTotal)
	hw.reserved = max(0, hw.reserved-estTotal)
	dw.used += actTotal
	hw.used += actTotal
	dayUsed := dw.used
	dayReserved := dw.reserved
	hourUsed := hw.used
	hourReserved := hw.reserved
	dailyCap := p.dailyCap
	hourlyCap := p.hourlyCap
	p.mu.Unlock()

	if actualOut > res.estOut {
		return actualIn, actualOut, fmt.Errorf("%w: 实际输出 %d 超过本次预留上限 %d", c.ErrGrowthBudgetExceeded, actualOut, res.estOut)
	}
	if priorRunIn+actualIn > p.maxRunInput {
		return actualIn, actualOut, fmt.Errorf("%w: 累计输入 %d 超过单次硬上限 %d", c.ErrGrowthBudgetExceeded, priorRunIn+actualIn, p.maxRunInput)
	}
	if priorRunOut+actualOut > p.maxRunOutput {
		return actualIn, actualOut, fmt.Errorf("%w: 累计输出 %d 超过单次硬上限 %d", c.ErrGrowthBudgetExceeded, priorRunOut+actualOut, p.maxRunOutput)
	}
	if dailyCap <= 0 || dayUsed > dailyCap || dayUsed+dayReserved > dailyCap {
		return actualIn, actualOut, fmt.Errorf("%w: 日成长预算超支 (used=%d reserved=%d cap=%d)", c.ErrGrowthBudgetExceeded, dayUsed, dayReserved, dailyCap)
	}
	if hourlyCap <= 0 || hourUsed > hourlyCap || hourUsed+hourReserved > hourlyCap {
		return actualIn, actualOut, fmt.Errorf("%w: 小时成长预算超支 (used=%d reserved=%d cap=%d)", c.ErrGrowthBudgetExceeded, hourUsed, hourReserved, hourlyCap)
	}
	return actualIn, actualOut, nil
}

// Release 释放尚未发起 LLM 调用的预留凭证（幂等）。
func (p *DailyBudgetPool) Release(res *BudgetReservation) {
	if res == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if res.settled {
		return
	}
	res.settled = true
	estTotal := int64(res.estIn + res.estOut)
	if dw, ok := p.dayWindows[res.dayKey]; ok {
		dw.reserved = max(0, dw.reserved-estTotal)
	}
	if hw, ok := p.hourWindows[res.hourKey]; ok {
		hw.reserved = max(0, hw.reserved-estTotal)
	}
}

func (p *DailyBudgetPool) getOrCreateWindowLocked(m map[string]*budgetWindow, key string) *budgetWindow {
	w, ok := m[key]
	if !ok {
		w = &budgetWindow{}
		m[key] = w
	}
	return w
}

func pruneBudgetWindows(windows map[string]*budgetWindow, boundary string) {
	for key, w := range windows {
		if key < boundary && w.reserved == 0 {
			delete(windows, key)
		}
	}
}

func dayWindowKey(now time.Time) string {
	return now.UTC().Format(time.DateOnly)
}

func hourWindowKey(now time.Time) string {
	return now.UTC().Format("2006-01-02T15")
}
