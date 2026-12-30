package contextproviders

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
)

const (
	// MaxSelfSummaryLines 限制 selfProvider 在 PromptTier2Dynamic 中最多输出 2 行固定超短槽位。
	// 与 temporalProvider 至多 1 行运行时节律槽位合计严格封顶 2–3 行，防止多事件与长文本叠加。
	MaxSelfSummaryLines = 2
	maxSelfStatusRunes  = 96
	maxSelfRecentRunes  = 88
	maxSelfNoteRunes    = 24
	maxSelfRecentNotes  = 3
)

type selfProvider struct{ dep Deps }

func (selfProvider) Section() corecontext.Section { return corecontext.SectionSelf }

func (p selfProvider) Provide(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	if p.dep.Self == nil {
		return corecontext.SectionData{}, errors.New("自我仓储未装配")
	}
	now := req.Now
	if now.IsZero() {
		now = p.dep.Now().UTC()
	}
	state, err := self.ReadStateAt(ctx, p.dep.Self, now)
	if err != nil {
		return corecontext.SectionData{}, err
	}
	allowInternal := req.CanReadInternalPresence()
	presence, err := self.CurrentPresenceFor(ctx, p.dep.Self, allowInternal)
	if err != nil && !errors.Is(err, self.ErrNotFound) {
		return corecontext.SectionData{}, err
	}
	narrative, err := p.dep.Self.LatestSharedNarrative(ctx, "", p.dep.SelfID)
	if err != nil && !errors.Is(err, self.ErrNotFound) {
		return corecontext.SectionData{}, err
	}
	commitments, err := p.dep.Self.OpenCommitments(ctx, req.ThreadID)
	if err != nil {
		return corecontext.SectionData{}, err
	}
	fresh := presence.Online && presence.EndedAt == nil && !presence.StartedAt.IsZero() && !now.Before(presence.StartedAt) && now.Sub(presence.StartedAt) < 5*time.Minute && len(req.Scene.RecentActions) == 0
	gap := p.latestGap(ctx, now, allowInternal, fresh)
	card := corecontext.SelfCard{
		Name: p.dep.SelfID, State: state, Presence: presence,
		Gap: gap, Narrative: narrative.Text, RecentActions: append([]scene.SelfAction(nil), req.Scene.RecentActions...),
		Commitments: commitments,
	}

	items := []corecontext.ItemRef{{Kind: "self_state", ID: state.ID}}
	if presence.ID != 0 {
		items = append(items, corecontext.ItemRef{Kind: "presence", ID: fmt.Sprint(presence.ID)})
	}
	if narrative.ID != "" {
		items = append(items, corecontext.ItemRef{Kind: "narrative", ID: narrative.ID})
	}

	// 槽位 1：固定超短核心状态栏（在线态 + 四维状态 + 离线/承诺/表达提示，严格单行封顶）。
	loc := resolveDisplayLocation(p.dep.TimeZone)
	lines := make([]string, 0, MaxSelfSummaryLines)
	// 结构化历史仍供授权查询，过窗后不再将旧离线事件渲染成当前状态。
	statusGap := gap
	if !fresh || gap != nil && now.Sub(gap.To) >= 5*time.Minute {
		statusGap = nil
	}
	lines = append(lines, formatSelfStatusSlot(presence, state, statusGap, len(commitments), loc))

	// 槽位 2：固定超短近期自身动态栏（优先展示 24h 自身感知压缩摘要，无感知事件时回退到单行自述/近动）。
	var recentLine, billing, timing string
	if presence.Online && !presence.StartedAt.IsZero() {
		elapsed := max(time.Duration(0), now.Sub(presence.StartedAt))
		uptime := fmt.Sprintf("本次上线%s，已持续在线%d分钟", presence.StartedAt.In(loc).Format("01-02 15:04"), int(elapsed.Minutes()))
		if fresh {
			uptime += "，刚上线不久，切勿说一直在线"
		}
		if statusGap != nil {
			timing = uptime
		} else {
			lines[0] = truncateSingleLine(uptime+"｜"+lines[0], maxSelfStatusRunes)
		}
	}
	if p.dep.SelfPerception != nil {
		view := p.dep.SelfPerception.RuntimeView(ctx, self.RuntimePerceptionQuery{
			Now:              now,
			Channel:          req.Audience.Channel,
			ThreadID:         req.ThreadID,
			ActorID:          req.Audience.ActorID,
			Private:          req.Audience.Private,
			AllowOwnerSystem: allowInternal,
		})
		switch b := view.Billing; {
		case b.HTTP402:
			billing = "API 余额不足（HTTP 402）"
		case b.Status == "insufficient":
			billing = "API 余额不足"
		case b.Status == "available":
			billing = "API 计费可用"
		case b.Status == "unsupported":
			billing = "API 余额不支持查询"
		case b.Status == "unknown" && !b.CheckedAt.IsZero():
			billing = "API 余额未知"
		}
		if view.Billing.Balance != "" {
			billing += " " + view.Billing.Balance + " " + view.Billing.Currency
		}
		notes := make([]self.RuntimeSelfNote, 0, len(view.RecentSelf))
		for _, n := range view.RecentSelf {
			if n.Kind == event.KindSystemRestartRecovered && (!fresh || now.Sub(n.ObservedAt) >= 5*time.Minute) {
				continue
			}
			notes = append(notes, n)
		}
		selected := selectCompactSelfNotes(notes, allowInternal, maxSelfRecentNotes)
		if len(selected) > 0 {
			notes := make([]string, 0, len(selected))
			for _, note := range selected {
				if summary := truncateSingleLine(note.Summary, maxSelfNoteRunes); summary != "" {
					notes = append(notes, summary)
					items = append(items, corecontext.ItemRef{Kind: "self_perception", ID: note.EventID})
				}
			}
			if len(notes) > 0 {
				recentLine = truncateSingleLine("近期自身感知："+strings.Join(notes, "；"), maxSelfRecentRunes)
			}
		}
	}
	if statusGap == nil && gap != nil && gap.InternalText != "" && allowInternal && recentLine == "" && len(req.Scene.RecentActions) == 0 {
		recentLine = "历史离线原因：" + truncateSingleLine(gap.InternalText, 40)
	}
	if recentLine == "" {
		nar := compactNarrativeSlot(narrative.Text, 72)
		act := recentActionsSlot(card.RecentActions, 2, 24)
		switch {
		case nar != "" && act != "":
			recentLine = truncateSingleLine("近况："+compactNarrativeSlot(narrative.Text, 40)+"｜近动："+recentActionsSlot(card.RecentActions, 2, 18), maxSelfRecentRunes)
		case nar != "":
			recentLine = truncateSingleLine("近况："+nar, maxSelfRecentRunes)
		case act != "":
			recentLine = truncateSingleLine("近动："+act, maxSelfRecentRunes)
		}
	}

	if billing != "" {
		recentLine = truncateSingleLine(strings.TrimSuffix(billing+"｜"+recentLine, "｜"), maxSelfRecentRunes)
	}
	if timing != "" {
		recentLine = truncateSingleLine(strings.TrimSuffix(timing+"｜"+recentLine, "｜"), maxSelfStatusRunes)
	}
	if recentLine != "" {
		lines = append(lines, recentLine)
	}
	if len(lines) > MaxSelfSummaryLines {
		lines = lines[:MaxSelfSummaryLines]
	}

	return corecontext.SectionData{
		Section: corecontext.SectionSelf,
		Lines:   lines,
		Text:    strings.Join(lines, "\n"),
		Payload: card,
		Items:   items,
	}, nil
}

