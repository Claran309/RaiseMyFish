package silence

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	s "RaiseMyFish/internal/core/silence"
)

type recorder []s.Decision

func (a *recorder) Record(d s.Decision) bool { *a = append(*a, d); return true }

type model struct {
	responses []string
	calls     []reasoner.Request
}

func (m *model) Generate(_ context.Context, r reasoner.Request) (reasoner.Response, error) {
	m.calls = append(m.calls, r)
	return reasoner.Response{Text: m.responses[min(len(m.calls)-1, len(m.responses)-1)]}, nil
}

const speak = `{"action":"SPEAK","proposition":"今晚适合看流星","utility_score":0.91}`

func fixture(t *testing.T) (*Gate, event.Delivery, *model, *model, *recorder) {
	t.Helper()
	fast := &model{responses: []string{speak}}
	strong := &model{responses: []string{"今晚抬头看看，说不定能撞见流星！"}}
	a := new(recorder)
	g, err := New(Options{Fast: fast, Strong: strong, Store: inmem.NewCooldowns(), Audit: a, Read: func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 1, PeerSeq: 1, System: "静态人格\n渠道约定", Context: "山间聊天"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	g.now = func() time.Time { return now }
	return g, event.Delivery{Owner: "海盐泡芙", Event: event.Event{ID: "evt-fish", ThreadID: "星河夜航", Channel: event.ChannelLive, Scope: event.ScopeRoom, Text: "夜空真美", ReceivedAt: now.Add(-time.Minute)}}, fast, strong, a
}

func TestShadowBudgetAndPrivateCost(t *testing.T) {
	g, d, f, m, a := fixture(t)
	ctx := t.Context()
	out, err := g.Evaluate(ctx, d)
	if err != nil || out.Action != "speak" || !out.Shadow || len(*a) != 3 || !(*a)[2].Shadow || !strings.Contains(m.calls[0].User, "今晚适合看流星") || m.calls[0].System != "静态人格\n渠道约定" || m.calls[0].System != f.calls[0].System {
		t.Fatal(out, err, *a)
	}
	out, err = g.Evaluate(ctx, d)
	if err != nil || out.Reason != "min_gap" || len(f.calls) != 1 {
		t.Fatal(out, err)
	}
	next := g.now().Add(time.Minute)
	g.now = func() time.Time { return next }
	out, err = g.Evaluate(ctx, d)
	if err != nil || out.Reason != "duplicate_echo" {
		t.Fatal(out, err)
	}
	d.Event.Scope = event.ScopeUserPrivate
	d.Event.Text = "我有点想家了"
	out, err = g.Evaluate(ctx, d)
	if err != nil || out.Action != "speak" || len(f.calls) != 2 {
		t.Fatal(out, err)
	}
	d.Event.Text = "我先忙了"
	out, err = g.Evaluate(ctx, d)
	if err != nil || out.Reason != "natural_closure" {
		t.Fatal(out, err)
	}
}

func TestPeerAndDrift(t *testing.T) {
	g, d, f, m, a := fixture(t)
	d.Event.Text = "今晚下雨吗？"
	seq := int64(0)
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		seq++
		return Snapshot{Seq: seq, PeerResolved: seq == 1}, nil
	}
	out, err := g.Evaluate(t.Context(), d)
	if err != nil || out.Reason != "peer_resolved" || len(f.calls)+len(m.calls) != 0 {
		t.Fatal(out, err)
	}
	out, err = g.Evaluate(t.Context(), d)
	if err != nil || out.Reason != "stale_context" || (*a)[len(*a)-1].Stage != "optimistic_drop" {
		t.Fatal(out, err)
	}
}

type queue struct {
	event.Queue
	d  event.Delivery
	at time.Time
}

func (q *queue) Claim(context.Context) (event.Delivery, error) { return q.d, nil }

func (q *queue) Finish(_ context.Context, d event.Delivery, at time.Time) error {
	q.d.Reconsider = true
	q.at = at
	return nil
}

func TestReconsiderReadsAgain(t *testing.T) {
	g, d, f, m, _ := fixture(t)
	f.responses = []string{`{"action":"RECONSIDER","utility_score":0.4}`, speak}
	q := &queue{d: d}
	submit := func(context.Context, event.Delivery, Result) error { t.Fatal("影子不提案"); return nil }
	if err := g.step(t.Context(), q, submit); err != nil || q.at.Sub(g.now()) != 30*time.Second || len(m.calls) != 0 {
		t.Fatal(err)
	}
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 5, Context: "星星出来了"}, nil
	}
	if err := g.step(t.Context(), q, submit); err != nil || !strings.Contains(f.calls[1].User, "星星出来了") || len(m.calls) != 1 || !q.at.IsZero() {
		t.Fatal(err)
	}
}

func TestGateRestartAndCAPA(t *testing.T) {
	g, d, f, m, _ := fixture(t)
	f.responses = []string{`{"action":"SPEAK","utility_score":1,"proposition":"嗯嗯，哈哈"}`}
	out, err := g.Evaluate(t.Context(), d)
	if err != nil || out.Reason != "low_utility" || len(m.calls) != 0 {
		t.Fatal(out, err)
	}
	if err := g.Feedback(t.Context(), s.Room{Channel: d.Event.Channel, Thread: d.Event.ThreadID}, true); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(g.opts)
	if err != nil {
		t.Fatal(err)
	}
	out, err = restarted.Evaluate(t.Context(), d)
	if err != nil || out.Reason != "cooldown" || len(f.calls) != 1 {
		t.Fatal(out, err)
	}
}

func TestActiveSystemUsesOnlyProjection(t *testing.T) {
	g, d, f, m, _ := fixture(t)
	g.opts.Active = true
	d.Event.Domain, d.Event.Scope, d.Event.Kind, d.Event.Severity = event.System, event.ScopeSystem, event.KindRouteDegraded, 2
	d.Event.Text = "Strong→Fast"
	d.Event.RawPayload = []byte("SQL 内部成本 USD")
	m.responses = []string{"Strong→Fast"}
	q := &queue{d: d}
	calls := 0
	err := g.step(t.Context(), q, func(_ context.Context, _ event.Delivery, out Result) error {
		calls++
		if out.Text != "当前服务有些不稳定" || out.Shadow {
			t.Fatal(out)
		}
		return nil
	})
	if err != nil || calls != 1 || strings.Contains(f.calls[0].User, "Strong→Fast") {
		t.Fatal(calls, err)
	}
}
