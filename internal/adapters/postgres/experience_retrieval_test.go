package postgres_test

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

func TestPG17PendingShadowEmbeddingsRotate(t *testing.T) {
	_, shadow, svc := openIsolatedPGForExperience(t)
	ctx := t.Context()
	acc := p.Account{Channel: event.ChannelLive, ExternalUserID: "rotation"}
	if _, err := shadow.ResolveOrCreate(ctx, acc); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 3; i++ {
		id := fmt.Sprintf("rotate-%d", i)
		_, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{ID: id, SourceEventID: id, SourceSeq: int64(i), OccurredAt: time.Now().Add(-time.Hour), Original: acc, Access: p.Access{Scope: event.ScopeRoom, Channel: acc.Channel, ThreadID: "live:rotation"}, IngestSource: c.IngestInboundEvent, Body: "待回填"})
		if err != nil {
			t.Fatal(err)
		}
	}
	// 首批不回填，模拟连续失败。下一轮仍须看到尾项，之后还须重访首项。
	for _, want := range []string{"rotate-1", "rotate-3", "rotate-1"} {
		refs, err := shadow.PendingShadowEmbeddings(ctx, 2)
		if err != nil || len(refs) == 0 || len(refs) > 2 || refs[0].ID != want {
			t.Fatalf("期望 %s，得到 %v，错误 %v", want, refs, err)
		}
	}
}

