package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/legacy"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/viewer"
)

func integrationStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 集成测试")
	}
	store, err := Open(context.Background(), dsn, 10*time.Second, PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := Migrate(context.Background(), store.DB); err != nil {
		t.Fatalf("迁移失败：%v", err)
	}
	if err := Ready(context.Background(), store.DB); err != nil {
		t.Fatalf("迁移后未 Ready：%v", err)
	}
	return store
}

func TestPostgresEventSceneSelfActionMemory(t *testing.T) {
	ctx := context.Background()
	store := integrationStore(t)
	defer store.Close()
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := fmt.Sprint(now.UnixNano())
	threadID := "room-it-" + suffix
	eventID := "evt-it-" + suffix
	ownerID := "u-a-" + suffix

	if err := store.Scenes.EnsureThread(ctx, scene.Thread{
		ID: threadID, Kind: scene.KindRoom, Channel: event.ChannelLive,
		RoomID: threadID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	first, err := store.Events.Append(ctx, event.Event{
		ID: eventID, DedupeKey: eventID, Source: "integration", Channel: event.ChannelLive,
		ThreadID: threadID, ActorID: ownerID, ActorName: "甲", Kind: event.KindMessage,
		Text: "以后叫我 A", Scope: event.ScopePublic, OccurredAt: now, ReceivedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Events.Append(ctx, event.Event{
		ID: eventID, DedupeKey: eventID, Source: "integration", Channel: event.ChannelLive,
		ThreadID: threadID, ActorID: ownerID, ActorName: "甲", Kind: event.KindMessage,
		Text: "以后叫我 A", Scope: event.ScopePublic, OccurredAt: now, ReceivedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !first.Inserted || second.Inserted || first.Event.Seq == 0 || first.Event.Seq != second.Event.Seq {
		t.Fatalf("事件幂等/序号错误：first=%+v second=%+v", first, second)
	}
	gotEvent, err := store.Events.Get(ctx, eventID)
	if err != nil || gotEvent.Text != "以后叫我 A" {
		t.Fatalf("读取事件失败：%+v %v", gotEvent, err)
	}
	lastSeq, err := store.Events.LastSeq(ctx)
	if err != nil || lastSeq < first.Event.Seq {
		t.Fatalf("最后序号错误：%d %v", lastSeq, err)
	}

	s := scene.New(scene.Thread{ID: threadID, Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	s = scene.Apply(s, first.Event, "fish")
	if err := store.Scenes.Save(ctx, s, 0); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Scenes.Load(ctx, threadID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Aliases) != 1 || loaded.Aliases[0].Alias != "A" {
		t.Fatalf("场景/称呼未落库：%+v", loaded.Aliases)
	}
	if err := store.Scenes.Save(ctx, loaded, 0); err != scene.ErrVersionConflict {
		t.Fatalf("旧版本写入应冲突：%v", err)
	}
	aliases, err := store.Self.ActiveAliases(ctx, threadID, now)
	foundAlias := false
	for _, alias := range aliases {
		if alias.OwnerID == ownerID && alias.Alias == "A" && alias.Status == self.AliasActive {
			foundAlias = true
		}
	}
	if err != nil || !foundAlias {
		t.Fatalf("称呼表未同步：%+v %v", aliases, err)
	}

	state, err := store.Self.LoadState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.Version++
	state.UpdatedAt = now
	if err := store.Self.SaveState(ctx, state, state.Version-1); err != nil {
		t.Fatal(err)
	}
	if err := store.Self.SaveState(ctx, state, state.Version-1); err == nil {
		t.Fatal("旧版本自我状态写入应失败")
	}
	presence, err := store.Self.OpenPresence(ctx, self.PresenceInterval{
		Online: true, StartedAt: now, LastSeenAt: now, Source: "test", CreatedAt: now,
	})
	if err != nil || presence.ID == 0 {
		t.Fatalf("在场区间写入失败：%+v %v", presence, err)
	}
	if err := store.Self.InjectPresenceReason(ctx, presence.ID, "internal", "public", "owner", now.Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}

	memID := "mem-it-" + suffix
	vector := make([]float32, 1024)
	for i := range vector {
		vector[i] = 0.01
	}
	if _, err := store.Memory.Upsert(ctx, memory.Item{
		ID: memID, Kind: memory.KindFact, Scope: event.ScopeRoom, OwnerID: ownerID, ThreadID: threadID,
		Content: "甲希望被叫 A", ContentHash: memID, Embedding: vector, EmbeddingModel: "test",
		Authority: memory.AuthorityFact, Importance: 0.8, Confidence: 0.9, Strength: 1,
		ValidFrom: now, Status: memory.StatusActive, SourceEventIDs: []string{eventID},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Self.SaveRelationship(ctx, self.Relationship{
		ThreadID: threadID, ActorID: ownerID, DisplayName: "甲",
		Familiarity: 1, Trust: 1, Affinity: 1, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	results, err := store.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: threadID, ActorID: ownerID},
		ThreadID: threadID, Text: "A", Embedding: vector, Now: now, Limit: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) == 0 || results[0].Item.ID != memID {
		t.Fatalf("混合检索未命中：%+v", results)
	}
	if results[0].Relationship <= 0 {
		t.Fatalf("关系分不得恒为 0：%+v", results[0])
	}
	private, err := store.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelDM, ThreadID: "dm-x", ActorID: "other", Private: true},
		ThreadID: "dm-x", Text: "A", Now: now, Limit: 5,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(private) != 0 {
		t.Fatalf("公开 room 记忆不应被其他私信读到：%+v", private)
	}
	pendingID := "mem-pending-" + suffix
	if _, err := store.Memory.Upsert(ctx, memory.Item{
		ID: pendingID, Kind: memory.KindFact, Scope: event.ScopeRoom, OwnerID: ownerID, ThreadID: threadID,
		Content: "等待向量化的记忆", ContentHash: "hash-" + suffix, Authority: memory.AuthorityFact,
		Importance: 0.7, Confidence: 0.9, Strength: 1, ValidFrom: now, Status: memory.StatusActive,
	}); err != nil {
		t.Fatal(err)
	}
	pending, err := store.Memory.PendingEmbeddings(ctx, "test-embedding", 500)
	foundPending := false
	for _, item := range pending {
		foundPending = foundPending || item.ID == pendingID
	}
	if err != nil || !foundPending {
		t.Fatalf("待向量化记忆缺失：%+v %v", pending, err)
	}
	if err := store.Memory.UpdateEmbedding(ctx, pendingID, "hash-"+suffix, "test-embedding", vector, now); err != nil {
		t.Fatal(err)
	}
	pending, err = store.Memory.PendingEmbeddings(ctx, "test-embedding", 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range pending {
		if item.ID == pendingID {
			t.Fatalf("向量写入后仍在待办：%+v", pending)
		}
	}
	gotPending, err := store.Memory.Get(ctx, pendingID)
	if err != nil || gotPending.EmbeddingModel != "test-embedding" {
		t.Fatalf("向量模型未回写：%+v %v", gotPending, err)
	}
	growthID := "growth-" + suffix
	if err := store.Self.SaveGrowth(ctx, self.GrowthLog{
		ID: growthID, Kind: "belief", Candidate: "更喜欢游戏话题", Evidence: []string{"e1", "e2", "e3"},
		Gate: "等待主人审批", Status: "pending", CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Self.UpdateGrowthDecision(ctx, growthID, "approved", "owner", "证据充分", now); err != nil {
		t.Fatal(err)
	}
	growth, err := store.Self.GetGrowth(ctx, growthID)
	if err != nil || growth.Status != "approved" || growth.DecisionReason != "证据充分" || growth.DecidedAt == nil {
		t.Fatalf("成长审批未落库：%+v %v", growth, err)
	}
	if err := store.Viewer.UpsertProfile(ctx, viewer.Profile{
		OwnerID: ownerID, Scope: event.ScopeRoom, ThreadID: threadID,
		DisplayName: "甲", Summary: "喜欢猫", StableFacts: []string{"喜欢猫"},
		Confidence: 0.9, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	profile, err := store.Viewer.GetProfile(ctx, event.ScopeRoom, threadID, ownerID)
	if err != nil || profile.Summary != "喜欢猫" {
		t.Fatalf("观众档案读写失败：%+v %v", profile, err)
	}
	if err := store.Perception.SaveObservation(ctx, perception.Observation{
		ID: "obs-" + suffix, Source: "test", Modality: perception.ModalityImage,
		ThreadID: threadID, Start: now, End: now, Summary: "画面里有一只猫",
		Confidence: 0.8, Salience: 0.7, Scope: event.ScopeRoom,
	}); err != nil {
		t.Fatal(err)
	}
	observations, err := store.Perception.RecentObservations(ctx, threadID, now.Add(-time.Hour), 5)
	if err != nil || len(observations) != 1 {
		t.Fatalf("感知观察读写失败：%+v %v", observations, err)
	}
	if err := store.Memory.SaveMemoryExtractSeq(ctx, "integration-test", 42); err != nil {
		t.Fatal(err)
	}
	if seq, err := store.Memory.LoadMemoryExtractSeq(ctx, "integration-test"); err != nil || seq != 42 {
		t.Fatalf("提炼游标失败：%d %v", seq, err)
	}
	if err := store.LegacyImport.SaveLegacyImport(ctx, legacy.Provenance{
		ID: "legacy-" + suffix, SourceTable: "memory_records", SourceID: "old-1",
		TargetType: "memory", TargetID: memID, Status: "imported", ImportedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	legacyData, err := NewLegacySource(store.DB).Load(ctx)
	if err != nil || len(legacyData.Memories) != 0 {
		t.Fatalf("无旧表时应返回空数据而不是崩溃：%+v %v", legacyData, err)
	}

	proposalInput := action.Proposal{
		ID: "act-" + suffix, IdempotencyKey: "reply-" + suffix, ThreadID: threadID,
		Channel: event.ChannelLive, ActorID: "fish", AddresseeID: ownerID,
		ReplyToEventID: eventID, Text: "好", Mode: action.ModeFast,
	}
	proposal, err := proposalInput.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	act, inserted, err := store.Actions.Propose(ctx, proposal)
	if err != nil || !inserted {
		t.Fatalf("动作写入失败：%+v %v", act, err)
	}
	if _, inserted, err := store.Actions.Propose(ctx, proposal); err != nil || inserted {
		t.Fatalf("动作幂等失败：%v inserted=%v", err, inserted)
	}
	act, err = store.Actions.Authorize(ctx, act.ID, action.Decision{Allowed: true, Code: "ok"})
	if err != nil || act.Status != action.StatusCommitted {
		t.Fatalf("动作策略状态错误：%+v %v", act, err)
	}
	if _, claimed, err := store.Actions.ClaimSend(ctx, act.ID); err != nil || !claimed {
		t.Fatalf("动作 claim 失败：%v claimed=%v", err, claimed)
	}
	act, err = store.Actions.RecordReceipt(ctx, action.Receipt{
		ActionID: act.ID, PlatformMsgID: "m-" + suffix, Verified: true, Evidence: "test", ReceivedAt: now,
	})
	if err != nil || !act.Said() {
		t.Fatalf("回执记账失败：%+v %v", act, err)
	}

	snap := corecontext.Snapshot{
		ID: "ctx-" + suffix, ThreadID: threadID, EventSeq: first.Event.Seq, SceneVersion: loaded.Version,
		CreatedAt: now, Rendered: "测试上下文",
		Manifest: corecontext.Manifest{SnapshotID: "ctx-" + suffix, ThreadID: threadID, CreatedAt: now},
	}
	if err := store.Contexts.SaveSnapshot(ctx, snap); err != nil {
		t.Fatal(err)
	}
	gotSnap, err := store.Contexts.GetSnapshot(ctx, snap.ID)
	if err != nil || gotSnap.ThreadID != threadID {
		t.Fatalf("上下文快照读写失败：%+v %v", gotSnap, err)
	}

	payload, _ := json.Marshal(map[string]string{"action_id": act.ID})
	if _, err := store.Events.Append(ctx, event.Event{
		DedupeKey: "action-acked:" + act.ID, Channel: event.ChannelLive, ThreadID: threadID,
		ActorID: "fish", Kind: event.KindActionSent, Text: act.Text, Scope: event.ScopeRoom,
		Payload: payload, OccurredAt: now, ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresOpportunityRetryAndActionResume(t *testing.T) {
	ctx := context.Background()
	store := integrationStore(t)
	defer store.Close()
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := fmt.Sprint(now.UnixNano())
	threadID := "room-recovery-" + suffix
	if err := store.Scenes.EnsureThread(ctx, scene.Thread{
		ID: threadID, Kind: scene.KindRoom, Channel: event.ChannelLive,
		RoomID: threadID, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	op := attention.Opportunity{
		ID: "opp-recovery-" + suffix, ThreadID: threadID, Channel: event.ChannelLive,
		AddresseeID: "u-a", AddresseeName: "甲", Topic: "猫",
		EventIDs: []string{"evt-recovery-" + suffix}, Salience: 1, Deadline: now.Add(time.Minute),
		Mode: action.ModeDeep, Status: attention.StatusOpen, Reason: "直接点名",
		MergeReason: "同一用户多条消息合并",
		Triggers: []attention.Trigger{{
			EventID: "evt-recovery-" + suffix, Text: "查我的猫", ActorID: "u-a",
			ActorName: "甲", OccurredAt: now,
		}},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.Attention.SaveOpportunity(ctx, op); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Attention.GetOpportunity(ctx, op.ID)
	if err != nil || len(loaded.Triggers) != 1 || loaded.Triggers[0].Text != "查我的猫" {
		t.Fatalf("机会触发投影未持久化：%+v %v", loaded, err)
	}
	if ids, err := store.Attention.EventIDs(ctx, threadID); err != nil || len(ids) != 0 {
		t.Fatalf("未完成机会不应消费事件：%+v %v", ids, err)
	}
	claimed, ok, err := store.Attention.ClaimOpportunity(ctx, op.ID, now)
	if err != nil || !ok || claimed.Status != attention.StatusClaimed {
		t.Fatalf("机会领取失败：%+v %v %v", claimed, ok, err)
	}
	retried, err := store.Attention.RetryOpportunity(ctx, op.ID, "llm_retryable", now)
	if err != nil || retried.Status != attention.StatusRetryWait || retried.Attempts != 1 {
		t.Fatalf("机会退避状态错误：%+v %v", retried, err)
	}
	due, err := store.Attention.DueRetries(ctx, now.Add(time.Second), 10)
	if err != nil || len(due) == 0 {
		t.Fatalf("到期机会未返回：%+v %v", due, err)
	}
	if err := store.Attention.MarkOpportunity(ctx, op.ID, attention.StatusDead); err != nil {
		t.Fatal(err)
	}
	if ids, err := store.Attention.EventIDs(ctx, threadID); err != nil {
		t.Fatal(err)
	} else if _, ok := ids[op.EventIDs[0]]; !ok {
		t.Fatalf("dead 机会的事件应收口：%+v", ids)
	}

	proposal, err := (action.Proposal{
		ID: "act-recovery-" + suffix, IdempotencyKey: "recovery-" + suffix,
		ThreadID: threadID, Channel: event.ChannelLive, ActorID: "fish", Text: "在。",
	}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	act, _, err := store.Actions.Propose(ctx, proposal)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Actions.Authorize(ctx, act.ID, action.Decision{Allowed: true, Code: "ok"}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.Actions.ClaimSend(ctx, act.ID); err != nil || !ok {
		t.Fatalf("动作领取失败：%v %v", ok, err)
	}
	unknown, err := store.Actions.MarkFailure(ctx, act.ID, action.Failure{Code: "uncertain", Unknown: true})
	if err != nil || unknown.Status != action.StatusUnknown || unknown.Attempts != 1 {
		t.Fatalf("动作 unknown 状态错误：%+v %v", unknown, err)
	}
	resumed, err := store.Actions.Resume(ctx, action.ResumeCursor{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range resumed {
		found = found || item.ID == act.ID
	}
	if !found {
		t.Fatalf("unknown 动作应在 Resume 中核验：%+v", resumed)
	}
}

func TestPostgresPresenceScopedQueryIsolation(t *testing.T) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未配置 FISH_REFACTOR_DSN，跳过 PostgreSQL 集成测试")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	store, err := Open(ctx, dsn, 5*time.Second, PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	const (
		internalReason = "SYNTH_PG_INTERNAL_REASON_EF09"
		public         = "SYNTH_PG_PUBLIC_REASON_EF09"
	)
	now := time.Now().UTC().Add(1 * time.Hour)
	end := now.Add(-10 * time.Minute)
	gap, err := store.Self.RecordGap(ctx, self.PresenceInterval{
		Online: false, StartedAt: now.Add(-2 * time.Hour), LastSeenAt: end, EndedAt: &end,
		ReasonCode: "owner_injected", ReasonText: internalReason, PublicText: public,
		Source: "test", Confidence: 1, CreatedAt: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	cur, err := store.Self.OpenPresence(ctx, self.PresenceInterval{
		Online: true, StartedAt: now, LastSeenAt: now,
		ReasonCode: "resumed", ReasonText: internalReason, PublicText: public,
		Source: "test", Confidence: 1, CreatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}

	gotHiddenCur, err := store.Self.CurrentPresenceFor(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if gotHiddenCur.ID != cur.ID || gotHiddenCur.ReasonText != "" || gotHiddenCur.PublicText != public {
		t.Fatalf("未授权 SQL 查询不得返回 CurrentPresence ReasonText：%+v", gotHiddenCur)
	}
	gotVisibleCur, err := store.Self.CurrentPresenceFor(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if gotVisibleCur.ID != cur.ID || gotVisibleCur.ReasonText != internalReason {
		t.Fatalf("授权 SQL 查询应返回 CurrentPresence ReasonText：%+v", gotVisibleCur)
	}

	hiddenList, err := store.Self.ListPresenceFor(ctx, now.Add(-3*time.Hour), now.Add(time.Minute), 50, false)
	if err != nil {
		t.Fatal(err)
	}
	foundGapHidden := false
	for _, p := range hiddenList {
		if p.ReasonText != "" {
			t.Fatalf("未授权 SQL 列表查询不得返回任何 ReasonText：%+v", p)
		}
		if p.ID == gap.ID && p.PublicText == public {
			foundGapHidden = true
		}
	}
	if !foundGapHidden {
		t.Fatalf("未授权 SQL 列表查询应保留离线公开原因，未找到 gap=%d", gap.ID)
	}

	visibleList, err := store.Self.ListPresenceFor(ctx, now.Add(-3*time.Hour), now.Add(time.Minute), 50, true)
	if err != nil {
		t.Fatal(err)
	}
	foundGapVisible := false
	for _, p := range visibleList {
		if p.ID == gap.ID && p.ReasonText == internalReason {
			foundGapVisible = true
		}
	}
	if !foundGapVisible {
		t.Fatalf("授权 SQL 列表查询应返回 gap=%d 的 ReasonText", gap.ID)
	}
}
