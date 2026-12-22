package contextproviders

import (
	"context"
	"fmt"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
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
	if p.perception != nil {
		view := p.perception.RuntimeView(ctx, self.RuntimePerceptionQuery{
			Now:              r.Now,
			Channel:          r.Audience.Channel,
			ThreadID:         r.ThreadID,
			AllowOwnerSystem: r.CanReadInternalPresence(),
		})
		appendRuntimeTimeRhythm(&d, view)
	}
	return d, nil
}

func appendRuntimeTimeRhythm(d *cc.SectionData, view self.RuntimePerceptionView) {
	var rhythmLines []string
	if view.LocalDate != "" || view.TimeSegment != "" {
		line := "当前时间节律："
		if view.LocalDate != "" {
			line += view.LocalDate
		}
		if view.TimeSegment != "" {
			if view.LocalDate != "" {
				line += " "
			}
			line += view.TimeSegment
		}
		rhythmLines = append(rhythmLines, line)
	}
	if note := strings.TrimSpace(view.ThreadIdleNote); note != "" {
		rhythmLines = append(rhythmLines, "当前会话静默提示："+note+"（仅作背景参考，不主动打扰）")
	}
	if len(rhythmLines) == 0 {
		return
	}
	d.Lines = append(d.Lines, "[RUNTIME_TIME | 运行时时间节律]")
	d.Items = append(d.Items, cc.ItemRef{Kind: "section", ID: "runtime_time"})
	d.Lines = append(d.Lines, rhythmLines...)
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
