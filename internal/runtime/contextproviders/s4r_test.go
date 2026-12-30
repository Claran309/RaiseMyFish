package contextproviders

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
)

type restartReader struct{ at time.Time }

func (r restartReader) RuntimeView(context.Context, self.RuntimePerceptionQuery) self.RuntimePerceptionView {
	return self.RuntimePerceptionView{RecentSelf: []self.RuntimeSelfNote{{Kind: event.KindSystemRestartRecovered, Summary: "重启恢复", ObservedAt: r.at}}}
}
func TestS4RFresh(t *testing.T) {
	start := time.Now().UTC().Add(-10 * time.Minute)
	b := inmem.New()
	if _, err := b.Self.RecordGap(t.Context(), self.PresenceInterval{StartedAt: start.Add(-time.Minute), EndedAt: &start, LastSeenAt: start, Source: "test", PublicText: "刚刚短暂离线重连"}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Self.OpenPresence(t.Context(), self.PresenceInterval{Online: true, StartedAt: start, LastSeenAt: start, Source: "test"}); err != nil {
		t.Fatal(err)
	}
	p := selfProvider{dep: Deps{Self: b.Self, SelfPerception: restartReader{start}}}
	for _, tc := range []struct {
		minutes time.Duration
		actions int
		fresh   bool
	}{{1, 0, true}, {5, 0, false}, {10, 0, false}, {1, 1, false}} {
		d, err := p.Provide(t.Context(), c.Request{Now: start.Add(tc.minutes * time.Minute), Scene: scene.Scene{RecentActions: make([]scene.SelfAction, tc.actions)}})
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []string{"切勿说一直在线", "短暂离线重连", "重启恢复"} {
			if strings.Contains(d.Text, s) != tc.fresh {
				t.Error(tc, s, d.Text)
			}
		}
	}
}

func TestS4RQuoteProjection(t *testing.T) {
	e := event.Event{ID: "qq:42:7", ThreadID: "qq:group:3", Payload: []byte(`{"reply_to_name":"甲","reply_summary":"第一行\n第二行","reply_images":["https://example.test/a"]}`)}
	ctx := WithQQReply(t.Context(), e)
	req := c.Request{ThreadID: e.ThreadID, Opportunity: &c.Opportunity{Triggers: []c.Trigger{{EventID: e.ID, ActorID: "b", Text: "看看"}}}}
	d, err := (triggerProvider{}).Provide(ctx, req)
	if err != nil || !strings.Contains(d.Text, "甲：第一行 第二行") || strings.Contains(d.Text, "example.test") || req.Opportunity.Triggers[0].Text != "看看" {
		t.Error(d.Text, err)
	}
	req.ThreadID = "qq:group:4"
	d, err = (triggerProvider{}).Provide(ctx, req)
	if err != nil || strings.Contains(d.Text, "第一行") {
		t.Error(d.Text, err)
	}
}
