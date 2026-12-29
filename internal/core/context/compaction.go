package context

import (
	"math"
	"slices"
	"sync"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
)

// 只有没有待配对调用的用户消息才能开始新回合。未闭合的最后一轮留在尾部。
func roundStarts(messages []HistoryMessage) []int {
	var starts []int
	pending := map[string]bool{}
	for i, m := range messages {
		if m.Role == "user" && len(pending) == 0 {
			starts = append(starts, i)
		}
		for _, call := range m.ToolCalls {
			pending[call.ID] = true
		}
		if m.ToolCallID != "" {
			delete(pending, m.ToolCallID)
		}
	}
	return starts
}

func (t RecentTurn) role() string {
	if t.ToolCallID != "" {
		return "tool"
	}
	if t.Self || t.Kind == event.KindActionSent || len(t.ToolCalls) > 0 {
		return "assistant"
	}
	return "user"
}

func (t RecentTurn) draft() bool { return t.Attempt || t.Kind == "assistant_attempt" }

// PlanCompactionSplit 返回独立切片，跳过被拒草稿。没有足够回合时不生成摘要。
func PlanCompactionSplit(turns []RecentTurn, tailKeepTurns int) (head, tail []RecentTurn) {
	if tailKeepTurns < 12 || tailKeepTurns > 16 {
		tailKeepTurns = 14
	}
	var messages []HistoryMessage
	for _, t := range turns {
		if t.draft() {
			continue
		}
		t.ToolCalls = slices.Clone(t.ToolCalls)
		tail = append(tail, t)
		messages = append(messages, HistoryMessage{Role: t.role(), ToolCalls: t.ToolCalls, ToolCallID: t.ToolCallID})
	}
	starts := roundStarts(messages)
	if len(starts) <= tailKeepTurns {
		return nil, tail
	}
	cut := starts[len(starts)-tailKeepTurns]
	return tail[:cut:cut], tail[cut:]
}

type ThrashState struct {
	Count         int
	ThrashTripped bool
}

// Observe 的第二个返回值仅在首次熔断时为真。熔断后需显式重置。
func (s ThrashState) Observe(source, compacted int) (ThrashState, bool) {
	if s.ThrashTripped {
		return s, false
	}
	if source <= 0 || compacted < 0 {
		return s, false
	}
	// 释放量至少达到向上取整的五分之一即清零。
	minimum := source / 5
	if source%5 != 0 {
		minimum++
	}
	if source-compacted >= minimum {
		return ThrashState{}, false
	}
	s.Count++
	s.ThrashTripped = s.Count >= 3
	return s, s.ThrashTripped
}

func NewTokenCalibrator() *TokenCalibrator { return new(TokenCalibrator) }

// TokenCalibrator 使用未校准的请求估算和实际 prompt_tokens 更新有界指数均值。
// 每个模型独立持有实例，零值可用。
type TokenCalibrator struct {
	mu     sync.RWMutex
	factor float64
}

func (c *TokenCalibrator) Observe(estimated, actual int) {
	if estimated <= 0 || actual <= 0 {
		return
	}
	ratio := max(0.75, min(2.5, float64(actual)/float64(estimated)))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.factor == 0 {
		c.factor = 1
	}
	c.factor += 0.2 * (ratio - c.factor)
}

func (c *TokenCalibrator) Factor() float64 {
	if c == nil {
		return 1
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.factor == 0 {
		return 1
	}
	return c.factor
}
func (c *TokenCalibrator) Estimate(text string) int {
	return int(math.Ceil(float64(EstimateTokens(text)) * c.Factor()))
}

type HistoryToolCall = reasoner.ToolCall