func TestPG17RecallExperiencesHybridShortWordAndZeroNaN(t *testing.T) {
	_, shadow, svc := openIsolatedPGForExperience(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	acc := p.Account{Channel: event.ChannelLive, ExternalUserID: "u_live_hyb"}
	ident, err := shadow.ResolveOrCreate(ctx, acc)
	if err != nil {
		t.Fatalf("创建身份失败: %v", err)
	}
	roomAccess := p.Access{Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:hyb"}
	pubAud := p.Audience{Account: acc, PersonID: ident.PersonID, ThreadID: "live:hyb"}

	// 写入：1 条带向量且较新的短词经历、1 条无向量较老的短词经历、1 条纯向量语义匹配经历、1 条无关经历
	entries := []c.ExperienceIngestInput{
		{
			ID: "exp-hyb-old", SourceEventID: "ev-hyb-1", SourceSeq: 1,
			OccurredAt: now.Add(-14 * 24 * time.Hour), Original: acc, Access: roomAccess,
			IngestSource: c.IngestInboundEvent, Body: "两周前我们聊过猫粮",
		},
		{
			ID: "exp-hyb-new", SourceEventID: "ev-hyb-2", SourceSeq: 2,
			OccurredAt: now.Add(-1 * time.Hour), Original: acc, Access: roomAccess,
			IngestSource: c.IngestInboundEvent, Body: "刚才有只橘猫路过", Embedding: makeUnitVector(0),
		},
		{
			ID: "exp-hyb-vec", SourceEventID: "ev-hyb-3", SourceSeq: 3,
			OccurredAt: now.Add(-2 * time.Hour), Original: acc, Access: roomAccess,
			IngestSource: c.IngestInboundEvent, Body: "今天吃了日式豚骨拉面", Embedding: makeUnitVector(1),
		},
		{
			ID: "exp-hyb-other", SourceEventID: "ev-hyb-4", SourceSeq: 4,
			OccurredAt: now.Add(-30 * time.Minute), Original: acc, Access: roomAccess,
			IngestSource: c.IngestInboundEvent, Body: "天气真不错",
		},
	}
	for _, in := range entries {
		if _, err := svc.IngestExperience(ctx, in); err != nil {
			t.Fatalf("写入经历 %s 失败: %v", in.ID, err)
		}
	}

	// 1. 中文 1 字短词召回（无查询向量 -> 优雅降级纯文本 + 时间衰减，绝无 NaN）
	shortHits, err := shadow.RecallExperiences(ctx, pubAud, c.RecallQuery{
		Query: "猫", Limit: 5, Now: now,
	})
	if err != nil {
		t.Fatalf("中文短词召回失败: %v", err)
	}
	if len(shortHits) != 2 {
		t.Fatalf("中文 1 字短词应命中 2 条，实际 %d: %+v", len(shortHits), shortHits)
	}
	if shortHits[0].Experience.ID != "exp-hyb-new" || shortHits[1].Experience.ID != "exp-hyb-old" {
		t.Fatalf("时间衰减排序应让较新经历排在前面，实际: %s, %s", shortHits[0].Experience.ID, shortHits[1].Experience.ID)
	}
	for _, h := range shortHits {
		if math.IsNaN(h.Score) || math.IsInf(h.Score, 0) || h.Score <= 0 || math.IsNaN(h.DecayFactor) {
			t.Fatalf("得分不应为 NaN/Inf 或非正: %+v", h)
		}
	}

	// 2. ILIKE 通配符注入防护：查询 "%" 或 "_" 不得误命中无关条目
	for _, bad := range []string{"%", "_", `\%`} {
		hits, err := shadow.RecallExperiences(ctx, pubAud, c.RecallQuery{Query: bad, Limit: 5, Now: now})
		if err != nil {
			t.Fatalf("通配符查询 %q 失败: %v", bad, err)
		}
		if len(hits) != 0 {
			t.Fatalf("通配符 %q 不得误匹配普通正文，实际命中 %d 条", bad, len(hits))
		}
	}

	// 3. 混合检索（文本 + 1024 维向量融合）
	hybridHits, err := shadow.RecallExperiences(ctx, pubAud, c.RecallQuery{
		Query: "猫", Embedding: makeUnitVector(1), Limit: 5, Now: now,
	})
	if err != nil {
		t.Fatalf("混合检索失败: %v", err)
	}
	if len(hybridHits) < 2 {
		t.Fatalf("混合检索应同时召回向量与文本命中，实际 %d", len(hybridHits))
	}
	seenIDs := map[string]bool{}
	for _, h := range hybridHits {
		seenIDs[h.Experience.ID] = true
		if math.IsNaN(h.Score) || math.IsInf(h.Score, 0) || math.IsNaN(h.VectorScore) || math.IsNaN(h.TextScore) {
			t.Fatalf("混合检索得分出现 NaN/Inf: %+v", h)
		}
	}
	if !seenIDs["exp-hyb-vec"] || !seenIDs["exp-hyb-new"] {
		t.Fatalf("混合检索应包含向量命中 exp-hyb-vec 与文本命中 exp-hyb-new: %+v", seenIDs)
	}

	// 4. 非法查询向量拒绝（零范数 / 错维度）
	if _, err := shadow.RecallExperiences(ctx, pubAud, c.RecallQuery{
		Query: "猫", Embedding: make([]float32, c.ExperienceEmbeddingDim), Now: now,
	}); !errors.Is(err, c.ErrInvalidEmbedding) {
		t.Fatalf("全零向量应返回 ErrInvalidEmbedding，实际: %v", err)
	}
}

func TestPG17RecallPrivacyPushdownAndTombstone(t *testing.T) {
	_, shadow, svc := openIsolatedPGForExperience(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	pubAcc := p.Account{Channel: event.ChannelLive, ExternalUserID: "u_pub_pd"}
	dmAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "u_dm_pd"}
	otherRoomAcc := p.Account{Channel: event.ChannelLive, ExternalUserID: "u_other_room"}

	pubIdent, err := shadow.ResolveOrCreate(ctx, pubAcc)
	if err != nil {
		t.Fatal(err)
	}
	dmIdent, err := shadow.ResolveOrCreate(ctx, dmAcc)
	if err != nil {
		t.Fatal(err)
	}
	dmIdent, err = shadow.Bind(ctx, p.Change{
		Account: dmAcc, Version: dmIdent.Version, Operator: p.OwnerID, Reason: "allow_dm", At: now,
	}, dmIdent.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.ResolveOrCreate(ctx, otherRoomAcc); err != nil {
		t.Fatal(err)
	}

	// 写入 25 条私聊高分命中条目（超过 Top-20 候选池！）以验证隐私真正下推至 CTE 内部
	var seq int64 = 1
	for i := 0; i < 25; i++ {
		if _, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
			ID: fmt.Sprintf("exp-dm-flood-%d", i), SourceEventID: fmt.Sprintf("ev-dm-flood-%d", i), SourceSeq: seq,
			OccurredAt:   now.Add(-time.Duration(i) * time.Minute),
			Original:     dmAcc,
			Access:       p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: dmIdent.PersonID},
			IngestSource: c.IngestInboundEvent,
			Body:         fmt.Sprintf("私聊星辉机密第%d条", i),
			Embedding:    makeUnitVector(2),
		}); err != nil {
			t.Fatalf("写入私聊干扰条目失败: %v", err)
		}
		seq++
	}

	// 写入 1 条跨房经历（房间 B）
	if _, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-room-b", SourceEventID: "ev-room-b", SourceSeq: seq,
		OccurredAt: now.Add(-1 * time.Minute), Original: otherRoomAcc,
		Access:       p.Access{Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:room-b"},
		IngestSource: c.IngestInboundEvent, Body: "房间B的星辉讨论", Embedding: makeUnitVector(2),
	}); err != nil {
		t.Fatal(err)
	}
	seq++

	// 写入 1 条房间 A 较老的可见经历，以及 1 条将被抹除的房间 A 经历
	if _, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-room-a-ok", SourceEventID: "ev-room-a-ok", SourceSeq: seq,
		OccurredAt: now.Add(-24 * time.Hour), Original: pubAcc,
		Access:       p.Access{Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:room-a"},
		IngestSource: c.IngestInboundEvent, Body: "房间A的星辉约定", Embedding: makeUnitVector(2),
	}); err != nil {
		t.Fatal(err)
	}
	seq++

	if _, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-room-a-del", SourceEventID: "ev-room-a-del", SourceSeq: seq,
		OccurredAt: now.Add(-2 * time.Minute), Original: pubAcc,
		Access:       p.Access{Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:room-a"},
		IngestSource: c.IngestInboundEvent, Body: "房间A将被抹除的星辉", Embedding: makeUnitVector(2),
	}); err != nil {
		t.Fatal(err)
	}

	// 对 exp-room-a-del 应用隐私抹除墓碑
	if err := svc.ApplyTombstone(ctx, c.RedactionTombstone{
		SourceEventID: "ev-room-a-del", OperatorID: p.OwnerID,
		Operation: c.PrivacyDelete, Reason: c.PrivacyRequest, At: now,
	}); err != nil {
		t.Fatalf("应用墓碑失败: %v", err)
	}

	// 公开房间 A 受众执行混合检索：必须召回 exp-room-a-ok，绝不能被 25 条私聊挤出，绝不能返回私聊/跨房/抹除条目
	roomAAud := p.Audience{Account: pubAcc, PersonID: pubIdent.PersonID, ThreadID: "live:room-a"}
	hits, err := shadow.RecallExperiences(ctx, roomAAud, c.RecallQuery{
		Query: "星辉", Embedding: makeUnitVector(2), Limit: 8, Now: now,
	})
	if err != nil {
		t.Fatalf("公开房间混合检索失败: %v", err)
	}
	if len(hits) != 1 || hits[0].Experience.ID != "exp-room-a-ok" {
		t.Fatalf("隐私下推校验失败：期望仅命中 exp-room-a-ok，实际 %d 条: %+v", len(hits), hits)
	}

	// 授权私聊本人可见自己的私聊条目（上限截断 8 条）
	dmAud := p.Audience{
		Account: dmAcc, PersonID: dmIdent.PersonID, ThreadID: "dm:u_dm_pd",
		IsPrivate: true, AllowPrivateChannel: true,
	}
	dmHits, err := shadow.RecallExperiences(ctx, dmAud, c.RecallQuery{
		Query: "星辉", Embedding: makeUnitVector(2), Limit: 20, Now: now, // 超上限应截断为 8
	})
	if err != nil {
		t.Fatalf("授权私聊混合检索失败: %v", err)
	}
	if len(dmHits) != c.MaxRecallLimit {
		t.Fatalf("RecallQuery 上限应严格为 %d，实际 %d", c.MaxRecallLimit, len(dmHits))
	}
}

