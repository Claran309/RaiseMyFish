package app

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/jobs"
)

type shadowFailureFixture struct {
	stubExperienceRetriever
	memory.ShadowEmbeddingStore
}

func (shadowFailureFixture) ShadowEmbeddingText(context.Context, memory.ShadowEmbeddingRef) (string, error) {
	return "合成记忆", nil
}

func TestShadowEmbeddingFailureCount(t *testing.T) {
	failure := errors.New("暂不可用")
	a := &App{Metrics: obs.NewMetrics(8), Embedder: &fakeEmbedder{err: failure}, Stores: Stores{Experiences: shadowFailureFixture{}}}
	err := a.handleShadowEmbeddingJob(t.Context(), jobs.Job{Payload: []byte(`{"id":"fixture"}`)})
	if !errors.Is(err, failure) || a.Metrics.Snapshot().VectorFailures != 1 {
		t.Fatalf("错误 %v，向量失败计数 %d", err, a.Metrics.Snapshot().VectorFailures)
	}
}

type fakeEmbedder struct {
	mu    sync.Mutex
	model string
	err   error
	calls int
}

func (f *fakeEmbedder) Embed(_ context.Context, inputs []string) ([][]float32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls += len(inputs)
	if f.err != nil {
		return nil, f.err
	}
	out := make([][]float32, 0, len(inputs))
	for range inputs {
		vector := make([]float32, 1024)
		vector[0] = 0.5
		out = append(out, vector)
	}
	return out, nil
}

func (f *fakeEmbedder) Model() string {
	if f.model == "" {
		return "fake-embedding"
	}
	return f.model
}

func TestEmbeddingJobSuccessAndFailureRetryDead(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		ctx := context.Background()
		now := time.Date(2026, 11, 26, 8, 0, 0, 0, time.UTC)
		backend := newTestBackend(now)
		embedder := &fakeEmbedder{}
		a, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
			Backend: backend, Embedder: embedder, Script: llm.RuleReplier(nil, "嗯。"),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(ctx)
		ingest(t, ctx, a, event.Event{
			ID: "embed-1", ThreadID: "room-embed", Channel: event.ChannelLive, ActorID: "u-a",
			ActorName: "甲", Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now,
		})
		if err := a.Room.Wait(ctx, "room-embed"); err != nil {
			t.Fatal(err)
		}
		if err := a.enqueuePendingEmbeddings(ctx, 10); err != nil {
			t.Fatal(err)
		}
		if n, err := a.Jobs.Step(ctx, 10); err != nil || n != 1 {
			t.Fatalf("embedding job 执行失败：n=%d err=%v", n, err)
		}
		item, err := a.Stores.Memory.Get(ctx, "fact-alias-embed-1")
		if err != nil {
			t.Fatal(err)
		}
		if item.EmbeddingModel != embedder.Model() || len(item.Embedding) != 1024 {
			t.Fatalf("记忆向量未写入：model=%s len=%d", item.EmbeddingModel, len(item.Embedding))
		}
	})

	t.Run("retry-dead", func(t *testing.T) {
		ctx := context.Background()
		now := time.Date(2026, 11, 26, 8, 10, 0, 0, time.UTC)
		clockNow := now
		backend := newTestBackend(now)
		backend.DB.SetNow(func() time.Time { return clockNow })
		a, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return clockNow },
			Backend: backend, Embedder: &fakeEmbedder{err: errors.New("向量服务不可用")},
			Script: llm.RuleReplier(nil, "嗯。"),
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(ctx)
		ingest(t, ctx, a, event.Event{
			ID: "embed-fail-1", ThreadID: "room-embed-fail", Channel: event.ChannelLive, ActorID: "u-a",
			ActorName: "甲", Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now,
		})
		if err := a.Room.Wait(ctx, "room-embed-fail"); err != nil {
			t.Fatal(err)
		}
		if err := a.enqueuePendingEmbeddings(ctx, 10); err != nil {
			t.Fatal(err)
		}
		for attempt := 1; attempt <= 3; attempt++ {
			if _, err := a.Jobs.Step(ctx, 10); err != nil {
				t.Fatal(err)
			}
			clockNow = clockNow.Add(time.Minute)
		}
		dead, err := backend.Jobs.ListDead(ctx, 10)
		if err != nil || len(dead) != 1 {
			t.Fatalf("embedding 连续失败应进死信：%+v %v", dead, err)
		}
		item, err := a.Stores.Memory.Get(ctx, "fact-alias-embed-fail-1")
		if err != nil || len(item.Embedding) != 0 {
			t.Fatalf("失败不得伪造向量：%+v %v", item, err)
		}
	})
}

