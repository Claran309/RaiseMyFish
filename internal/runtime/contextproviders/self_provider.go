package contextproviders

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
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
	gap := p.latestGap(ctx, now, allowInternal)
	card := corecontext.SelfCard{
		Name: p.dep.SelfID, State: state, Presence: presence,
		Gap: gap, Narrative: narrative.Text, RecentActions: append([]scene.SelfAction(nil), req.Scene.RecentActions...),
		Commitments: commitments,
	}
	lines := []string{
		fmt.Sprintf("在线状态：%s", onlineText(presence)),
		fmt.Sprintf("状态：精力%.2f 心情%.2f 社交电量%.2f 压力%.2f", state.Energy, state.Mood, state.SocialBattery, state.Stress),
	}
	if guidance := state.ReplyGuidance(); guidance != "" {
		lines = append(lines, "表达建议："+guidance)
	}
	if narrative.Text != "" {
		lines = append(lines, "最近自述："+narrative.Text)
	}
	if gap != nil {
		line := fmt.Sprintf("最近离线：约%d小时", int(gap.Duration.Hours()))
		if gap.PublicText != "" {
			line += "，公开原因：" + gap.PublicText
		} else {
			line += "，公开原因未记录"
		}
		if gap.InternalText != "" {
			line += "，内部原因：" + gap.InternalText
		}
		lines = append(lines, line)
	}
	if len(card.RecentActions) > 0 {
		actions := make([]string, 0, 3)
		for i := len(card.RecentActions) - 1; i >= 0 && len(actions) < 3; i-- {
			if strings.TrimSpace(card.RecentActions[i].Text) != "" {
				actions = append(actions, truncateRunes(card.RecentActions[i].Text, 80))
			}
		}
		if len(actions) > 0 {
			lines = append(lines, "最近已确认动作："+strings.Join(actions, "；"))
		}
	}
	if len(commitments) > 0 {
		lines = append(lines, fmt.Sprintf("未结清承诺：%d 条", len(commitments)))
	}
	items := []corecontext.ItemRef{{Kind: "self_state", ID: state.ID}}
	if presence.ID != 0 {
		items = append(items, corecontext.ItemRef{Kind: "presence", ID: fmt.Sprint(presence.ID)})
	}
	if narrative.ID != "" {
		items = append(items, corecontext.ItemRef{Kind: "narrative", ID: narrative.ID})
	}
	if p.dep.SelfPerception != nil {
		view := p.dep.SelfPerception.RuntimeView(ctx, self.RuntimePerceptionQuery{
			Now:              now,
			Channel:          req.Audience.Channel,
			ThreadID:         req.ThreadID,
			AllowOwnerSystem: allowInternal,
		})
		if len(view.RecentSelf) > 0 {
			notes := make([]string, 0, len(view.RecentSelf))
			for _, note := range view.RecentSelf {
				if summary := truncateRunes(note.Summary, 64); summary != "" {
					notes = append(notes, summary)
					items = append(items, corecontext.ItemRef{Kind: "self_perception", ID: note.EventID})
				}
			}
			if len(notes) > 0 {
				lines = append(lines, "近期自身感知："+strings.Join(notes, "；"))
			}
		}
	}
	return corecontext.SectionData{
		Section: corecontext.SectionSelf, Text: strings.Join(lines, "\n"), Payload: card, Items: items,
	}, nil
}

func (p selfProvider) latestGap(ctx context.Context, now time.Time, allowInternal bool) *self.Gap {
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

func onlineText(p self.PresenceInterval) string {
	if p.ID == 0 {
		return "无在场记录"
	}
	if p.Online && p.EndedAt == nil {
		return "在线"
	}
	if p.EndedAt != nil {
		return "离线，结束于 " + p.EndedAt.Format("2006-01-02 15:04")
	}
	return "离线"
}