func formatSelfStatusSlot(presence self.PresenceInterval, state self.State, gap *self.Gap, openCommitments int, loc *time.Location) string {
	var b strings.Builder
	fmt.Fprintf(&b, "状态：%s｜精力%.1f 心情%.1f 电量%.1f 压力%.1f",
		onlineText(presence, loc), state.Energy, state.Mood, state.SocialBattery, state.Stress)
	switch {
	case gap != nil:
		hours := int(gap.Duration.Hours())
		if gap.InternalText != "" {
			pub := truncateSingleLine(gap.PublicText, 16)
			intl := truncateSingleLine(gap.InternalText, 40)
			if pub != "" {
				fmt.Fprintf(&b, "｜离线%dh %s/内:%s", hours, pub, intl)
			} else {
				fmt.Fprintf(&b, "｜离线%dh 内:%s", hours, intl)
			}
		} else if pub := truncateSingleLine(gap.PublicText, 24); pub != "" {
			fmt.Fprintf(&b, "｜离线%dh %s", hours, pub)
		} else {
			fmt.Fprintf(&b, "｜离线%dh", hours)
		}
	case openCommitments > 0:
		fmt.Fprintf(&b, "｜待办%d条", openCommitments)
	default:
		if guidance := truncateSingleLine(state.ReplyGuidance(), 22); guidance != "" {
			b.WriteString("｜表达建议：")
			b.WriteString(guidance)
		}
	}
	return truncateSingleLine(b.String(), maxSelfStatusRunes)
}

