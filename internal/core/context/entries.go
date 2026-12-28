package context

import (
	"strings"

	"RaiseMyFish/internal/core/memory"
)

// trimEntries 只保留完整条目。记忆从高分端保留，最近消息从最新端保留，程序性经验按整条保留并维护边界标签。
func trimEntries(d SectionData, remaining int) SectionData {
	if d.Section == SectionProceduralLessons {
		return trimProceduralLessons(d, remaining)
	}
	n := len(d.Lines)
	if remaining <= 0 || n < 2 || n != len(d.Items) {
		return d
	}
	for keep := n - 1; keep > 0; keep-- {
		lo, hi := 0, keep
		if d.Section == SectionRecent {
			lo, hi = n-keep, n
		}
		text := strings.Join(d.Lines[lo:hi], "\n")
		tokens := EstimateTokens(text)
		if tokens > remaining {
			continue
		}
		switch d.Section {
		case SectionTemporal:
			// 只按整条裁剪，至少保留两个区名，不能把历史正文移入权威区。
			if d.Items[hi-1].ID == "historical_episodes" || d.Items[hi-1].Kind == "experience" {
				break
			}
			return d
		case SectionRecent:
			turns, ok := d.Payload.([]RecentTurn)
			if !ok || len(turns) != n {
				return d
			}
			d.Payload = turns[lo:hi]
		case SectionMemory:
			brief, ok := d.Payload.(memory.Brief)
			if !ok || brief.Degraded || len(brief.Items) != n {
				return d
			}
			brief.Items = brief.Items[lo:hi]
			d.Payload = brief
		default:
			return d
		}
		d.Lines = d.Lines[lo:hi]
		d.Items = d.Items[lo:hi]
		d.Text, d.Tokens, d.Truncated = text, tokens, true
		break
	}
	return d
}

// trimProceduralLessons 按整条教训裁剪，确保边界标签与 L0 优先声明永不被截断半截。
func trimProceduralLessons(d SectionData, remaining int) SectionData {
	n := len(d.Lines)
	views, hasViews := d.Payload.([]ProceduralLessonView)
	if remaining <= 0 || n == 0 || n != len(d.Items) {
		d.Text, d.Lines, d.Items, d.Payload, d.Tokens, d.Truncated = "", nil, nil, nil, 0, true
		return d
	}
	for keep := n - 1; keep > 0; keep-- {
		wrapped := wrapProceduralLessonsBlock(d.Lines[:keep])
		tokens := EstimateTokens(wrapped)
		if tokens > remaining {
			continue
		}
		d.Lines = d.Lines[:keep]
		d.Items = d.Items[:keep]
		if hasViews && len(views) == n {
			d.Payload = views[:keep]
		}
		d.Text, d.Tokens, d.Truncated = wrapped, tokens, true
		return d
	}
	d.Text, d.Lines, d.Items, d.Payload, d.Tokens, d.Truncated = "", nil, nil, nil, 0, true
	return d
}

// withoutDrafts 在预算计算和旧渲染路径之前同步过滤正文与引用。
func withoutDrafts(d SectionData) SectionData {
	turns, ok := d.Payload.([]RecentTurn)
	if !ok {
		return d
	}
	for i, t := range turns {
		if !t.draft() {
			continue
		}
		if len(d.Lines) != len(turns) {
			var kept []RecentTurn
			for _, turn := range turns {
				if !turn.draft() {
					kept = append(kept, turn)
				}
			}
			return SectionData{Section: SectionRecent, Payload: kept}
		}
		kept := append([]RecentTurn(nil), turns[:i]...)
		lines := append([]string(nil), d.Lines[:i]...)
		var items []ItemRef
		if len(d.Items) == len(turns) {
			items = append(items, d.Items[:i]...)
		}
		for j := i + 1; j < len(turns); j++ {
			if turns[j].draft() {
				continue
			}
			kept = append(kept, turns[j])
			lines = append(lines, d.Lines[j])
			if len(d.Items) == len(turns) {
				items = append(items, d.Items[j])
			}
		}
		return SectionData{Section: SectionRecent, Text: strings.Join(lines, "\n"), Lines: lines, Items: items, Payload: kept}
	}
	return d
}
