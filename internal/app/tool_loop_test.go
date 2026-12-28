package app

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/viewer"
)

func TestDeepDMUsesMemoryToolAndWritesToolEvidence(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 17, 0, 0, 0, time.UTC)
	backend := newTestBackend(now)
	if err := backend.Shadow().EnsureOwnerPrivateTrust(ctx, event.ChannelDM, []string{"u-deep"}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Memory.Upsert(ctx, memory.Item{
		ID: "private-pref", Kind: memory.KindPreference, Scope: event.ScopeUserPrivate,
		OwnerID: "u-deep", ThreadID: "dm:tool-deep", Content: "我喜欢猫",
		Authority: memory.AuthorityFact, Importance: 0.8, Confidence: 0.9,
		Strength: 1, ValidFrom: now, Status: memory.StatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	if err := backend.Viewer.UpsertProfile(ctx, viewer.Profile{
		OwnerID: "u-deep", Scope: event.ScopeUserPrivate, ThreadID: "dm:tool-deep",
		DisplayName: "猫猫", Summary: "常客，喜欢猫", StableFacts: []string{"喜欢猫"},
		Confidence: 0.9, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	script := func(req reasoner.Request) (reasoner.Response, error) {
		switch req.Purpose {
		case "tool_react":
			switch calls.Add(1) {
			case 1:
				return reasoner.Response{Text: `{"action":"viewer_profile","args":"u-deep"}`, Model: "fake"}, nil
			case 2:
				return reasoner.Response{Text: `{"action":"memory_search","args":"猫"}`, Model: "fake"}, nil
			}
			return reasoner.Response{Text: `{"action":"final","final":"记得，你喜欢猫。"}`, Model: "fake"}, nil
		case "reflection":
			return reasoner.Response{Text: "记得，你喜欢猫。"}, nil
		default:
			return reasoner.Response{Text: "嗯。", Model: "fake"}, nil
		}
	}
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Sender: sender, Script: script, AutoApproveDM: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "deep-1", ThreadID: "dm:tool-deep", Channel: event.ChannelDM,
		ActorID: "u-deep", ActorName: "猫猫", AddresseeID: "u-deep",
		Kind: event.KindMessage, Text: "你还记得我喜欢什么吗？",
		Scope: event.ScopeUserPrivate, OccurredAt: now,
	}, "fish", "u-deep", "deep-1"))
	if err := a.Room.Wait(ctx, "dm:tool-deep"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("深度工具回复未发送：%+v", sender.Stats())
	}
	snaps, err := backend.Contexts.ListSnapshots(ctx, "dm:tool-deep", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, snapshot := range snaps {
		if len(snapshot.ToolEvidence) > 0 && strings.Contains(snapshot.Rendered, "我喜欢猫") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("ToolEvidence 未进入最终 ContextSnapshot：%+v", snaps)
	}
	metrics := a.Metrics.Snapshot()
	if metrics.LLMTokens["tool_loop"].Calls == 0 {
		t.Fatalf("工具循环 token 未记账：%+v", metrics.LLMTokens)
	}
	if metrics.Latency["tool_loop"].N == 0 {
		t.Fatalf("工具循环延迟未记录：%+v", metrics.Latency)
	}
}

func TestSimpleLiveShortReplyStaysSingleStep(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 17, 5, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Script: llm.RuleReplier(nil, "在。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "simple-live", ThreadID: "live:simple", Channel: event.ChannelLive,
		ActorID: "u-s", ActorName: "甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:simple"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	fake, ok := a.Reasoner.(*llm.Fake)
	if !ok {
		t.Fatal("demo reasoner 不是 fake")
	}
	purposes := fake.Purposes()
	if purposes["tool_react"] != 0 || purposes["reflection"] != 0 || purposes["reply"] != 1 {
		t.Fatalf("简单直播短句必须单步快回复：%+v", purposes)
	}
}

func TestToolFailureFallsBackWithOriginalReply(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 17, 10, 0, 0, time.UTC)
	backend := newTestBackend(now)
	var calls atomic.Int32
	script := func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			if calls.Add(1) == 1 {
				return reasoner.Response{Text: `{"action":"unknown_tool","args":"x"}`, Model: "fake"}, nil
			}
			return reasoner.Response{}, errors.New("模型第二步失败")
		}
		if req.Purpose == "tool_fallback" {
			return reasoner.Response{Text: "那我就按普通方式回答。"}, nil
		}
		if req.Purpose == "reflection" {
			return reasoner.Response{}, errors.New("反思失败")
		}
		return reasoner.Response{Text: "兜底回复。"}, nil
	}
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Sender: sender, Script: script, AutoApproveDM: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "tool-fail", ThreadID: "dm:tool-fail", Channel: event.ChannelDM,
		ActorID: "u-fail", ActorName: "失败测试", AddresseeID: "u-fail",
		Kind: event.KindMessage, Text: "你还记得以前的事吗？",
		Scope: event.ScopeUserPrivate, OccurredAt: now,
	}, "fish", "u-fail", "tool-fail"))
	if err := a.Room.Wait(ctx, "dm:tool-fail"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("工具失败后仍应降级发送：%+v", sender.Stats())
	}
	lister := a.Stores.Actions.(action.Lister)
	acts, err := lister.ListActions(ctx, action.StatusAcked, 10)
	if err != nil || len(acts) != 1 {
		t.Fatalf("降级回复未入账：%+v %v", acts, err)
	}
	if acts[0].Text != "那我就按普通方式回答。" {
		t.Fatalf("工具失败降级正文不符：%q", acts[0].Text)
	}
}