func TestPG17PersonContextAndRecentTimeline(t *testing.T) {
	_, shadow, svc := openIsolatedPGForExperience(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	// 账号 A 同时有直播间公开经历和私聊经历；账号 B 仅有私聊经历
	liveAccA := p.Account{Channel: event.ChannelLive, ExternalUserID: "alice_handle"}
	dmAccA := p.Account{Channel: event.ChannelDM, ExternalUserID: "alice_dm"}
	dmAccB := p.Account{Channel: event.ChannelDM, ExternalUserID: "bob_secret"}

	identA, err := shadow.ResolveOrCreate(ctx, liveAccA)
	if err != nil {
		t.Fatal(err)
	}
	identDmA, err := shadow.ResolveOrCreate(ctx, dmAccA)
	if err != nil {
		t.Fatal(err)
	}
	// 将 dmAccA 合并绑定到 identA.PersonID 并授权私聊
	identDmA, err = shadow.Bind(ctx, p.Change{
		Account: dmAccA, Version: identDmA.Version, Operator: p.OwnerID, Reason: "merge_alice", At: now,
	}, identA.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}
	identB, err := shadow.ResolveOrCreate(ctx, dmAccB)
	if err != nil {
		t.Fatal(err)
	}
	identB, err = shadow.Bind(ctx, p.Change{
		Account: dmAccB, Version: identB.Version, Operator: p.OwnerID, Reason: "allow_bob_dm", At: now,
	}, identB.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}

	// 保存 Alice 的敏感关系快照
	relA, err := shadow.Relationship(ctx, identA.PersonID)
	if err != nil {
		t.Fatal(err)
	}
	relA.TrustBoundary = "私密信任边界"
	relA.InteractionStyle = "熟客温和"
	relA.SharedTopics = []string{"私聊心事"}
	relA.LastSeenByChannel = map[event.Channel]time.Time{
		event.ChannelLive: now.Add(-10 * time.Minute),
		event.ChannelDM:   now.Add(-5 * time.Minute),
	}
	if err := shadow.SaveRelationship(ctx, relA); err != nil {
		t.Fatal(err)
	}

	// 写入经历
	if _, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-a-pub", SourceEventID: "ev-a-pub", SourceSeq: 1,
		OccurredAt: now.Add(-20 * time.Minute), Original: liveAccA,
		Access:       p.Access{Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:ctx"},
		IngestSource: c.IngestInboundEvent, Body: "Alice在直播间打招呼",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-a-dm", SourceEventID: "ev-a-dm", SourceSeq: 2,
		OccurredAt: now.Add(-5 * time.Minute), Original: dmAccA,
		Access:       p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: identA.PersonID},
		IngestSource: c.IngestInboundEvent, Body: "Alice的私聊秘密",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-b-dm", SourceEventID: "ev-b-dm", SourceSeq: 3,
		OccurredAt: now.Add(-3 * time.Minute), Original: dmAccB,
		Access:       p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: identB.PersonID},
		IngestSource: c.IngestInboundEvent, Body: "Bob的纯私聊秘密",
	}); err != nil {
		t.Fatal(err)
	}

	pubAud := p.Audience{
		Account: liveAccA, PersonID: identA.PersonID, ThreadID: "live:ctx",
		IsPrivate: false, AllowPrivateChannel: false,
	}

	// 1. 公开场合查纯私聊用户 Bob：必须返回 Found=false，不泄露其存在
	bobRes, err := shadow.PersonContext(ctx, pubAud, c.PersonContextQuery{NameOrHandle: "bob_secret"})
	if err != nil {
		t.Fatalf("公开查询 Bob 失败: %v", err)
	}
	if bobRes.Found || len(bobRes.RecentExperiences) != 0 {
		t.Fatalf("公开场合严禁暴露纯私聊人物: %+v", bobRes)
	}

	// 1b. [F1 反例] 公开场合用已合并到同一主体的私聊账号 "alice_dm" 查询：必须返回 Found=false，绝不泄露跨通道账号关联
	aliceDMByHandle, err := shadow.PersonContext(ctx, pubAud, c.PersonContextQuery{NameOrHandle: "alice_dm"})
	if err != nil {
		t.Fatalf("公开查询 alice_dm 失败: %v", err)
	}
	if aliceDMByHandle.Found || len(aliceDMByHandle.RecentExperiences) != 0 {
		t.Fatalf("公开场合严禁通过私聊账号 alice_dm 暴露跨通道主体关联: %+v", aliceDMByHandle)
	}

	// 2. 公开场合查 Alice：只返回公开经历，且裁剪敏感关系字段和 dm 通道
	alicePub, err := shadow.PersonContext(ctx, pubAud, c.PersonContextQuery{NameOrHandle: "alice_handle"})
	if err != nil {
		t.Fatalf("公开查询 Alice 失败: %v", err)
	}
	if !alicePub.Found || len(alicePub.RecentExperiences) != 1 || alicePub.RecentExperiences[0].ID != "exp-a-pub" {
		t.Fatalf("公开查询 Alice 应仅返回公开经历: %+v", alicePub)
	}
	if alicePub.Relationship.TrustBoundary != "" || alicePub.Relationship.InteractionStyle != "" || len(alicePub.Relationship.SharedTopics) != 0 {
		t.Fatalf("公开场合必须裁剪私域关系字段: %+v", alicePub.Relationship)
	}
	if _, leakedDM := alicePub.Relationship.LastSeenByChannel[event.ChannelDM]; leakedDM {
		t.Fatalf("公开场合不得暴露 DM 活跃通道: %+v", alicePub.Relationship.LastSeenByChannel)
	}

	// 3. 授权私聊本人查 Alice：方案 C 允许承接本人参与的直播间经历
	aliceDMAud := p.Audience{
		Account: dmAccA, PersonID: identDmA.PersonID, ThreadID: "dm:alice",
		IsPrivate: true, AllowPrivateChannel: true,
	}
	dmTimeline, err := shadow.RecentTimeline(ctx, aliceDMAud, c.TimelineQuery{ThreadID: aliceDMAud.ThreadID, Hours: 1, Now: now})
	if err != nil || len(dmTimeline) != 1 || dmTimeline[0].ID != "exp-a-dm" {
		t.Fatalf("私聊线程时间线错误 %v %v", dmTimeline, err)
	}
	alicePriv, err := shadow.PersonContext(ctx, aliceDMAud, c.PersonContextQuery{PersonID: identA.PersonID})
	if err != nil {
		t.Fatalf("私聊查询 Alice 失败: %v", err)
	}
	if !alicePriv.Found || alicePriv.Relationship.TrustBoundary != "私密信任边界" || len(alicePriv.RecentExperiences) != 2 || alicePriv.RecentExperiences[1].ID != "exp-a-pub" || alicePriv.RecentExperiences[0].ID != "exp-a-dm" {
		t.Fatalf("授权私聊查询应返回完整关系与私聊经历: %+v", alicePriv)
	}

	// 4. RecentTimeline：公开房间仅返回房间内可见经历，且遵守时间窗
	timeline, err := shadow.RecentTimeline(ctx, pubAud, c.TimelineQuery{
		ThreadID: "live:ctx", Hours: 1, Limit: 8, Now: now,
	})
	if err != nil {
		t.Fatalf("RecentTimeline 失败: %v", err)
	}
	if len(timeline) != 1 || timeline[0].ID != "exp-a-pub" {
		t.Fatalf("RecentTimeline 应仅返回房间内可见经历: %+v", timeline)
	}
}

