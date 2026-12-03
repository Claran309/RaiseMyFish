package app

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/postgres"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/viewer"
)

func TestTemporaryInjectionScopingExpiryRevocationAndMemoryIsolation(t *testing.T) {
	t.Run("inmem", func(t *testing.T) {
		ctx := context.Background()
		now := time.Date(2026, 11, 29, 3, 0, 0, 0, time.UTC)
		var mu sync.Mutex
		var prompts []string

		a, err := NewDemo(ctx, DemoOptions{
			SelfID: "fish", SelfName: "鱼",
			Now: func() time.Time {
				mu.Lock()
				defer mu.Unlock()
				return now
			},
			Script: func(req reasoner.Request) (reasoner.Response, error) {
				mu.Lock()
				prompts = append(prompts, req.System+"\n"+req.User)
				mu.Unlock()
				return reasoner.Response{Text: "好的收到啦。", Model: "fake"}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(ctx)

		verifyTemporaryInjectionLifecycle(t, ctx, a, &mu, &now, &prompts)
		verifyInjectionHistoryStore(t, ctx, a.Stores.Injections, now)
	})

	t.Run("postgres", func(t *testing.T) {
		dsn := strings.TrimSpace(os.Getenv("FISH_REFACTOR_DSN"))
		if dsn == "" {
			t.Skip("未设置 FISH_REFACTOR_DSN，跳过隔离 PostgreSQL 临时注入集成验证")
		}
		ctx := context.Background()
		now := time.Now().UTC().Truncate(time.Second)
		var mu sync.Mutex
		var prompts []string

		store, err := postgres.Open(ctx, dsn, 5*time.Second, postgres.PoolOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		if err := postgres.Migrate(ctx, store.DB); err != nil {
			t.Fatal(err)
		}

		cfg := configv2.Default()
		cfg.Identity.SelfID = "fish"
		cfg.Identity.SelfName = "鱼"
		cfg.Persona.Dir = "../../personas/dafeiyu"
		cfg.Action.DryRun = true
		cfg.Action.AutoApproveLive = true
		cfg.Action.AutoApproveDM = true
		cfg.Web.Enabled = false
		cfg.Watch.Enabled = false
		cfg.Knowledge.Enabled = false
		cfg.LLM.Enabled = false

		a, err := newWithStores(ctx, cfg, Stores{
			Events: store.Events, Scenes: store.Scenes, Self: store.Self, Memory: store.Memory,
			Actions: store.Actions, Attention: store.Attention, Contexts: store.Contexts,
			Injections: store.Injections, Operator: store.Operator, Audit: store.Audit,
			Usage: store.Usage, Social: store.Social, Jobs: store.Jobs,
			Viewer: store.Viewer, Perception: store.Perception,
		}, store.Close, store.Ping)
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(ctx)

		// 注入可控时钟与可记录模型输入的假模型。
		clock := func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}
		a.Now = clock
		fake := &captureReasoner{onCall: func(req reasoner.Request) (reasoner.Response, error) {
			mu.Lock()
			prompts = append(prompts, req.System+"\n"+req.User)
			mu.Unlock()
			return reasoner.Response{Text: "好的收到啦。", Model: "fake"}, nil
		}}
		a.Reasoner = fake
		// 也验证 Postgres 下的记忆公私隔离与归档退出召回。
		verifyPostgresOperatorPorts(t, ctx, store, now)
		// 验证 Postgres 下的临时注入持久化与隔离查询。
		inj, err := a.Operator.CreateInjection(ctx, "live:pg-target", corecontext.InjectionKindTone, "PG独有语气暗号_XYZ99", now.Add(20*time.Minute), "operator")
		if err != nil {
			t.Fatal(err)
		}
		activeTarget, err := store.Injections.ListActiveInjections(ctx, "live:pg-target", now.Add(5*time.Minute))
		if err != nil || len(activeTarget) != 1 || activeTarget[0].ID != inj.ID {
			t.Fatalf("PG 目标场景未查到生效注入：%+v %v", activeTarget, err)
		}
		activeOther, err := store.Injections.ListActiveInjections(ctx, "live:pg-other", now.Add(5*time.Minute))
		if err != nil || len(activeOther) != 0 {
			t.Fatalf("PG 其他场景不应串入目标注入：%+v %v", activeOther, err)
		}
		activeExpired, err := store.Injections.ListActiveInjections(ctx, "live:pg-target", now.Add(25*time.Minute))
		if err != nil || len(activeExpired) != 0 {
			t.Fatalf("PG 到期后注入应失效：%+v %v", activeExpired, err)
		}
		if _, err := a.Operator.RevokeInjection(ctx, inj.ID, "operator", "测试撤回"); err != nil {
			t.Fatal(err)
		}
		activeRevoked, err := store.Injections.ListActiveInjections(ctx, "live:pg-target", now.Add(5*time.Minute))
		if err != nil || len(activeRevoked) != 0 {
			t.Fatalf("PG 撤回后注入应立即失效：%+v %v", activeRevoked, err)
		}
		verifyInjectionHistoryStore(t, ctx, store.Injections, now)
	})
}

type captureReasoner struct {
	onCall func(reasoner.Request) (reasoner.Response, error)
}

func (c *captureReasoner) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	return c.onCall(req)
}

func verifyTemporaryInjectionLifecycle(t *testing.T, ctx context.Context, a *App, mu *sync.Mutex, now *time.Time, prompts *[]string) {
	t.Helper()
	const secretPhrase = "临时注入暗号_TONE_ALPHA_7788"

	// 1. 仅为 live:room-a 创建 30 分钟有效的临时注入。
	mu.Lock()
	startTime := *now
	mu.Unlock()
	inj1, err := a.Operator.CreateInjection(ctx, "live:room-a", corecontext.InjectionKindTone, secretPhrase, startTime.Add(30*time.Minute), "operator")
	if err != nil {
		t.Fatal(err)
	}

	triggerReply := func(id, threadID string, ch event.Channel, scope event.Scope, text string) (string, string) {
		t.Helper()
		mu.Lock()
		ts := *now
		beforePrompts := len(*prompts)
		mu.Unlock()
		ev := event.Event{
			ID: id, ThreadID: threadID, Channel: ch, ActorID: "viewer-1", ActorName: "观众甲",
			AddresseeID: "fish", Kind: event.KindMessage, Text: text, Scope: scope,
			OccurredAt: ts, ReceivedAt: ts,
		}
		if ch == event.ChannelDM {
			ev = event.MarkDMInboundEligible(ev, "fish", "viewer-1", id)
		}
		if _, err := a.Ingest(ctx, ev); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, threadID); err != nil {
			t.Fatal(err)
		}
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(*prompts) <= beforePrompts {
			t.Fatalf("场景 %s 的 %s 未触发模型调用", threadID, id)
		}
		snaps, err := a.Stores.Contexts.ListSnapshots(ctx, threadID, 1)
		if err != nil || len(snaps) == 0 {
			t.Fatalf("场景 %s 缺少上下文快照：%v", threadID, err)
		}
		return (*prompts)[len(*prompts)-1], snaps[0].ID
	}

	// 2. 目标场景 live:room-a 必须收到临时注入，且 /why (Explain) 标明已采用。
	promptA, snapA := triggerReply("ev-a-1", "live:room-a", event.ChannelLive, event.ScopeRoom, "鱼鱼今天状态怎么样？")
	if !strings.Contains(promptA, secretPhrase) {
		t.Fatalf("目标场景模型输入未包含临时注入：%s", promptA)
	}
	expA, err := a.Explain(ctx, snapA, "")
	if err != nil {
		t.Fatal(err)
	}
	if !expA.InjectionApplied || len(expA.AppliedInjections) != 1 || expA.AppliedInjections[0].ID != inj1.ID {
		t.Fatalf("目标场景 Explain 未正确标明临时注入采用：%+v", expA)
	}

	// 3. 其他直播间 live:room-b 和私信 dm:viewer-1 绝不可串入该临时注入。
	promptB, snapB := triggerReply("ev-b-1", "live:room-b", event.ChannelLive, event.ScopeRoom, "鱼鱼在另一个房间吗？")
	if strings.Contains(promptB, secretPhrase) {
		t.Fatalf("其他直播间模型输入串入了临时注入：%s", promptB)
	}
	expB, err := a.Explain(ctx, snapB, "")
	if err != nil || expB.InjectionApplied {
		t.Fatalf("其他直播间 Explain 不应标记采用注入：%+v %v", expB, err)
	}

	promptDM, snapDM := triggerReply("ev-dm-1", "dm:viewer-1", event.ChannelDM, event.ScopeUserPrivate, "鱼鱼私信你好")
	if strings.Contains(promptDM, secretPhrase) {
		t.Fatalf("私信场景模型输入串入了直播间临时注入：%s", promptDM)
	}
	expDM, err := a.Explain(ctx, snapDM, "")
	if err != nil || expDM.InjectionApplied {
		t.Fatalf("私信 Explain 不应标记采用注入：%+v %v", expDM, err)
	}

	// 4. 推进时钟越过有效期：目标场景新回复自动恢复原有设定。
	mu.Lock()
	*now = startTime.Add(35 * time.Minute)
	mu.Unlock()
	promptExpired, snapExpired := triggerReply("ev-a-2", "live:room-a", event.ChannelLive, event.ScopeRoom, "鱼鱼现在还有效吗？")
	if strings.Contains(promptExpired, secretPhrase) {
		t.Fatalf("临时注入到期后仍出现在模型输入中：%s", promptExpired)
	}
	expExpired, err := a.Explain(ctx, snapExpired, "")
	if err != nil || expExpired.InjectionApplied {
		t.Fatalf("到期后 Explain 不应标记采用注入：%+v %v", expExpired, err)
	}
	mu.Lock()
	*now = now.Add(time.Minute)
	mu.Unlock()
	past, pastSnapshot := triggerReply("ev-a-history", "live:room-a", event.ChannelLive, event.ScopeRoom, "鱼鱼，你之前的临时语气是什么？")
	if !strings.Contains(past, "历史区间记忆") || !strings.Contains(past, secretPhrase) {
		t.Fatalf("历史提问应得到原场景的已结束版本")
	}
	expPast, err := a.Explain(ctx, pastSnapshot, "")
	if err != nil || expPast.InjectionApplied {
		t.Fatalf("历史回想不应执行旧注入：%+v %v", expPast, err)
	}
	other, _ := triggerReply("ev-b-history", "live:room-b", event.ChannelLive, event.ScopeRoom, "鱼鱼，你之前的临时语气是什么？")
	if strings.Contains(other, secretPhrase) {
		t.Fatal("其他场景不能回想本场景的临时注入")
	}

	// 5. 新建一条注入并立即撤回：撤回后的新回复立即恢复原有设定。
	const revokePhrase = "待撤回临时指令_REVOKE_9900"
	mu.Lock()
	cur := *now
	mu.Unlock()
	inj2, err := a.Operator.CreateInjection(ctx, "live:room-a", corecontext.InjectionKindInstruction, revokePhrase, cur.Add(time.Hour), "operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Operator.RevokeInjection(ctx, inj2.ID, "operator", "测试撤回"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	*now = cur.Add(time.Minute)
	mu.Unlock()
	promptRevoked, snapRevoked := triggerReply("ev-a-3", "live:room-a", event.ChannelLive, event.ScopeRoom, "鱼鱼刚才指令撤回了吗？")
	if strings.Contains(promptRevoked, revokePhrase) {
		t.Fatalf("临时注入撤回后仍出现在模型输入中：%s", promptRevoked)
	}
	expRevoked, err := a.Explain(ctx, snapRevoked, "")
	if err != nil || expRevoked.InjectionApplied {
		t.Fatalf("撤回后 Explain 不应标记采用注入：%+v %v", expRevoked, err)
	}

	// 6. 验证临时注入原文绝不进入长期记忆提炼或共享自述。
	if err := a.extractMemoryBatch(ctx, 200); err != nil {
		t.Fatal(err)
	}
	if opMem, ok := a.Stores.Memory.(memory.OperatorStore); ok {
		res, err := opMem.ListItems(ctx, memory.ListFilter{IncludePrivate: true, Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range res.Items {
			if strings.Contains(item.Content, secretPhrase) || strings.Contains(item.Content, revokePhrase) {
				t.Fatalf("临时注入原文泄漏进了长期记忆：%+v", item)
			}
		}
	}
	if err := a.RefreshNarrative(ctx); err != nil {
		t.Fatal(err)
	}
	if nar, err := a.Stores.Self.LatestNarrative(ctx, "day"); err == nil {
		if strings.Contains(nar.Text, secretPhrase) || strings.Contains(nar.Text, revokePhrase) {
			t.Fatalf("临时注入原文泄漏进了共享自述：%s", nar.Text)
		}
	}
}

func verifyInjectionHistoryStore(t *testing.T, ctx context.Context, store corecontext.InjectionStore, start time.Time) {
	t.Helper()
	inj, err := (corecontext.TemporaryInjection{
		ThreadID: "live:history-test", Kind: corecontext.InjectionKindTone,
		Content: "第一版", ExpiresAt: start.Add(time.Hour),
	}).Normalize(start)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveInjection(ctx, inj); err != nil {
		t.Fatal(err)
	}
	edited := start.Add(time.Minute)
	inj.ThreadID, inj.Content, inj.UpdatedAt = "live:history-moved", "第二版", edited
	if err := store.SaveInjection(ctx, inj); err != nil {
		t.Fatal(err)
	}
	revoked := edited.Add(time.Minute)
	if _, err := store.RevokeInjection(ctx, inj.ID, revoked); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		thread, content, endReason string
		from, to                   time.Time
	}{
		{"live:history-test", "第一版", "edited", start, edited},
		{"live:history-moved", "第二版", "revoked", edited, revoked},
	} {
		history, err := store.ListInjectionHistory(ctx, tc.thread, revoked, 10)
		if err != nil {
			t.Fatal(err)
		}
		var matching []corecontext.InjectionVersion
		for _, version := range history {
			if version.InjectionID == inj.ID {
				matching = append(matching, version)
			}
		}
		if len(matching) != 1 || matching[0].Content != tc.content || matching[0].EndReason != tc.endReason ||
			!matching[0].StartedAt.Equal(tc.from) || !matching[0].EndedAt.Equal(tc.to) {
			t.Fatalf("历史版本错位：%+v", matching)
		}
	}
}

func verifyPostgresOperatorPorts(t *testing.T, ctx context.Context, store *postgres.Store, now time.Time) {
	t.Helper()
	// 1. Memory ListItems 公私隔离与归档退出召回。
	_, err := store.Memory.Upsert(ctx, memory.Item{
		ID: "pg-mem-pub", Kind: memory.KindPreference, Scope: event.ScopeRoom,
		OwnerID: "u-pg", ThreadID: "live:pg", Content: "PG公开偏好：喜欢草莓蛋糕",
		Authority: memory.AuthorityFact, Status: memory.StatusActive, CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.Memory.Upsert(ctx, memory.Item{
		ID: "pg-mem-priv", Kind: memory.KindPreference, Scope: event.ScopeUserPrivate,
		OwnerID: "u-pg", ThreadID: "dm:u-pg", Content: "PG私密偏好：草莓蛋糕秘密",
		Authority: memory.AuthorityFact, Status: memory.StatusActive, CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	pubOnly, err := store.Memory.ListItems(ctx, memory.ListFilter{Query: "草莓蛋糕", IncludePrivate: false, Limit: 20})
	if err != nil || pubOnly.Total != 1 || pubOnly.Items[0].ID != "pg-mem-pub" {
		t.Fatalf("PG 记忆查询层未隔离私密项：%+v %v", pubOnly, err)
	}
	query := memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:pg", ActorID: "u-pg"},
		OwnerID:  "u-pg", ThreadID: "live:pg", Text: "草莓蛋糕", Limit: 5, Now: now.Add(2 * time.Second),
	}
	isFixture := func(item memory.Scored) bool { return item.Item.ID == "pg-mem-pub" }
	recalled, err := store.Memory.Search(ctx, query)
	if err != nil || !slices.ContainsFunc(recalled, isFixture) {
		t.Fatalf("PG 归档前应召回目标记忆：%+v %v", recalled, err)
	}
	if err := store.Memory.Archive(ctx, "pg-mem-pub", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	recalled, err = store.Memory.Search(ctx, query)
	if err != nil || slices.ContainsFunc(recalled, isFixture) {
		t.Fatalf("PG 归档后目标记忆应退出正常召回：%+v %v", recalled, err)
	}

	// 2. Viewer ListProfiles 公私隔离。
	if err := store.Viewer.UpsertProfile(ctx, viewer.Profile{
		OwnerID: "u-pg", Scope: event.ScopeRoom, ThreadID: "live:pg", DisplayName: "公开观众", Summary: "测试", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Viewer.UpsertProfile(ctx, viewer.Profile{
		OwnerID: "u-pg", Scope: event.ScopeUserPrivate, ThreadID: "dm:u-pg", DisplayName: "私密观众", Summary: "测试", UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	vPub, err := store.Viewer.ListProfiles(ctx, viewer.ListFilter{OwnerID: "u-pg", IncludePrivate: false, Limit: 20})
	if err != nil || vPub.Total != 1 || vPub.Items[0].Scope != event.ScopeRoom {
		t.Fatalf("PG 观众档案未隔离私密项：%+v %v", vPub, err)
	}

	// 3. Action Inspector 查询回执与尝试。
	act, _, err := store.Actions.Propose(ctx, action.Proposal{
		ID: "pg-act-1", IdempotencyKey: "pg-key-1", ThreadID: "live:pg", Channel: event.ChannelLive,
		ActorID: "fish", Text: "PG测试弹幕", Mode: action.ModeFast,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Actions.Authorize(ctx, act.ID, action.Decision{Allowed: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.Actions.ClaimSend(ctx, act.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Actions.RecordAttempt(ctx, action.Attempt{
		ID: "pg-att-1", ActionID: act.ID, Number: 1, Status: "sent", Channel: event.ChannelLive, PlatformMsgID: "dry-pg-act-1", StartedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Actions.RecordReceipt(ctx, action.Receipt{
		ActionID: act.ID, PlatformMsgID: "dry-pg-act-1", Verified: true, Evidence: "dryrun", ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	rcp, found, err := store.Actions.GetReceipt(ctx, act.ID)
	if err != nil || !found || !rcp.IsDryRun() {
		t.Fatalf("PG 回执查询异常：rcp=%+v found=%v err=%v", rcp, found, err)
	}
	atts, err := store.Actions.ListAttempts(ctx, act.ID)
	if err != nil || len(atts) != 1 {
		t.Fatalf("PG 尝试查询异常：%+v %v", atts, err)
	}
}