// selectCompactSelfNotes 对最近 24h 自身感知事件按事件类型去重并压至至多 limit 条：
// 1. 同类事件仅保留最新一条，避免多事件刷屏叠加；
// 2. 主人可见场景下确保 Severity>=3 告警不被低级事件挤出槽位；
// 3. 返回结果保持时间正序。
func selectCompactSelfNotes(notes []self.RuntimeSelfNote, allowOwnerSystem bool, limit int) []self.RuntimeSelfNote {
	if len(notes) == 0 || limit <= 0 {
		return nil
	}
	// 先从最新向最旧去重同类事件，保证同类多条叠加只留最新一条。
	seenKind := make(map[event.Kind]struct{}, len(notes))
	dedupRev := make([]self.RuntimeSelfNote, 0, len(notes))
	for i := len(notes) - 1; i >= 0; i-- {
		n := notes[i]
		if strings.TrimSpace(n.Summary) == "" {
			continue
		}
		if _, exists := seenKind[n.Kind]; exists {
			continue
		}
		seenKind[n.Kind] = struct{}{}
		dedupRev = append(dedupRev, n)
	}
	if len(dedupRev) == 0 {
		return nil
	}

	picked := make([]self.RuntimeSelfNote, 0, min(limit, len(dedupRev)))
	used := make([]bool, len(dedupRev))
	if allowOwnerSystem {
		for i, n := range dedupRev {
			if n.Severity >= 3 {
				picked = append(picked, n)
				used[i] = true
				break
			}
		}
	}
	for i, n := range dedupRev {
		if len(picked) >= limit {
			break
		}
		if used[i] {
			continue
		}
		picked = append(picked, n)
		used[i] = true
	}
	// 恢复时间正序（若时间相同按原顺序逆转恢复）。
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	return picked
}

func recentActionsSlot(actions []scene.SelfAction, limit, eachRunes int) string {
	if len(actions) == 0 || limit <= 0 {
		return ""
	}
	parts := make([]string, 0, min(limit, len(actions)))
	for i := len(actions) - 1; i >= 0 && len(parts) < limit; i-- {
		if text := truncateSingleLine(actions[i].Text, eachRunes); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "；")
}

func compactNarrativeSlot(text string, maxRunes int) string {
	s := truncateSingleLine(text, 256)
	if idx := strings.Index(s, "最近我确实说过："); idx >= 0 {
		s = s[idx:]
	}
	return truncateRunes(s, maxRunes)
}

func truncateSingleLine(s string, maxRunes int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.Join(strings.Fields(s), " ")
	return truncateRunes(s, maxRunes)
}

func (p selfProvider) latestGap(ctx context.Context, now time.Time, allowInternal, fresh bool) *self.Gap {
	from := now.Add(-14 * 24 * time.Hour)
	intervals, err := self.ListPresenceFor(ctx, p.dep.Self, from, now, 200, allowInternal)
	if err != nil {
		return nil
	}
	for i := len(intervals) - 1; i >= 0; i-- {
		interval := intervals[i]
		if interval.Online || interval.EndedAt == nil {
			continue
		}
		// 保留主人显式注入的历史事实，自动重连仅展示于本次上线首轮。
		if interval.ReasonCode != "owner_injected" && (!fresh || now.Sub(*interval.EndedAt) >= 5*time.Minute) {
			return nil
		}
		if now.Sub(*interval.EndedAt) > 7*24*time.Hour {
			return nil
		}
		gap := &self.Gap{
			From: interval.StartedAt, To: *interval.EndedAt,
			Duration: interval.EndedAt.Sub(interval.StartedAt), IntervalID: interval.ID,
			Known: interval.PublicText != "", PublicText: interval.PublicText,
		}
		if allowInternal {
			gap.InternalText = interval.ReasonText
		}
		return gap
	}
	return nil
}

func onlineText(p self.PresenceInterval, loc *time.Location) string {
	if p.ID == 0 {
		return "无在场记录"
	}
	if p.Online && p.EndedAt == nil {
		return "在线"
	}
	if p.EndedAt != nil {
		if loc == nil {
			loc = resolveDisplayLocation("")
		}
		return "离线(" + p.EndedAt.In(loc).Format("01-02 15:04") + ")"
	}
	return "离线"
}