func TestReflectionFailureKeepsDraftAndRecordsLatency(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 17, 20, 0, 0, time.UTC)
	backend := newTestBackend(now)
	script := func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "reflection" {
			return reasoner.Response{}, errors.New("reflection unavailable")
		}
		return reasoner.Response{Text: "这是原稿，不能被失败反思覆盖。"}, nil
	}
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Sender: sender, Script: script, AutoApproveComment: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "reflect-1", ThreadID: "comment:reflect", Channel: event.ChannelComment,
		ActorID: "u-r", ActorName: "反思", AddresseeID: "fish",
		Kind: event.KindMessage, Text: "今天能多聊一会儿吗？",
		Scope: event.ScopePublic, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "comment:reflect"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	lister := a.Stores.Actions.(action.Lister)
	acts, err := lister.ListActions(ctx, action.StatusAcked, 10)
	if err != nil || len(acts) != 1 || acts[0].Text != "这是原稿，不能被失败反思覆盖。" {
		t.Fatalf("反思失败必须保留原稿：%+v %v", acts, err)
	}
	if a.Metrics.Snapshot().Latency["reflection"].N == 0 {
		t.Fatal("反思延迟未记录")
	}
}

func TestWorkerPanicIsIsolated(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 17, 30, 0, 0, time.UTC)
	backend := newTestBackend(now)
	var calls atomic.Int32
	script := func(reasoner.Request) (reasoner.Response, error) {
		if calls.Add(1) == 1 {
			panic("boom")
		}
		return reasoner.Response{Text: "后面的消息正常。"}, nil
	}
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Sender: sender, Script: script, Workers: 1, Queue: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "panic-1", ThreadID: "live:panic", Channel: event.ChannelLive,
		ActorID: "u-panic", ActorName: "炸", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:panic"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	ingest(t, ctx, a, event.Event{
		ID: "panic-2", ThreadID: "live:panic-ok", Channel: event.ChannelLive,
		ActorID: "u-ok", ActorName: "正常", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼你好", Salience: 1, OccurredAt: now.Add(time.Second),
	})
	if err := a.Room.Wait(ctx, "live:panic-ok"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("panic 后 worker 应继续处理后续任务：%+v", sender.Stats())
	}
}

func TestWatchObservationEntersPerceptionContext(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 18, 0, 0, 0, time.UTC)
	backend := newTestBackend(now)
	watch := &fakeWatchSource{observation: perception.Observation{
		ID: "watch-1", Source: "fake-watch", Modality: perception.ModalityVideo,
		ThreadID: "live:watch-context", StreamID: "live:watch-context",
		Start: now, End: now, Summary: "画面里有一只猫", Confidence: 0.8,
		Salience: 0.8, Scope: event.ScopeRoom,
	}}
	var calls atomic.Int32
	script := func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			if calls.Add(1) == 1 {
				return reasoner.Response{Text: `{"action":"watch_stream","args":"live:watch-context"}`}, nil
			}
			return reasoner.Response{Text: `{"action":"final","final":"我看到画面里有猫。"}`}, nil
		}
		return reasoner.Response{Text: "我看到画面里有猫。"}, nil
	}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Script: script, WatchSource: watch,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "watch-q", ThreadID: "live:watch-context", Channel: event.ChannelLive,
		ActorID: "u-w", ActorName: "观看", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "看看直播里有什么", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:watch-context"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	snaps, err := backend.Contexts.ListSnapshots(ctx, "live:watch-context", 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, snapshot := range snaps {
		if len(snapshot.Perception) > 0 && strings.Contains(snapshot.Rendered, "画面里有一只猫") {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("感知观察未进入 ContextSnapshot：%+v", snaps)
	}
}

func TestWatchFailureDoesNotBlockTextReply(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 18, 10, 0, 0, time.UTC)
	backend := newTestBackend(now)
	watch := &fakeWatchSource{err: errors.New("vision/asr unavailable")}
	var calls atomic.Int32
	script := func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			if calls.Add(1) == 1 {
				return reasoner.Response{Text: `{"action":"watch_stream","args":"live:watch-fail"}`}, nil
			}
			return reasoner.Response{Text: `{"action":"final","final":"看不了画面，但我在听你说话。"}`}, nil
		}
		return reasoner.Response{Text: "看不了画面，但我在听你说话。"}, nil
	}
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Sender: sender, Script: script, WatchSource: watch,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "watch-fail", ThreadID: "live:watch-fail", Channel: event.ChannelLive,
		ActorID: "u-w", ActorName: "观看", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "看看直播里有什么", Salience: 1, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "live:watch-fail"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("视觉/ASR 失败不应阻塞文本回复：%+v", sender.Stats())
	}
}

type fakeWatchSource struct {
	observation perception.Observation
	err         error
}

func (f *fakeWatchSource) Observe(context.Context, string) (perception.Observation, error) {
	if f.err != nil {
		return perception.Observation{}, f.err
	}
	return f.observation, nil
}