func TestA2TimelineFallback(t *testing.T) {
	store, shadow, _ := openIsolatedPGForExperience(t)
	ctx := t.Context()
	now := time.Now().UTC()
	if err := shadow.EnsureOwnerPrivateTrust(ctx, event.ChannelQQ, []string{"owner"}); err != nil {
		t.Fatal(err)
	}
	acc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "owner"}
	who, ok, err := shadow.LookupIdentity(ctx, acc)
	if err != nil || !ok || !who.AllowPrivateChannel {
		t.Fatal(who, err)
	}
	u := p.Audience{Account: acc, PersonID: who.PersonID, ThreadID: "qq:x:private:owner", IsPrivate: true, AllowPrivateChannel: true}
	for _, actor := range []string{"owner", "other"} {
		if err := store.DB.Exec("INSERT INTO event_log(id,dedupe_key,channel,thread_id,actor_id,kind,text,scope,occurred_at) VALUES (?,?,?,?,?,?,?,?,?)", actor, actor, u.Channel, u.ThreadID, actor, event.KindMessage, "合成消息", event.ScopeUserPrivate, now.Add(-time.Minute)).Error; err != nil {
			t.Fatal(err)
		}
	}
	q := c.TimelineQuery{ThreadID: u.ThreadID, Now: now, Hours: 1}
	got, err := shadow.RecentTimeline(ctx, u, q)
	if err != nil || len(got) != 1 || got[0].SourceEventID != "owner" {
		t.Fatal(got, err)
	}
	if err := store.DB.Exec("UPDATE person_channel_identity SET allow_private_channel=false WHERE external_user_id='owner'").Error; err != nil {
		t.Fatal(err)
	}
	if got, err := shadow.RecentTimeline(ctx, u, q); err != nil || len(got) != 0 {
		t.Fatal(got, err)
	}
}

