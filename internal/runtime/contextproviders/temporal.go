package contextproviders

import (
	"context"
	"fmt"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type TemporalSource interface {
	c.TemporalStore
	c.ExperienceRetriever
}
type temporalProvider struct {
	source     TemporalSource
	perception self.RuntimePerceptionReader
	loc        *time.Location
	now        func() time.Time
}

func (temporalProvider) Section() cc.Section { return cc.SectionTemporal }

func (p temporalProvider) Provide(ctx context.Context, r cc.Request) (cc.SectionData, error) {
	d := cc.SectionData{Section: cc.SectionTemporal}
	if p.source != nil {
		u, err := toolruntime.TemporalAudience(ctx, p.source, r)
		if err != nil {
			return d, err
		}
		if u.PersonID != "" {
			t, err := p.source.TruthAt(ctx, u, r.Now)
			if err != nil {
				return d, err
			}
			var history []c.ExperienceEvent
			if r.Opportunity != nil && len(r.Opportunity.Triggers) > 0 {
				tr := r.Opportunity.Triggers[len(r.Opportunity.Triggers)-1]
				hits, err := p.source.RecallExperiences(ctx, u, c.RecallQuery{PersonID: u.PersonID, Query: tr.Text, Now: r.Now})
				if err != nil {
					return d, err
				}
				for _, hit := range hits {
					if hit.Experience.SourceEventID != tr.EventID {
						history = append(history, hit.Experience)
					}
				}
			}
			d = renderTruth(t, history)
		}
	}

	now := r.Now
	if now.IsZero() && p.perception != nil && p.now != nil {
		now = p.now().UTC()
	}
	targetActorID := strings.TrimSpace(r.Audience.ActorID)
	if targetActorID == "" && r.Opportunity != nil {
		targetActorID = strings.TrimSpace(r.Opportunity.AddresseeID)
	}
	loc := p.loc
	if loc == nil {
		loc = c.UTC8()
	}

	var view self.RuntimePerceptionView
	hasView := false
	if p.perception != nil {
		qCh, qThread := r.Audience.Channel, r.ThreadID
		if !r.Audience.Private && (qCh == event.ChannelDM || strings.HasPrefix(strings.TrimSpace(qThread), "dm:")) {
			qCh, qThread = "", ""
		}
		view = p.perception.RuntimeView(ctx, self.RuntimePerceptionQuery{
			Now:              now,
			Channel:          qCh,
			ThreadID:         qThread,
			ActorID:          targetActorID,
			Private:          r.Audience.Private,
			AllowOwnerSystem: r.CanReadInternalPresence(),
		})
		hasView = true
	} else if !now.IsZero() {
		local := now.In(loc)
		segKey, segCode := event.SegmentForLocalTime(local)
		view = self.RuntimePerceptionView{
			LocalDate:      local.Format("2006-01-02"),
			LocalTime:      local.Format("15:04"),
			TimeSegmentKey: segKey,
			TimeSegment:    event.TimeSegmentLabel(segCode),
		}
		hasView = true
	}

	if hasView {
		intervalNote := sameScopeInteractionIntervalNote(r, targetActorID, now, view)
		appendRuntimeTimeRhythm(&d, view, intervalNote)
	}
	return d, nil
}

const (
	// MaxRuntimeTimeLines 限制 temporalProvider 运行时自身时间节律至多占 1 行超短槽位。
	MaxRuntimeTimeLines     = 1
	maxRuntimeTimeLineRunes = 88
	maxRuntimeIdleNoteRunes = 36
)

func sameScopeInteractionIntervalNote(r cc.Request, targetActorID string, now time.Time, view self.RuntimePerceptionView) string {
	if note := strings.TrimSpace(view.ThreadIdleNote); note != "" {
		return note
	}
	if now.IsZero() {
		return ""
	}
	sameActorAt, sameRoomAt := findPriorScopedInteraction(r, targetActorID, now)
	if sameActorAt.IsZero() && !view.LastInteractionAt.IsZero() && view.LastInteractionAt.Before(now) {
		if view.LastInteractionSameActor {
			sameActorAt = view.LastInteractionAt
		} else if !r.Audience.Private && sameRoomAt.IsZero() {
			sameRoomAt = view.LastInteractionAt
		}
	}
	if !sameActorAt.IsZero() {
		if gap := formatInteractionGap(now.Sub(sameActorAt)); gap != "" {
			if r.Audience.Private {
				return "距上次私聊互动" + gap
			}
			return "距上次和对方同场互动" + gap
		}
	}
	if !r.Audience.Private && !sameRoomAt.IsZero() {
		if gap := formatInteractionGap(now.Sub(sameRoomAt)); gap != "" {
			return "本场上次互动在" + gap + "前"
		}
	}
	return ""
}

func findPriorScopedInteraction(r cc.Request, targetActorID string, now time.Time) (sameActorAt, sameRoomAt time.Time) {
	if len(r.Scene.Recent) == 0 {
		return time.Time{}, time.Time{}
	}
	triggerIDs := make(map[string]struct{})
	cutoff := now
	if r.Opportunity != nil {
		for _, id := range r.Opportunity.EventIDs {
			if trimmed := strings.TrimSpace(id); trimmed != "" {
				triggerIDs[trimmed] = struct{}{}
			}
		}
		for _, tr := range r.Opportunity.Triggers {
			if trimmed := strings.TrimSpace(tr.EventID); trimmed != "" {
				triggerIDs[trimmed] = struct{}{}
			}
			if !tr.OccurredAt.IsZero() && tr.OccurredAt.Before(cutoff) {
				cutoff = tr.OccurredAt
			}
		}
	}
	for _, ref := range r.Scene.Recent {
		if ref.At.IsZero() || !ref.At.Before(cutoff) {
			continue
		}
		if _, isCurrent := triggerIDs[strings.TrimSpace(ref.ID)]; isCurrent {
			continue
		}
		if ref.Kind != "" && ref.Kind != event.KindMessage && ref.Kind != event.KindActionSent {
			continue
		}
		isSelf := (r.SelfID != "" && ref.ActorID == r.SelfID) || ref.Kind == event.KindActionSent
		scope := ref.Scope
		if scope == "" {
			if r.Audience.Private {
				scope = event.ScopeUserPrivate
			} else {
				scope = event.ScopeRoom
			}
		}
		ownerID := ref.ActorID
		if isSelf && scope == event.ScopeUserPrivate {
			ownerID = ref.AddresseeID
		}
		if r.Audience.Private && (ref.ThreadID != r.ThreadID || r.ThreadID == "" || r.ThreadID != r.Audience.ThreadID || ownerID != r.Audience.ActorID) {
			continue
		}
		if !event.Visible(scope, ownerID, r.Audience) {
			continue
		}
		if !r.Audience.Private {
			if scope == event.ScopeUserPrivate || scope == event.ScopeSystem {
				continue
			}
			if ref.At.After(sameRoomAt) {
				sameRoomAt = ref.At
			}
			if targetActorID != "" && (ref.ActorID == targetActorID || (isSelf && ref.AddresseeID == targetActorID)) {
				if ref.At.After(sameActorAt) {
					sameActorAt = ref.At
				}
			}
			continue
		}
		// 私聊严格隔离：仅接受与当前受众本人相关的私聊互动。
		if targetActorID != "" {
			if isSelf {
				if ref.AddresseeID != targetActorID {
					continue
				}
			} else if ref.ActorID != targetActorID {
				continue
			}
		}
		if ref.At.After(sameActorAt) {
			sameActorAt = ref.At
		}
	}
	return sameActorAt, sameRoomAt
}

func formatInteractionGap(d time.Duration) string {
	if d < time.Minute {
		return ""
	}
	if d < time.Hour {
		mins := max(1, int(d.Round(time.Minute)/time.Minute))
		return fmt.Sprintf("约 %d 分钟", mins)
	}
	if d < 48*time.Hour {
		hours := max(1, int(d.Round(time.Hour)/time.Hour))
		return fmt.Sprintf("约 %d 小时", hours)
	}
	days := max(2, int(d.Round(24*time.Hour)/(24*time.Hour)))
	return fmt.Sprintf("约 %d 天", days)
}

func appendRuntimeTimeRhythm(d *cc.SectionData, view self.RuntimePerceptionView, intervalNote string) {
	date := truncateSingleLine(view.LocalDate, 16)
	seg := truncateSingleLine(view.TimeSegment, 12)
	clock := truncateSingleLine(view.LocalTime, 8)
	idle := truncateSingleLine(intervalNote, maxRuntimeIdleNoteRunes)
	if date == "" && seg == "" && clock == "" && idle == "" {
		return
	}
	var b strings.Builder
	b.WriteString("当前时间节律：")
	if date != "" {
		b.WriteString(date)
	}
	if seg != "" {
		if date != "" {
			b.WriteByte(' ')
		}
		b.WriteString(seg)
	}
	if clock != "" {
		if date != "" || seg != "" {
			b.WriteByte(' ')
		}
		b.WriteString(clock)
	}
	if idle != "" {
		if date != "" || seg != "" || clock != "" {
			b.WriteString("｜")
		}
		b.WriteString(idle)
	}
	line := truncateSingleLine(b.String(), maxRuntimeTimeLineRunes)
	d.Lines = append(d.Lines, line)
	d.Items = append(d.Items, cc.ItemRef{Kind: "time_rhythm", ID: view.LocalDate + ":" + view.TimeSegmentKey})
	d.Text = strings.Join(d.Lines, "\n")
}
func renderTruth(t c.Truth, history []c.ExperienceEvent) cc.SectionData {
	d := cc.SectionData{Section: cc.SectionTemporal}
	date := func(at time.Time) string { return at.In(c.UTC8()).Format("2006-01-02") }
	add := func(kind, key, line string) {
		d.Lines = append(d.Lines, line)
		d.Items = append(d.Items, cc.ItemRef{Kind: kind, ID: key})
	}
	add("section", "active_truth", "[ACTIVE_TRUTH | 权威现行状态]")
	for _, v := range t.Edges {
		label := v.Tier
		if v.Status == "disputed" {
			label = "存在待核实冲突"
		}
		add("state", v.ID, fmt.Sprintf("[%s] [自 %s 起生效] %q %q", label, date(v.ValidFrom), v.SlotKey, v.SummaryText))
	}
	for _, v := range t.Commitments {
		due := "未指定"
		if !v.DueAt.IsZero() {
			due = v.DueAt.In(c.UTC8()).Format("2006-01-02 15:04 -0700")
		}
		add("commitment", v.ID, fmt.Sprintf("[活跃承诺 · %s · 到期 %s] %q", v.Debtor, due, v.ActionSummary))
	}
	add("section", "historical_episodes", "[HISTORICAL_EPISODES | 历史情景参考]")
	for _, e := range history {
		prefix := ""
		if at, ok := t.Covered[e.ID]; ok {
			prefix = "[历史背景 · 已被 " + date(at) + " 新状态覆盖] "
		}
		add("experience", e.ID, fmt.Sprintf("%s[%s] %q", prefix, date(e.OccurredAt), e.Body))
	}
	d.Text = strings.Join(d.Lines, "\n")
	return d
}
