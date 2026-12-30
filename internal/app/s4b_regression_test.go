package app

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/obs"
)

func TestS4BColdIdle(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	backend := inmem.New()
	a, err := NewDemo(ctx, DemoOptions{SelfID: "1001", SelfName: "测试", Backend: backend, Now: func() time.Time { return now }, SelfPerception: &configv2.SelfPerception{Enabled: true}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()
	for i := range 60 {
		ev := platformDMForRecovery(now.Add(-80*time.Hour), "old", strconv.Itoa(3000+i), event.DMCollectModeBackfill)
		if i%2 == 0 {
			p, _ := event.ParseDMProvenance(ev)
			p.RemoteReplied = "true"
			p.RemoteOutboundID = "fixture"
			ev = event.AttachDMProvenance(ev, p)
		}
		res, err := a.Ingest(ctx, ev)
		if err != nil || !res.Inserted || !event.HasTag(res.Event.Tags, event.TagDMHistoryOnly) {
			t.Fatalf("历史入库异常 %v", err)
		}
		if i%2 == 0 && !event.HasTag(res.Event.Tags, "phone_manual_replied") {
			t.Fatal("人工已回复标记丢失")
		}
	}
	check := func(n int) {
		t.Helper()
		if err := a.SelfPerception.Idle.Check(ctx); err != nil {
			t.Fatal(err)
		}
		rows, err := backend.EventLog.List(ctx, event.Query{Kinds: []event.Kind{event.KindEnvChannelIdleMilestone}})
		if err != nil || len(rows) != n {
			t.Fatalf("静默事件 got=%d want=%d err=%v", len(rows), n, err)
		}
	}
	check(0)
	res, err := a.Ingest(ctx, eligibleDMEvent("new", "1001", "3000", "new", "你好", now, now))
	if err != nil || !res.Inserted || event.HasTag(res.Event.Tags, event.TagDMHistoryOnly) {
		t.Fatalf("新消息入库异常 %v", err)
	}
	check(0)
	now = now.Add(6 * time.Hour)
	check(1)
}

func TestS4BGateUsage(t *testing.T) {
	t.Run("内存", func(t *testing.T) { checkGateUsage(t, inmem.New().Usage) })
	t.Run("PG17", func(t *testing.T) { _, db, _ := shadowDB(t); checkGateUsage(t, db.Usage) })
}

type failedGateModel struct{}

func (failedGateModel) Generate(context.Context, reasoner.Request) (reasoner.Response, error) {
	return reasoner.Response{RequestID: "gate-request"}, errors.New("模拟失败")
}

func checkGateUsage(t *testing.T, store obs.UsageStore) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	metrics := obs.NewMetrics(10)
	a, err := NewDemo(ctx, DemoOptions{SelfID: "fish-self", SelfName: "魔鱼", Metrics: metrics, SilenceGate: &configv2.SilenceGate{Enabled: true, ShadowMode: true}, Script: func(reasoner.Request) (reasoner.Response, error) {
		return reasoner.Response{RequestID: "gate-request", PromptTokens: 12, CompletionTokens: 3, Text: `{"action":"SILENT","silence_reason":"casual_chat","utility_score":0.1}`}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = a.Close(context.WithoutCancel(ctx)) }()
	a.Usage.Store = store
	a.StrongReasoner = failedGateModel{}
	a.Config.LLM.StrongBaseURL = "https://strong.example.invalid/v1"
	if err := a.startSilenceGate(ctx); err != nil {
		t.Fatal(err)
	}
	for i, target := range []string{"", "fish-self"} {
		key := "fixture-" + strconv.Itoa(i)
		if _, err := a.Ingest(ctx, event.Event{ID: key, Channel: event.ChannelLive, ThreadID: "live:" + key, ActorID: "viewer", AddresseeID: target, Scope: event.ScopeRoom, Kind: event.KindMessage, Text: "今天的晚霞好漂亮", OccurredAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) && len(a.SilenceAuditRecords()) < 4 {
		time.Sleep(20 * time.Millisecond)
	}
	for _, purpose := range []string{"gate_fast", "gate_strong"} {
		rows, err := store.ListUsage(ctx, obs.UsageQuery{Purpose: purpose})
		if err != nil || len(rows) != 1 || rows[0].OK != (purpose == "gate_fast") || metrics.Snapshot().LLMTokens[purpose].Calls != 1 {
			t.Errorf("%s 记账异常 rows=%d err=%v", purpose, len(rows), err)
			continue
		}
		if purpose == "gate_fast" && (!rows[0].UsageKnown || metrics.Snapshot().LLMTokens[purpose].Prompt != 12) {
			t.Error("快速门控用量丢失")
		}
		if purpose == "gate_strong" && (rows[0].ErrorCode == "" || rows[0].DedupeKey != "req:"+obs.ProviderScopeFromEndpoint("llm", a.Config.LLM.StrongBaseURL)+":gate-request") {
			t.Error("强模型失败原因或供应商归属异常")
		}
	}
}
