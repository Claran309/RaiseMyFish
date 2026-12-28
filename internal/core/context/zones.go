package context

import (
	"encoding/json"
	"fmt"
	"html"
	"slices"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func (r Request) checkpoint(auth FourZoneAuthState) *CompactionSnapshot {
	x := r.Compaction
	if x == nil || r.ThreadID == "" || x.ThreadID != r.ThreadID || r.Audience.ThreadID != r.ThreadID || !x.Channel.Valid() || x.Channel != r.Audience.Channel ||
		x.OwnerID != "" && (!auth.ScopeChecked || x.OwnerID != auth.Scope.PersonID) || x.EndSeq <= 0 || x.EndSeq < x.StartSeq {
		return nil
	}
	switch x.Scope {
	case event.ScopePublic, event.ScopeRoom:
		if !r.Audience.Private {
			return x
		}
	case event.ScopeSystem, event.ScopeUserPrivate:
		if r.Audience.Private && auth.ScopeChecked && auth.PrivateVerified && x.OwnerID != "" && (x.Scope != event.ScopeSystem || x.OwnerID == person.OwnerID && auth.Scope.VerifiedScope == event.ScopeSystem) {
			return x
		}
	}
	return nil
}

func checkpointText(x *CompactionSnapshot) string {
	// 将不可信正文编码为数据，避免伪造结束标签或新槽位。
	summary, _ := json.Marshal(x.SummaryText)
	side, _ := json.Marshal(x.SideConstraints)
	return fmt.Sprintf("## 会话摘要（历史资料）\n<checkpoint>%s</checkpoint>\n\n## 侧向约束（称呼禁忌、未决约定、群规）\n<side_constraints>%s</side_constraints>", summary, side)
}

func retained(t RecentTurn, text string) string {
	seq := fmt.Sprint(t.Seq)
	if t.Seq == 0 {
		seq = html.EscapeString(t.EventID)
	}
	return fmt.Sprintf(`<retained_user_message original_time="%s" seq="%s">%s</retained_user_message>`, t.At.UTC().Format(time.RFC3339), seq, html.EscapeString(text))
}

// 兼容原有消息字段，按静态、会话（关系及历史）、动态三个预算区分配。
func (p *FourZonePrompt) allocate(r Request, auth FourZoneAuthState, turns []RecentTurn, sections map[Section]SectionData) {
	if r.MaxPromptTokens <= 0 {
		r.MaxPromptTokens = 32768
	}
	if r.Zone2MaxTokens <= 0 {
		r.Zone2MaxTokens = MaxZone3HistoryTokens
	}
	if r.Zone3MaxTokens <= 0 {
		r.Zone3MaxTokens = MaxDynamicSuffixTokens
	}
	factor := r.Calibrator.Factor()
	remaining := int(float64(r.MaxPromptTokens)/factor) - EstimateTokens(p.Zone1Static) - EstimateTokens(p.MandatoryGuard) - EstimateTokens(p.CurrentUserRequest)
	session := max(0, min(int(float64(r.Zone2MaxTokens)/factor), remaining))
	r.Compaction = r.checkpoint(auth)
	if x := r.Compaction; x != nil {
		p.Active = true
		cp := checkpointText(x)
		if EstimateTokens(cp) > session {
			// 不得在摘要未注入时跳过原文。
			r.Compaction = nil
			p.CheckpointOverflow = true
		} else {
			full := strings.TrimSpace(p.Zone2Session + "\n\n" + cp)
			if EstimateTokens(full) > session {
				full = cp
			}
			p.Zone2Session = full
		}
	}
	if EstimateTokens(p.Zone2Session) > session {
		p.Zone2Session = ""
	}
	relation := EstimateTokens(p.Zone2Session)
	p.Zone3Budget = session - relation
	if p.Zone3Budget > 0 {
		p.Zone3History, p.Zone3Epoch, p.Zone3Tokens = buildAppendOnlyHistory(r, turns, !p.Active || auth.ScopeChecked && auth.PrivateVerified, p.Zone3Budget)
	}
	remaining -= relation + p.Zone3Tokens
	p.Zone4Budget = max(0, min(int(float64(r.Zone3MaxTokens)/factor), remaining))
	if p.Zone4Budget > 0 {
		p.Zone4Dynamic, p.Zone4Tokens, p.Zone4Truncated = buildZone4Dynamic(r, sections, p.Zone4Budget)
	} else {
		p.Zone4Truncated = true
	}
}

func (m HistoryMessage) toolData() string {
	if m.ToolCallID == "" && len(m.ToolCalls) == 0 {
		return ""
	}
	data, _ := json.Marshal([]any{m.ToolCallID, m.ToolCalls})
	return string(data)
}

// 授权、触发消息过滤或上游预算裁剪均可能使工具对不完整。仅投影连续闭合的工具组。
func closedTools(messages []HistoryMessage) []HistoryMessage {
	out := make([]HistoryMessage, 0, len(messages))
	for i := 0; i < len(messages); {
		m := messages[i]
		i++
		if m.ToolCallID != "" {
			continue
		}
		if len(m.ToolCalls) == 0 {
			out = append(out, m)
			continue
		}
		pending := map[string]bool{}
		for _, call := range m.ToolCalls {
			if call.ID != "" {
				pending[call.ID] = true
			}
		}
		if len(pending) != len(m.ToolCalls) {
			continue
		}
		start := i - 1
		for i < len(messages) && pending[messages[i].ToolCallID] {
			delete(pending, messages[i].ToolCallID)
			i++
		}
		if len(pending) == 0 {
			out = append(out, messages[start:i]...)
		}
	}
	return out
}

func budgetHistory(messages []HistoryMessage, budget int, x *CompactionSnapshot) ([]HistoryMessage, int, int) {
	messages = closedTools(messages)
	starts := roundStarts(messages)
	if x != nil && x.ThrashCount >= 3 {
		keep := x.TailKeepTurns
		if keep < 12 || keep > 16 {
			keep = 14
		}
		if len(starts) > keep {
			starts = starts[len(starts)-keep:]
			messages = messages[starts[0]:]
			starts = roundStarts(messages)
		}
	}
	if len(starts) == 0 || starts[0] != 0 {
		starts = slices.Insert(starts, 0, 0)
	}
	used, start := 0, len(messages)
	for i := len(starts) - 1; i >= 0; i-- {
		cost := 0
		for _, m := range messages[starts[i]:start] {
			cost += EstimateTokens(m.Content) + EstimateTokens(m.toolData()) + 2
		}
		if used+cost > budget {
			break
		}
		used += cost
		start = starts[i]
	}
	return messages[start:], 0, used
}