func TestEmbeddingFailureDoesNotBlockReply(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 8, 20, 0, 0, time.UTC)
	sender := dryrun.New()
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now },
		Backend: backend, Sender: sender, Embedder: &fakeEmbedder{err: errors.New("向量服务不可用")},
		Script: llm.RuleReplier([]llm.Rule{{Contains: "为什么叫他 A", Reply: "因为他自己让我这么叫。"}}, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "fallback-1", ThreadID: "room-fallback", Channel: event.ChannelLive, ActorID: "u-a",
		ActorName: "甲", Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now,
	})
	ingest(t, ctx, a, event.Event{
		ID: "fallback-2", ThreadID: "room-fallback", Channel: event.ChannelLive, ActorID: "u-b",
		ActorName: "乙", AddresseeID: "fish", Kind: event.KindMessage, Text: "为什么叫他 A？",
		OccurredAt: now.Add(time.Second),
	})
	if err := a.Room.Wait(ctx, "room-fallback"); err != nil {
		t.Fatal(err)
	}
	if err := a.enqueuePendingEmbeddings(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Jobs.Step(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 1 {
		t.Fatalf("向量失败不得阻断回复：%+v", sender.Stats())
	}
	sc, err := a.Room.Snapshot(ctx, "room-fallback")
	if err != nil || len(sc.Aliases) == 0 {
		t.Fatalf("结构化称呼应仍可用：%+v %v", sc.Aliases, err)
	}
}

func TestSummaryAndReflectionJobs(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	backend := newTestBackend(now)
	old := self.Narrative{
		ID: "narrative-old", PeriodKind: "day", PeriodStart: now.Add(-time.Hour), PeriodEnd: now,
		Text: "旧叙事仍然有效", Version: 1, CreatedAt: now.Add(-time.Hour),
	}
	if err := backend.Self.SaveNarrative(ctx, old); err != nil {
		t.Fatal(err)
	}
	failing := func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "reflection" {
			return reasoner.Response{}, errors.New("模型失败")
		}
		return reasoner.Response{Text: "嗯。"}, nil
	}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now }, Backend: backend,
		Script: failing, LLMEnabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "summary-1", ThreadID: "room-summary", Channel: event.ChannelLive, ActorID: "u-a",
		ActorName: "甲", Kind: event.KindMessage, Text: "今天聊了游戏", Tags: []string{"游戏"},
		OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "room-summary"); err != nil {
		t.Fatal(err)
	}
	if err := a.handleSummaryJob(ctx, jobsJob()); err != nil {
		t.Fatal(err)
	}
	summaries, err := a.Stores.Memory.LatestSummaries(ctx, "room-summary", "day", 5)
	if err != nil || len(summaries) != 1 || !strings.Contains(summaries[0].Text, "条事件") {
		t.Fatalf("确定性日摘要未写入：%+v %v", summaries, err)
	}
	if err := a.handleReflectionJob(ctx, jobsJob()); err == nil {
		t.Fatal("模型失败时反思任务应返回错误以触发重试")
	}
	latest, err := a.Stores.Self.LatestNarrative(ctx, "")
	if err != nil || latest.ID != old.ID || latest.Text != old.Text {
		t.Fatalf("反思失败不得覆盖旧叙事：%+v %v", latest, err)
	}

	success := func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose != "reflection" {
			return reasoner.Response{Text: "嗯。"}, nil
		}
		return reasoner.Response{Text: "我确认自己今天在线，只依据已确认的发言反思。"}, nil
	}
	a.Reasoner = llm.NewFake(success)
	if err := a.handleReflectionJob(ctx, jobsJob()); err != nil {
		t.Fatal(err)
	}
	latest, err = a.Stores.Self.LatestNarrative(ctx, "reflection")
	if err != nil || !strings.Contains(latest.Text, "确认") {
		t.Fatalf("反思成功未写新叙事：%+v %v", latest, err)
	}
}

