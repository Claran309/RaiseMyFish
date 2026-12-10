package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/runtime/contextproviders"
	"RaiseMyFish/internal/runtime/toolruntime"
	"RaiseMyFish/internal/runtime/worker"
)

func TestEF10SnapshotAttemptsInmem(t *testing.T) {
	b := newTestBackend(time.Now())
	testEF10SnapshotAttempts(t, Stores{
		Contexts: b.Contexts, Actions: b.Actions, Events: b.EventLog,
		Attention: b.Attention, Self: b.Self, Injections: b.Injections, Operator: b.Operator,
	})
}

func TestEF10SnapshotAttemptsPostgres(t *testing.T) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 PostgreSQL 测试库")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	b, err := postgres.Open(ctx, liveRoomSchemaDSN(t, ctx, dsn), 5*time.Second, postgres.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	if err := postgres.Migrate(ctx, b.DB); err != nil {
		t.Fatal(err)
	}
	testEF10SnapshotAttempts(t, Stores{
		Contexts: b.Contexts, Actions: b.Actions, Events: b.Events,
		Attention: b.Attention, Self: b.Self, Injections: b.Injections, Operator: b.Operator,
	})
}

func testEF10SnapshotAttempts(t *testing.T, stores Stores) {
	for _, tc := range []struct {
		name         string
		failure      string
		finalFailure string
		tools        bool
		baseSaved    bool
	}{
		{name: "fast_retry", failure: "generate_failed", baseSaved: true},
		{name: "tool_retry", failure: "generate_failed", tools: true, baseSaved: true},
		{name: "base_save_failure", failure: "snapshot_save_failed"},
		{name: "final_save_failure", failure: "final_snapshot_save_failed", tools: true, baseSaved: true},
		{name: "final_compile_failure", failure: "final_context_failed", tools: true, baseSaved: true},
		{name: "retry_exhausted", failure: "generate_failed", finalFailure: "final_snapshot_save_failed", tools: true, baseSaved: true},
		{name: "takeover", failure: "recovered_after_restart", baseSaved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			clock := newMutableClock(time.Now().UTC().Truncate(time.Microsecond))
			op := attention.Opportunity{
				ID: "ef10-" + tc.name, ThreadID: "live:ef10-" + tc.name, Channel: event.ChannelLive,
				Status: attention.StatusOpen, Mode: action.ModeFast, CreatedAt: clock.Now(),
			}
			if tc.tools {
				op.Mode = action.ModeDeep
			}
			if err := stores.Attention.SaveOpportunity(ctx, op); err != nil {
				t.Fatal(err)
			}
			sender := dryrun.New()
			dispatcher, err := action.NewDispatcher(stores.Actions, sender, policy.DefaultActionPolicy(), clock.Now)
			if err != nil {
				t.Fatal(err)
			}
			explainer, err := operator.New(operator.Deps{
				Store: stores.Operator, Self: stores.Self, Actions: stores.Actions, Attention: stores.Attention,
				Contexts: stores.Contexts, Dispatcher: dispatcher, Now: clock.Now,
			})
			if err != nil {
				t.Fatal(err)
			}
			legacy := "ctx-ef10-historical-" + tc.name
			for _, snapshotID := range []string{legacy, legacy + "-final"} {
				snap := corecontext.Snapshot{ID: snapshotID, ThreadID: op.ThreadID, Rendered: "历史内容", CreatedAt: clock.Now()}
				if err := stores.Contexts.SaveSnapshot(ctx, snap); err != nil {
					t.Fatal(err)
				}
				snap.Rendered = "重复保存的内容"
				if err := stores.Contexts.SaveSnapshot(ctx, snap); !errors.Is(err, corecontext.ErrSnapshotExists) {
					t.Errorf("重复快照 ID 应返回 ErrSnapshotExists：%v", err)
				}
				historical, _, err := stores.Actions.Propose(ctx, action.Proposal{
					ID: "act-" + snapshotID, IdempotencyKey: snapshotID, ThreadID: op.ThreadID, ActorID: "fish",
					Channel: op.Channel, ContextSnapshotID: snapshotID, Text: "历史回复",
				})
				if err != nil {
					t.Fatal(err)
				}
				out, err := explainer.Explain(ctx, "", historical.ID)
				if err != nil || out.Snapshot.Rendered != "历史内容" {
					t.Errorf("历史快照应保留原文，Explain=%q，err=%v", out.Snapshot.Rendered, err)
				}
			}
			model := &ef10Model{fail: tc.failure == "generate_failed"}
			registry, err := toolruntime.NewRegistry(toolruntime.Tool{
				Name: "synthetic_lookup", Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
					return toolruntime.Output{Summary: "合成工具证据", Verified: true}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			loop, err := toolruntime.New(model, registry, 2, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			providers := contextproviders.All(contextproviders.Deps{
				Persona: demoPersona(), SelfID: "fish", Self: stores.Self, Injections: stores.Injections,
			})
			compileFailure := &ef10FinalCompileFailure{enabled: tc.failure == "final_context_failed"}
			for i, provider := range providers {
				if provider.Section() == corecontext.SectionScene {
					compileFailure.Provider = provider
					providers[i] = compileFailure
				}
			}
			compiler, err := corecontext.NewCompiler(providers, nil, 3000, clock.Now)
			if err != nil {
				t.Fatal(err)
			}
			contexts := &ef10SnapshotStore{Store: stores.Contexts, failure: tc.failure}
			maxAttempts := 0
			if tc.finalFailure != "" {
				maxAttempts = 2
			}
			run := func(t *testing.T, marker string) {
				t.Helper()
				now := clock.Now()
				if err := stores.Injections.SaveInjection(ctx, corecontext.TemporaryInjection{
					ID: op.ID + marker, ThreadID: op.ThreadID, Kind: corecontext.InjectionKindTone, Content: marker,
					CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Second),
				}); err != nil {
					t.Fatal(err)
				}
				claimed, ok, err := stores.Attention.ClaimOpportunity(ctx, op.ID, now)
				if err != nil || !ok {
					t.Fatalf("领取机会失败：%+v，%v", claimed, err)
				}
				poolCtx, stop := context.WithCancel(ctx)
				defer stop()
				if tc.name == "takeover" && marker == "EF10_FIRST" {
					model.interrupt = stop
				}
				pool, err := worker.New(poolCtx, worker.Deps{
					Persona: demoPersona(), Compiler: compiler, Contexts: contexts, Events: stores.Events,
					Attention: stores.Attention, Dispatcher: dispatcher, Ingest: ef10Ingestor{stores.Events},
					Reasoner: model, SelfID: "fish", Workers: 1, Now: clock.Now, ToolLoop: loop, MaxAttempts: maxAttempts,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
				if err := pool.Submit(ctx, claimed, scene.Scene{ThreadID: op.ThreadID}); err != nil {
					t.Fatal(err)
				}
				if err := pool.Wait(ctx); err != nil {
					t.Fatal(err)
				}
			}
			key := "reply:" + op.ThreadID + ":"
			assertNoAction := func() {
				t.Helper()
				if _, err := stores.Actions.GetByKey(ctx, key); !errors.Is(err, action.ErrNotFound) || sender.Stats().Attempts != 0 {
					t.Fatalf("失败尝试不得创建或投递动作：%v，%+v", err, sender.Stats())
				}
			}
			run(t, "EF10_FIRST")
			assertNoAction()
			clock.Advance(3 * time.Second)
			if tc.name == "takeover" {
				if n, err := stores.Attention.RecoverPending(ctx, clock.Now(), 1); err != nil || n != 1 {
					t.Fatalf("恢复旧租约失败：%d，%v", n, err)
				}
				clock.Advance(3 * time.Second)
			}
			retrying, err := stores.Attention.GetOpportunity(ctx, op.ID)
			wantAttempts := 1
			if tc.name == "takeover" {
				wantAttempts = 0
			}
			if err != nil || retrying.Status != attention.StatusRetryWait || retrying.LastError != tc.failure || retrying.Attempts != wantAttempts {
				t.Fatalf("失败状态不符：%+v，%v", retrying, err)
			}
			if !tc.baseSaved && len(model.inputs) != 0 {
				t.Fatalf("初编保存失败不得调用模型：%+v", model.inputs)
			}
			if len(contexts.ids) == 0 {
				t.Fatal("第一次尝试未保存快照")
			}
			firstID := contexts.ids[0]
			if !tc.baseSaved {
				if _, err := explainer.Explain(ctx, firstID, ""); !errors.Is(err, corecontext.ErrNotFound) {
					t.Errorf("保存失败的初编快照不应可查：%v", err)
				}
			}
			if tc.tools {
				if len(model.inputs) == 0 || model.inputs[0].ContextID != firstID || !strings.Contains(model.inputs[0].User, "EF10_FIRST") {
					t.Fatalf("工具循环初始输入不符：%+v", model.inputs)
				}
			}
			if tc.failure == "final_snapshot_save_failed" || tc.failure == "final_context_failed" {
				if _, err := explainer.Explain(ctx, firstID+"-final", ""); !errors.Is(err, corecontext.ErrNotFound) {
					t.Errorf("失败的最终快照不得回退到初编：%v", err)
				}
			}
			firstInputs := len(model.inputs)
			model.fail, model.interrupt, contexts.failure, compileFailure.enabled = false, nil, tc.finalFailure, false
			run(t, "EF10_SECOND")
			if tc.finalFailure != "" {
				assertNoAction()
				dead, err := stores.Attention.GetOpportunity(ctx, op.ID)
				if err != nil || dead.Status != attention.StatusDead || dead.LastError != tc.finalFailure {
					t.Fatalf("重试耗尽应记录末次失败 %q，实际 status=%q LastError=%q，err=%v",
						tc.finalFailure, dead.Status, dead.LastError, err)
				}
				return
			}
			act, err := stores.Actions.GetByKey(ctx, key)
			if err != nil || !act.Said() || sender.Stats().Attempts != 1 {
				t.Fatalf("再次领取后应成功投递一次：%+v，%v", act, err)
			}
			if len(model.inputs) <= firstInputs {
				t.Fatal("再次领取后缺少模型输入")
			}
			second := model.inputs[firstInputs]
			if second.ContextID == firstID || !strings.Contains(second.User, "EF10_SECOND") || strings.Contains(second.User, "EF10_FIRST") {
				t.Errorf("第二次模型输入应使用新快照和新注入：ID=%s，第一次 ID=%s", second.ContextID, firstID)
			}
			if tc.baseSaved {
				if !strings.Contains(model.inputs[0].User, "EF10_FIRST") {
					t.Errorf("第一次模型输入缺少第一次注入：%+v", model.inputs[0])
				}
				assertEF10Snapshot(t, ctx, stores.Contexts, firstID, "EF10_FIRST", false)
			}
			if tc.tools && tc.failure == "generate_failed" {
				assertEF10Snapshot(t, ctx, stores.Contexts, firstID+"-final", "EF10_FIRST", true)
			}
			assertEF10Snapshot(t, ctx, stores.Contexts, second.ContextID, "EF10_SECOND", false)
			wantID := second.ContextID
			if tc.tools {
				wantID += "-final"
				assertEF10Snapshot(t, ctx, stores.Contexts, wantID, "EF10_SECOND", true)
			}
			out, err := explainer.Explain(ctx, "", act.ID)
			if err != nil || out.Snapshot.ID != wantID || act.ContextSnapshotID != wantID ||
				out.Snapshot.Manifest.Opportunity != op.ID || !strings.Contains(out.Snapshot.Rendered, "EF10_SECOND") {
				t.Errorf("动作和 Explain 应引用实际采用的快照 %s：动作快照=%s，Explain=%s，err=%v", wantID, act.ContextSnapshotID, out.Snapshot.ID, err)
			}
			if _, err := explainer.Explain(ctx, legacy, act.ID); !errors.Is(err, corecontext.ErrNotFound) {
				t.Errorf("Explain 不得将历史快照拼接到新动作：%v", err)
			}
		})
	}
}

func assertEF10Snapshot(t *testing.T, ctx context.Context, store corecontext.Store, id, marker string, tools bool) {
	t.Helper()
	snap, err := store.GetSnapshot(ctx, id)
	if err != nil || snap.ID != id || len(snap.AppliedInjections) != 1 || snap.AppliedInjections[0].Content != marker ||
		(len(snap.ToolEvidence) > 0) != tools {
		t.Errorf("快照 %s 内容不符，应包含 %s，工具证据=%t：注入=%+v，证据=%+v，err=%v", id, marker, tools, snap.AppliedInjections, snap.ToolEvidence, err)
	}
}

type ef10Ingestor struct{ event.Log }

func (i ef10Ingestor) Ingest(ctx context.Context, e event.Event) (event.AppendResult, error) {
	return i.Append(ctx, e)
}

type ef10SnapshotStore struct {
	corecontext.Store
	failure string
	ids     []string
}

func (s *ef10SnapshotStore) SaveSnapshot(ctx context.Context, snap corecontext.Snapshot) error {
	s.ids = append(s.ids, snap.ID)
	if s.failure == "snapshot_save_failed" || (s.failure == "final_snapshot_save_failed" && strings.HasSuffix(snap.ID, "-final")) {
		return errors.New("合成快照保存错误")
	}
	return s.Store.SaveSnapshot(ctx, snap)
}

type ef10FinalCompileFailure struct {
	corecontext.Provider
	enabled bool
}

func (p *ef10FinalCompileFailure) Provide(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	if p.enabled && len(req.ToolEvidence) > 0 {
		return corecontext.SectionData{}, errors.New("合成最终快照编译错误")
	}
	return p.Provider.Provide(ctx, req)
}

type ef10Model struct {
	inputs    []reasoner.Request
	fail      bool
	interrupt context.CancelFunc
}

func (m *ef10Model) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	m.inputs = append(m.inputs, req)
	if m.interrupt != nil {
		m.interrupt()
		return reasoner.Response{}, context.Canceled
	}
	if m.fail {
		return reasoner.Response{}, errors.New("合成模型故障")
	}
	return reasoner.Response{Text: "收到。"}, nil
}

func (m *ef10Model) GenerateTools(_ context.Context, req reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	m.inputs = append(m.inputs, reasoner.Request{ContextID: req.ContextID, User: req.Context})
	if len(req.Messages) == 2 {
		return reasoner.ToolResponse{Calls: []reasoner.ToolCall{{ID: "ef10-tool", Name: "synthetic_lookup"}}}, nil
	}
	if m.fail {
		return reasoner.ToolResponse{}, errors.New("合成模型故障")
	}
	return reasoner.ToolResponse{Text: "收到。"}, nil
}
