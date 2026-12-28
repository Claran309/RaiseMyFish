package postgres_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	pg "RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/contextproviders"
	tr "RaiseMyFish/internal/runtime/toolruntime"
	"RaiseMyFish/internal/runtime/worker"
)

type turnLog struct{ event.Log }

func (l turnLog) Ingest(ctx context.Context, e event.Event) (event.AppendResult, error) {
	return l.Append(ctx, e)
}

func TestRuntimeLongSession(t *testing.T) {
	t.Run("内存", func(t *testing.T) {
		db := inmem.New()
		checkLongSession(t, db.EventLog, inmem.NewRuntimeStore(db.Shadow()), db.Shadow())
	})
	t.Run("PG17", func(t *testing.T) {
		db, ids := openSingleConnIsolatedPGForRLS(t)
		checkLongSession(t, db.Events, pg.NewRuntimeStore(db.DB), ids)
	})
}

func checkLongSession(t *testing.T, events event.Log, store interface {
	c.CompactionStore
	c.ArtifactStore
}, ids tr.TemporalRuntime) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const thread = "qq:fish:group:synthetic"
	sc := scene.New(scene.Thread{ID: thread, Channel: event.ChannelQQ, Kind: scene.KindRoom})
	base := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Minute)
	var seq []int64
	for i := range 120 {
		e := event.Event{ID: fmt.Sprintf("history-%d", i), ThreadID: thread, Channel: event.ChannelQQ, ActorID: "peer", Kind: event.KindMessage, Text: fmt.Sprintf("第%d条", i) + strings.Repeat("星", 480), OccurredAt: base.Add(time.Duration(i) * time.Second), Scope: event.ScopeRoom}
		if i == 0 {
			e.Text = "别叫我旧称"
		}
		if i == 2 {
			e.Text = "群规禁止刷屏"
		}
		if i == 4 {
			e.Text = "下次约定一起看星星"
		}
		if i%2 == 1 {
			e.Kind = event.KindActionSent
			e.ActorID = "fish"
			e.AddresseeID = "peer"
		}
		res, err := events.Append(ctx, e)
		if err != nil {
			t.Fatal(err)
		}
		seq = append(seq, res.Event.Seq)
		sc = scene.Apply(sc, res.Event, "fish")
	}
	if len(sc.Recent) > 100 {
		t.Fatal("夹具未跨越场景环形缓冲")
	}
	r := c.Request{Scene: sc, ThreadID: thread, Audience: event.Audience{ThreadID: thread, Channel: event.ChannelQQ, ActorID: "peer"}}
	u, key, err := tr.RuntimeAudience(ctx, ids, r)
	if err != nil {
		t.Fatal(err)
	}
	b := inmem.New()
	pack := persona.Pack{Constitution: "保护隐私", Soul: "合成鱼", Rules: "如实回答"}
	compiler, err := c.NewCompiler(contextproviders.All(contextproviders.Deps{Persona: pack, Self: b.Self, Memory: b.Memory, SelfID: "fish", Now: time.Now}), nil, 32768, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	dispatcher, err := action.NewDispatcher(b.Actions, dryrun.New(), policy.DefaultActionPolicy(), time.Now)
	if err != nil {
		t.Fatal(err)
	}
	model := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		if !req.DisableThinking || req.EstimatedPromptTokens <= 0 {
			t.Error("快速回复缺少估算或未关闭思考")
		}
		if req.TraceID == "first" {
			return reasoner.Response{Text: "不应进入历史的失败草稿", FinishReason: "length"}, nil
		}
		return reasoner.Response{Text: "记下了"}, nil
	})
	pool, err := worker.New(ctx, worker.Deps{Compiler: compiler, Contexts: b.Contexts, Events: events, Attention: b.Attention, Ingest: turnLog{events}, Dispatcher: dispatcher, Reasoner: model, Persona: pack, SelfID: "fish", Compactions: store, Temporal: ids, Audit: b.Audit, MaxPromptTokens: 32768, Zone2MaxTokens: 16000})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	submit := func(id string) {
		op := attention.Opportunity{ID: id, ThreadID: thread, Channel: event.ChannelQQ, Kind: attention.KindDirect, Mode: action.ModeFast, AddresseeID: "peer", EventIDs: []string{id}, Triggers: []attention.Trigger{{EventID: id, ActorID: "peer", Text: "合成鱼，还在吗？"}}, CreatedAt: time.Now(), Deadline: time.Now().Add(time.Minute)}
		if err := pool.Submit(ctx, op, sc); err != nil {
			t.Fatal(err)
		}
		if err := pool.Wait(ctx); err != nil {
			t.Fatal(err)
		}
	}
	submit("first")
	for {
		cp, ok, err := store.LatestCompaction(ctx, u, key)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			if cp.StartSeq != seq[0] || cp.EndSeq != seq[91] || len(cp.SideConstraints) != 3 || cp.TailKeepTurns != 14 {
				t.Fatalf("错误压缩区间 %d..%d，约束数 %d", cp.StartSeq, cp.EndSeq, len(cp.SideConstraints))
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		time.Sleep(5 * time.Millisecond)
	}
	submit("second")
	acts, err := b.Actions.ListActions(ctx, "", 10)
	if err != nil || len(acts) != 1 || acts[0].Text != "记下了" {
		t.Fatalf("QQ 回复被覆盖或丢失，动作数 %d，错误 %v", len(acts), err)
	}
	logs, err := b.Audit.ListAudit(ctx, 10)
	if err != nil || len(logs) != 1 || logs[0].Action != "assistant_attempt" {
		t.Fatal(logs, err)
	}
	snaps, err := b.Contexts.ListSnapshots(ctx, thread, 2)
	if err != nil || len(snaps) != 2 {
		t.Fatal(len(snaps), err)
	}
	plan := snaps[0].PromptPlan
	if plan == nil || len(plan.Zone3History) != 28 || strings.Contains(snaps[0].Rendered, "失败草稿") {
		t.Fatal("未保留十四轮完整对话或混入草稿")
	}
	_, slot, found := strings.Cut(plan.Zone2Session, "<side_constraints>")
	if !found || !strings.Contains(slot, "旧称") || !strings.Contains(slot, "群规禁止刷屏") || !strings.Contains(slot, "约定一起看星星") {
		t.Fatal("独立约束缺失")
	}
	for i, m := range plan.Zone3History {
		if m.Seq != seq[92+i] || !strings.Contains(m.Content, fmt.Sprintf("第%d条", 92+i)+strings.Repeat("星", 480)) {
			t.Fatal("尾部未保留原文", i)
		}
		if i%2 == 0 && !strings.HasPrefix(m.Content, fmt.Sprintf("<retained_user_message original_time=\"%s\" seq=\"%d\">", base.Add(time.Duration(i+92)*time.Second).Format(time.RFC3339), m.Seq)) {
			t.Fatal("时间标签错误", i)
		}
	}
	rows, err := events.List(ctx, event.Query{HistoryAudience: &r.Audience, ThroughSeq: seq[119]})
	if err != nil || len(rows) != 120 {
		t.Fatal("历史被修改", len(rows), err)
	}
	spill := tr.NewRuntimeSpill(store, ids)
	scope := tr.Scope{ThreadID: thread, ActorID: "peer", ContextRequest: r}
	id, err := spill.SaveArtifact(ctx, tr.ArtifactInput{Caller: scope, Scope: event.ScopeRoom, OwnerID: "peer", ThreadID: thread, Content: "头🐟尾末", ToolName: "long"})
	if err != nil {
		t.Fatal(err)
	}
	args := fmt.Sprintf("{\"artifact_id\":\"%s\",\"offset_runes\":1,\"limit_runes\":2}", id)
	read := tr.ArtifactRead(spill)
	out, err := read.Run(ctx, args, scope)
	if err != nil || !strings.HasPrefix(out.Summary, "🐟尾\n[下一页 offset_runes=3]") {
		t.Fatal(out, err)
	}
	scope.ThreadID = "other"
	if _, err = read.Run(ctx, args, scope); err == nil {
		t.Fatal("跨会话读取")
	}
}
