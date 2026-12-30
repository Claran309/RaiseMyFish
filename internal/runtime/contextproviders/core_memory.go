package contextproviders

import (
	"context"
	"fmt"
	"html"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type CoreMemorySource interface {
	c.IdentityReader
	ListCoreMemory(context.Context, person.Audience, int) ([]memory.CoreMemoryIndex, error)
	QueryExperiences(context.Context, c.ExperienceQuery) ([]c.ExperienceEvent, error)
}
type CoreMemoryIndexProvider struct{ Source CoreMemorySource }

func (CoreMemoryIndexProvider) Section() cc.Section { return cc.SectionMemory }

// Provide 不调用模型或向量服务。只读当前有效版本和最近半小时的可见公开互动。
func (p CoreMemoryIndexProvider) Provide(ctx context.Context, r cc.Request) (cc.SectionData, error) {
	d := cc.SectionData{Section: cc.SectionMemory}
	mode, ok := p.Source.(interface{ SharedAll() bool })
	shared := ok && mode.SharedAll() && r.Audience.Private && r.Audience.Channel == event.ChannelQQ
	if p.Source == nil || r.Audience.Private && !r.PrivateMemoryAuthorized && !shared {
		return d, nil
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	u, err := toolruntime.TemporalAudience(ctx, p.Source, r)
	if err != nil {
		return d, err
	}
	if !u.Channel.Valid() || u.ThreadID == "" {
		return d, nil
	}
	private := u.PrivateSession() && u.AllowPrivateChannel && u.PersonID != ""
	shared = shared && u.PrivateSession() && u.PersonID != ""
	if !r.PrivateMemoryAuthorized {
		u.AllowPrivateChannel = false
		private = false
	}
	if r.Audience.Private && !private && !shared {
		return d, nil
	}
	rows, err := p.Source.ListCoreMemory(ctx, u, 8)
	if err != nil {
		return d, err
	}
	push := func(kind, key, label, text string, budget int) {
		v, cut := truncateToTokenBudget(strings.Join(strings.Fields(text), " "), budget)
		line := label + html.EscapeString(v)
		if cc.EstimateTokens(d.Text+"\n"+line) >= 500 {
			d.Truncated = true
			return
		}
		d.Truncated = d.Truncated || cut
		d.Items = append(d.Items, cc.ItemRef{Kind: kind, ID: key})
		d.Lines = append(d.Lines, line)
		d.Text = strings.Join(d.Lines, "\n")
	}
	for _, v := range rows {
		if cc.EstimateTokens(d.Text) >= 280 {
			d.Truncated = true
			break
		}
		push("core_memory", v.ID, "[核心记忆，仅供参考] ", v.Summary, 50)
	}
	if !private && !shared {
		return d, nil
	}
	now := r.Now
	if now.IsZero() {
		now = time.Now()
	}
	since := now.Add(-30 * time.Minute)
	q := c.ExperienceQuery{Audience: u, PersonID: u.PersonID, Since: since, Until: now, PublicInteractionsOnly: true, Limit: 3}
	if shared {
		q.PersonID = ""
	}
	events, err := p.Source.QueryExperiences(ctx, q)
	if err != nil {
		return cc.SectionData{}, err
	}
	for _, e := range events {
		if !shared && e.PersonID != u.PersonID || e.Scope != event.ScopeRoom && e.Scope != event.ScopePublic || e.OccurredAt.Before(since) || e.OccurredAt.After(now) {
			continue
		}
		label := fmt.Sprintf("[跨场景互动 · %s · %d 分钟前，仅作背景] ", e.Original.Channel, int(now.Sub(e.OccurredAt).Minutes()))
		push("public_interaction", e.ID, label, e.Body, 36)
	}
	return d, nil
}
