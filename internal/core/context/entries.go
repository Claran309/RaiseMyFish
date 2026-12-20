package context

import (
	"strings"

	"RaiseMyFish/internal/core/memory"
)

// trimEntries 只保留完整条目。记忆从高分端保留，最近消息从最新端保留。
func trimEntries(d SectionData, remaining int) SectionData {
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
