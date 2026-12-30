package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/attention"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/toolruntime"
	"go.uber.org/zap"
)

func TestS4ASide(t *testing.T) {
	for _, size := range []int{2, 500} {
		var head []c.RecentTurn
		for i := 1; i <= 60; i++ {
			head = append(head, c.RecentTurn{Seq: int64(i), Text: fmt.Sprintf("记得%d\n  %s", i, strings.Repeat("字", size))})
		}
		_, side, foldErr := (&Pool{}).fold(t.Context(), "", head, nil)
		if foldErr != nil {
			t.Fatal(foldErr)
		}
		b, err := json.Marshal(side)
		if err != nil || len(side) == 0 || len(side) > 16 || c.EstimateTokens(string(b)) > 1000 || side[len(side)-1].SourceSeq != 60 {
			t.Errorf("条数 %d，预算 %d", len(side), c.EstimateTokens(string(b)))
		}
		for _, x := range side {
			if len([]rune(x.Content)) > 160 || strings.Contains(x.Content, "\n") {
				t.Error("约束未裁剪")
				break
			}
		}
	}
}

func TestS4ACompaction(t *testing.T) {
	for _, failure := range []error{nil, &reasoner.Error{Code: "http_402"}, context.DeadlineExceeded, &reasoner.Error{Code: "http_503"}} {
		ctx := t.Context()
		b := inmem.New()
		p := Pool{deps: Deps{Now: time.Now, Logger: zap.NewNop(), Metrics: obs.NewMetrics(16), Events: b.EventLog, Temporal: b.Shadow(), Compactions: inmem.NewRuntimeStore(b.Shadow()), CompactionTailTurns: 14, CompactionSoftWatermark: 28000, MaxPromptTokens: 32000, SummaryModel: foldModel{err: failure}}, compactor: &compactor{jobs: make(chan compactJob, 1)}}
		r := c.Request{ThreadID: "qq:group:test", Audience: event.Audience{ThreadID: "qq:group:test", Channel: event.ChannelQQ, ActorID: "peer"}, SelfID: "fish"}
		r.Scene = scene.New(scene.Thread{ID: r.ThreadID, Channel: event.ChannelQQ})
		u, k, err := toolruntime.RuntimeAudience(ctx, p.deps.Temporal, r)
		if err != nil {
			t.Fatal(err)
		}
		prev := c.CompactionSnapshot{RuntimeKey: k, ID: "old", StartSeq: 1, EndSeq: 1, ThrashCount: 1, CreatedAt: time.Now(), SummaryText: "旧", CompactedTokenCount: 28000, TailKeepTurns: 14}
		if err := p.deps.Compactions.SaveCompaction(ctx, u, prev); err != nil {
			t.Fatal(err)
		}
		n := 27
		if failure != nil {
			n = 81
		}
		for range n {
			a, err := b.EventLog.Append(ctx, event.Event{Channel: event.ChannelQQ, ThreadID: r.ThreadID, ActorID: "peer", Kind: event.KindMessage, Scope: event.ScopeRoom, Text: "短句", OccurredAt: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			r.EventSeq = a.Event.Seq
			r.Scene = scene.Apply(r.Scene, a.Event, "fish")
			p.prepareHistory(ctx, &r)
			if failure == nil && r.EventSeq >= 19 {
				p.scheduleCompaction(r, c.Snapshot{})
			}
		}
		if len(p.compactor.jobs) != 0 {
			t.Error("短增量误调度")
		}
		err = p.compact(ctx, compactJob{req: r})
		p.prepareHistory(ctx, &r)
		if !errors.Is(err, failure) || r.Compaction.ID != prev.ID || r.Compaction.ThrashCount != 1 {
			t.Errorf("失败或短增量推进快照：%v %v %d", failure, err, r.Compaction.ThrashCount)
		}
	}
}

type s4aModel struct {
	calls   []string
	failure error
}

func (m *s4aModel) GenerateTools(context.Context, reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	m.calls = append(m.calls, "native")
	if m.failure != nil {
		return reasoner.ToolResponse{}, m.failure
	}
	return reasoner.ToolResponse{}, errors.New("不支持原生协议")
}
func (m *s4aModel) Generate(_ context.Context, r reasoner.Request) (reasoner.Response, error) {
	m.calls = append(m.calls, r.Purpose)
	if m.failure != nil {
		return reasoner.Response{}, m.failure
	}
	if r.Purpose == "tool_react" {
		return reasoner.Response{Text: `{"action":"lookup","args":"test"}`}, nil
	}
	return reasoner.Response{Text: "一分钟后本鱼叫你买水果，这回真设上了"}, nil
}

func TestS4AJSONBilling(t *testing.T) {
	m := &s4aModel{failure: &reasoner.Error{Code: "http_402"}}
	reg, err := toolruntime.NewRegistry(toolruntime.Tool{Name: "lookup", Risk: "read", Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
		t.Fatal("不应执行")
		return toolruntime.Output{}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	loop, err := toolruntime.New(struct{ reasoner.Reasoner }{m}, reg, 2, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	result := loop.Run(t.Context(), toolruntime.Request{Tier: toolruntime.TierStrong})
	if len(m.calls) != 1 || !errors.Is(result.LastErr, m.failure) {
		t.Fatal(m.calls, result.LastErr)
	}
}

func TestS4AStrong(t *testing.T) {
	for _, status := range []int{401, 402, 403, 0} {
		m := &s4aModel{}
		if status != 0 {
			m.failure = fmt.Errorf("上游: %w", &reasoner.Error{Code: fmt.Sprintf("http_%d", status)})
		}
		reg, err := toolruntime.NewRegistry(toolruntime.Tool{Name: "lookup", Risk: "read", Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			return toolruntime.Output{Summary: "查到", SourceID: "read", Verified: true}, nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		loop, err := toolruntime.New(m, reg, 2, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		compiler, err := c.NewCompiler([]c.Provider{&visionFixture{}}, nil, 4000, nil)
		if err != nil {
			t.Fatal(err)
		}
		db := inmem.New()
		p := Pool{deps: Deps{Now: time.Now, SelfID: "self", Metrics: obs.NewMetrics(16), Logger: zap.NewNop(), Attention: db.Attention, Contexts: db.Contexts, Compiler: compiler, Reasoner: m, StrongToolLoop: loop, MaxDeepRunes: 500, MaxReplyTokens: 300}}
		j := job{opportunity: attention.Opportunity{ID: "opp", Channel: event.ChannelQQ, ThreadID: "qq:bot:private:a", AddresseeID: "a"}}
		j.scene.ThreadID, j.scene.Channel, j.scene.Kind = j.opportunity.ThreadID, event.ChannelQQ, scene.KindDM
		var notified []int
		p.deps.OnBillingError = func(code int, err error) {
			if !errors.Is(err, m.failure) {
				t.Error(err)
			}
			notified = append(notified, code)
		}
		draft, ok := p.runTurn(t.Context(), j, time.Now(), nil)
		if status != 0 {
			if len(notified) != 1 || notified[0] != status || ok || len(m.calls) != 1 {
				t.Error(status, m.calls)
			}
		} else if !ok || len(m.calls) != 4 || m.calls[3] != "tool_fallback" || !strings.Contains(draft.text, "没有确认创建提醒") {
			t.Error(m.calls, draft.text)
		}
	}
}