func TestModelSummaryFailureKeepsDeterministicResult(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 26, 9, 30, 0, 0, time.UTC)
	backend := newTestBackend(now)
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return now }, Backend: backend,
		LLMEnabled: true,
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			if req.Purpose == "summary" {
				return reasoner.Response{}, errors.New("摘要模型失败")
			}
			return reasoner.Response{Text: "嗯。"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ingest(t, ctx, a, event.Event{
		ID: "summary-fail-1", ThreadID: "room-summary-fail", Channel: event.ChannelLive,
		ActorID: "u-a", ActorName: "甲", Kind: event.KindMessage, Text: "今天聊了游戏",
		Tags: []string{"游戏"}, OccurredAt: now,
	})
	if err := a.Room.Wait(ctx, "room-summary-fail"); err != nil {
		t.Fatal(err)
	}
	if err := a.handleSummaryJob(ctx, jobsJob()); err == nil {
		t.Fatal("模型摘要失败应返回错误以触发重试")
	}
	summaries, err := a.Stores.Memory.LatestSummaries(ctx, "room-summary-fail", "day", 5)
	if err != nil || len(summaries) != 1 {
		t.Fatalf("模型失败不得删除确定性摘要：%+v %v", summaries, err)
	}
}

func jobsJob() jobs.Job {
	return jobs.Job{ID: "unit-job", Kind: jobReflection, Payload: []byte(`{}`)}
}

func TestAppSamePeriodRestartJobTakeoverIdempotent(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	clockNow := now
	backend := newTestBackend(now)
	backend.DB.SetNow(func() time.Time { return clockNow })
	embedder := &fakeEmbedder{}

	// 进程 A 入队并领取 embedding 任务后模拟崩溃退出（不调用 Complete）
	appA, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return clockNow },
		Backend: backend, Embedder: embedder, Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	ingest(t, ctx, appA, event.Event{
		ID: "restart-embed-1", ThreadID: "room-restart", Channel: event.ChannelLive, ActorID: "u-a",
		ActorName: "甲", Kind: event.KindMessage, Text: "以后叫我 A", OccurredAt: now,
	})
	if err := appA.Room.Wait(ctx, "room-restart"); err != nil {
		t.Fatal(err)
	}
	if err := appA.enqueuePendingEmbeddings(ctx, 10); err != nil {
		t.Fatal(err)
	}
	claimedA, err := backend.Jobs.Claim(ctx, "fishd-a", 1, clockNow)
	if err != nil || len(claimedA) != 1 {
		t.Fatalf("进程 A 领取任务失败：%+v %v", claimedA, err)
	}
	_ = appA.Close(ctx)

	// 同周期内重启进程 B，快进时钟超过租约后接管同一任务并完成
	clockNow = clockNow.Add(2 * time.Minute)
	appB, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", Now: func() time.Time { return clockNow },
		Backend: backend, Embedder: embedder, Script: llm.RuleReplier(nil, "嗯。"),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer appB.Close(ctx)
	if n, err := appB.Jobs.Step(ctx, 4); err != nil || n != 1 {
		t.Fatalf("重启后接管执行应成功：n=%d err=%v", n, err)
	}
	// 旧进程 A 迟到提交必须被拒绝
	if err := backend.Jobs.Complete(ctx, claimedA[0].ID, claimedA[0].Generation); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("旧进程迟到 Complete 应返回 ErrLeaseLost：got=%v", err)
	}
	item, err := appB.Stores.Memory.Get(ctx, "fact-alias-restart-embed-1")
	if err != nil || item.EmbeddingModel != embedder.Model() || len(item.Embedding) != 1024 {
		t.Fatalf("接管后记忆向量应完整写入：%+v %v", item, err)
	}
}

var _ memory.Embedder = (*fakeEmbedder)(nil)