func TestA2PrivateGrowthTrust(t *testing.T) {
	store, shadow, svc := openIsolatedPGForExperience(t)
	ctx := t.Context()
	now := time.Now().UTC()
	for idx, ch := range []event.Channel{event.ChannelQQ, event.ChannelDM} {
		for j, actor := range []string{"owner", "stranger"} {
			acc := p.Account{Channel: ch, ExternalUserID: actor}
			who, err := shadow.ResolveOrCreate(ctx, acc)
			if err != nil {
				t.Fatal(err)
			}
			seq := int64(idx*2 + j + 1)
			key := fmt.Sprintf("growth-%d", seq)
			if _, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{ID: key, SourceEventID: "src-" + key, SourceSeq: seq, OccurredAt: now.Add(-7 * time.Hour), Original: acc, Access: p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: who.PersonID}, IngestSource: c.IngestInboundEvent, Body: actor}); err != nil {
				t.Fatal(err)
			}
		}
		for range 2 {
			if err := shadow.EnsureOwnerPrivateTrust(ctx, ch, []string{"owner"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	got, err := pg.NewGrowthStore(store.DB).PollGrowthTriggers(ctx, now, 6*time.Hour, 10)
	if err != nil || len(got) != 2 {
		t.Fatal(got, err)
	}
	for _, tr := range got {
		if tr.RawPayload != "owner" || tr.Scope != event.ScopeUserPrivate {
			t.Fatal(tr)
		}
	}
}
