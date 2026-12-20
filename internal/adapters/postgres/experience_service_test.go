package postgres_test

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

func openIsolatedPGForExperience(t *testing.T) (*pg.Store, *pg.ShadowStore, *pg.ExperienceService) {
	t.Helper()
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过原生 PG17 经历服务集成测试")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)

	admin, err := pg.Open(ctx, dsn, 5*time.Second, pg.PoolOptions{})
	if err != nil {
		t.Fatalf("连接测试库失败: %v", err)
	}
	t.Cleanup(func() { _ = admin.Close() })

	schema := "exp_svc_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if err := admin.DB.WithContext(ctx).Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatalf("创建隔离 schema 失败: %v", err)
	}
	t.Cleanup(func() {
		cleanCtx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		_ = admin.DB.WithContext(cleanCtx).Exec("DROP SCHEMA " + schema + " CASCADE").Error
	})

	sep := " "
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		if strings.Contains(dsn, "?") {
			sep = "&"
		} else {
			sep = "?"
		}
		dsn = dsn + sep + "search_path=" + schema + ",public"
	} else {
		dsn = dsn + " search_path=" + schema + ",public"
	}

	store, err := pg.Open(ctx, dsn, 5*time.Second, pg.PoolOptions{})
	if err != nil {
		t.Fatalf("打开隔离 schema 连接失败: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := pg.Migrate(ctx, store.DB); err != nil {
		t.Fatalf("首次迁移 0001..0015 失败: %v", err)
	}
	// 验证幂等迁移
	if err := pg.Migrate(ctx, store.DB); err != nil {
		t.Fatalf("重复迁移应幂等通过: %v", err)
	}

	shadow := pg.NewShadowStore(store.DB)
	return store, shadow, pg.NewExperienceService(shadow)
}

func makeUnitVector(idx int) []float32 {
	v := make([]float32, c.ExperienceEmbeddingDim)
	v[idx] = 1.0
	return v
}

func TestMigration0015SchemaAndIndexes(t *testing.T) {
	store, _, _ := openIsolatedPGForExperience(t)
	ctx := t.Context()

	var isNullable string
	if err := store.DB.WithContext(ctx).Raw(`
		SELECT is_nullable FROM information_schema.columns
		WHERE table_schema = current_schema()
		  AND table_name = 'cog_experience'
		  AND column_name = 'occurred_at'`).Row().Scan(&isNullable); err != nil {
		t.Fatalf("查询 occurred_at 列失败: %v", err)
	}
	if isNullable != "NO" {
		t.Fatalf("occurred_at 必须为 NOT NULL，实际 is_nullable=%s", isNullable)
	}

	wantIndexes := []string{
		"cog_exp_privacy_timeline",
		"cog_exp_person_recent",
		"cog_exp_body_trgm",
		"cog_exp_embedding_hnsw",
	}
	for _, idxName := range wantIndexes {
		var indexDef string
		if err := store.DB.WithContext(ctx).Raw(`
			SELECT indexdef FROM pg_indexes
			WHERE schemaname = current_schema()
			  AND tablename = 'cog_experience'
			  AND indexname = ?`, idxName).Row().Scan(&indexDef); err != nil {
			t.Fatalf("索引 %s 不存在: %v", idxName, err)
		}
		if !strings.Contains(indexDef, "status = 'active'") {
			t.Errorf("索引 %s 缺少 WHERE status = 'active' 局部过滤: %s", idxName, indexDef)
		}
		if idxName == "cog_exp_embedding_hnsw" && !strings.Contains(indexDef, "embedding IS NOT NULL") {
			t.Errorf("索引 %s 缺少 embedding IS NOT NULL 过滤: %s", idxName, indexDef)
		}
	}

	var appliedVersion int64
	if err := store.DB.WithContext(ctx).Raw("SELECT MAX(version) FROM refactor_schema_migrations").Row().Scan(&appliedVersion); err != nil {
		t.Fatalf("查询迁移版本失败: %v", err)
	}
	if appliedVersion < 15 {
		t.Fatalf("期望至少应用到迁移 15，实际 %d", appliedVersion)
	}
}

func TestExperienceServiceIngestIdempotencyWatermarkAndAntiEcho(t *testing.T) {
	store, shadow, svc := openIsolatedPGForExperience(t)
	ctx := t.Context()

	accA := p.Account{Channel: event.ChannelQQ, ExternalUserID: "synth-u-1"}
	t1 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	// 1. 入站写入（自动幂等创建 person_entity 与 person_channel_identity，且 allow_private_channel=false）
	res1, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID:            "exp-in-1",
		SourceEventID: "evt-in-1",
		SourceSeq:     10,
		OccurredAt:    t1,
		Original:      accA,
		Access:        p.Access{Scope: event.ScopePublic},
		IngestSource:  c.IngestInboundEvent,
		Body:          "今天在直播间聊到了合成测试鱼缸",
		Embedding:     []float32{}, // 空切片应写 NULL
	})
	if err != nil {
		t.Fatalf("入站写入失败: %v", err)
	}
	if !res1.Inserted {
		t.Fatal("首次写入 Inserted 应为 true")
	}
	if res1.Watermark.FastSeq != 10 || res1.Watermark.SafeSeq != 0 {
		t.Fatalf("首次水位线不符: %+v", res1.Watermark)
	}

	var allowPriv bool
	var embIsNull bool
	if err := store.DB.WithContext(ctx).Raw("SELECT allow_private_channel FROM person_channel_identity WHERE channel=? AND external_user_id=?", accA.Channel, accA.ExternalUserID).Row().Scan(&allowPriv); err != nil {
		t.Fatalf("查询身份表失败: %v", err)
	}
	if allowPriv {
		t.Fatal("自动创建的身份绝不可默认开启 allow_private_channel")
	}
	if err := store.DB.WithContext(ctx).Raw("SELECT embedding IS NULL FROM cog_experience WHERE id=?", "exp-in-1").Row().Scan(&embIsNull); err != nil {
		t.Fatalf("查询 embedding 失败: %v", err)
	}
	if !embIsNull {
		t.Fatal("空切片 embedding 应落库为 NULL")
	}

	// 2. 同内容重复投递幂等（不报错、不重复插入）
	dupRes, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID:            "exp-in-1",
		SourceEventID: "evt-in-1",
		SourceSeq:     10,
		OccurredAt:    t1,
		Original:      accA,
		Access:        p.Access{Scope: event.ScopePublic},
		IngestSource:  c.IngestInboundEvent,
		Body:          "今天在直播间聊到了合成测试鱼缸",
	})
	if err != nil {
		t.Fatalf("同内容重复投递应安全幂等，实际失败: %v", err)
	}
	if dupRes.Inserted || dupRes.Experience.ID != "exp-in-1" {
		t.Fatalf("重复投递结果不符: %+v", dupRes)
	}

	// 2b. 冲突内容重放（ID/Body/Access/Original/ReceiptID 冲突均返回 c.ErrConflict）
	otherAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "synth-u-other"}
	conflictReplays := []c.ExperienceIngestInput{
		{ID: "exp-in-1-diff-id", SourceEventID: "evt-in-1", SourceSeq: 10, OccurredAt: t1, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "今天在直播间聊到了合成测试鱼缸"},
		{ID: "exp-in-1", SourceEventID: "evt-in-1", SourceSeq: 10, OccurredAt: t1, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "被篡改的正文"},
		{ID: "exp-in-1", SourceEventID: "evt-in-1", SourceSeq: 10, OccurredAt: t1, Original: accA, Access: p.Access{Scope: event.ScopeRoom, ThreadID: "room-x", Channel: event.ChannelQQ}, IngestSource: c.IngestInboundEvent, Body: "今天在直播间聊到了合成测试鱼缸"},
		{ID: "exp-in-1", SourceEventID: "evt-in-1", SourceSeq: 10, OccurredAt: t1, Original: otherAcc, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "今天在直播间聊到了合成测试鱼缸"},
		{ID: "exp-in-1", SourceEventID: "evt-in-1", SourceSeq: 10, OccurredAt: t1, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestConfirmedAction, ReceiptID: "rcpt-conflict", Body: "今天在直播间聊到了合成测试鱼缸"},
	}
	for i, badReplay := range conflictReplays {
		if _, err := svc.IngestExperience(ctx, badReplay); !errors.Is(err, c.ErrConflict) {
			t.Errorf("冲突重放 #%d 期望返回 ErrConflict，实际: %v", i, err)
		}
	}

	// 2c. 不同事件复用已有 ID 返回 c.ErrConflict
	if _, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID:            "exp-in-1",
		SourceEventID: "evt-id-dup",
		SourceSeq:     11,
		OccurredAt:    t1,
		Original:      accA,
		Access:        p.Access{Scope: event.ScopePublic},
		IngestSource:  c.IngestInboundEvent,
		Body:          "复用旧ID",
	}); !errors.Is(err, c.ErrConflict) {
		t.Fatalf("ID 冲突期望返回 ErrConflict，实际: %v", err)
	}

	// 2d. 未绑定账号禁止传入非空 PersonID（包括 person:owner 或他人 PersonID），且不得残留任何身份行
	for _, tc := range []struct {
		name     string
		extUID   string
		personID string
	}{
		{"提权至owner", "synth-unbound-owner", p.OwnerID},
		{"静默合户至他人", "synth-unbound-hijack", res1.Experience.PersonID},
	} {
		unboundAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: tc.extUID}
		_, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
			ID:            "exp-" + tc.extUID,
			SourceEventID: "evt-" + tc.extUID,
			SourceSeq:     12,
			OccurredAt:    t1,
			Original:      unboundAcc,
			PersonID:      tc.personID,
			Access:        p.Access{Scope: event.ScopePublic},
			IngestSource:  c.IngestInboundEvent,
			Body:          "越权合户尝试",
		})
		if !errors.Is(err, c.ErrConflict) {
			t.Fatalf("%s 期望返回 ErrConflict，实际: %v", tc.name, err)
		}
		var cnt int
		if err := store.DB.WithContext(ctx).Raw("SELECT COUNT(*) FROM person_channel_identity WHERE channel=? AND external_user_id=?", unboundAcc.Channel, unboundAcc.ExternalUserID).Row().Scan(&cnt); err != nil {
			t.Fatalf("查询身份残留失败: %v", err)
		}
		if cnt != 0 {
			t.Fatalf("%s 拒绝后仍残留身份行 cnt=%d", tc.name, cnt)
		}
	}

	// 先由协调者推进 safe_seq=5，验证后续 IngestExperience 只推 fast_seq、不越权拉高 safe_seq
	if err := shadow.AdvanceSafeSeq(ctx, 5); err != nil {
		t.Fatalf("设置 safe_seq=5 失败: %v", err)
	}

	// 3. 回执写入（带 1024 维有效向量，跳跃 seq=20，safe_seq 保持 5）
	res2, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID:            "exp-out-2",
		SourceEventID: "evt-out-2",
		SourceSeq:     20,
		OccurredAt:    t1.Add(time.Minute),
		Original:      accA,
		Access:        p.Access{Scope: event.ScopePublic},
		IngestSource:  c.IngestConfirmedAction,
		ReceiptID:     "rcpt-verified-20",
		Body:          "已确认回复：合成鱼缸水温正常",
		Embedding:     makeUnitVector(3),
	})
	if err != nil {
		t.Fatalf("回执写入失败: %v", err)
	}
	if !res2.Inserted || res2.Watermark.FastSeq != 20 || res2.Watermark.SafeSeq != 5 {
		t.Fatalf("回执写入结果或水位线不符（safe_seq 不应被拉高）: %+v", res2)
	}

	// 4. 乱序较小 seq=15 写入不应使 fast_seq 回退、不改动 safe_seq，且不提升 allow_private_channel
	res3, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID:            "exp-in-3",
		SourceEventID: "evt-in-3",
		SourceSeq:     15,
		OccurredAt:    t1.Add(30 * time.Second),
		Original:      accA,
		Access:        p.Access{Scope: event.ScopePublic},
		IngestSource:  c.IngestInboundEvent,
		Body:          "乱序补录事件",
	})
	if err != nil {
		t.Fatalf("乱序写入失败: %v", err)
	}
	if res3.Watermark.FastSeq != 20 || res3.Watermark.SafeSeq != 5 {
		t.Fatalf("水位线异常: %+v", res3.Watermark)
	}
	if err := store.DB.WithContext(ctx).Raw("SELECT allow_private_channel FROM person_channel_identity WHERE channel=? AND external_user_id=?", accA.Channel, accA.ExternalUserID).Row().Scan(&allowPriv); err != nil {
		t.Fatalf("复核身份权限失败: %v", err)
	}
	if allowPriv {
		t.Fatal("既有身份的 allow_private_channel 被意外放大")
	}

	// 5. 反回声室拒写：草稿/自述/反思/摘要/l2_v3/空来源/无回执 confirmed_action
	badInputs := []c.ExperienceIngestInput{
		{ID: "bad-1", SourceEventID: "bad-evt-1", SourceSeq: 31, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: "draft", Body: "草稿"},
		{ID: "bad-2", SourceEventID: "bad-evt-2", SourceSeq: 32, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: "self_narrative", Body: "自述"},
		{ID: "bad-3", SourceEventID: "bad-evt-3", SourceSeq: 33, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: "reflection", Body: "反思"},
		{ID: "bad-4", SourceEventID: "bad-evt-4", SourceSeq: 34, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: "summary", Body: "摘要"},
		{ID: "bad-5", SourceEventID: "bad-evt-5", SourceSeq: 35, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: "l2_v3", Body: "冻结摘要"},
		{ID: "bad-6", SourceEventID: "bad-evt-6", SourceSeq: 36, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: "", Body: "空来源"},
		{ID: "bad-7", SourceEventID: "bad-evt-7", SourceSeq: 37, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestConfirmedAction, ReceiptID: "", Body: "缺回执"},
		{ID: "bad-8", SourceEventID: "bad-evt-8", SourceSeq: 38, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "全零向量", Embedding: make([]float32, c.ExperienceEmbeddingDim)},
	}
	for _, bad := range badInputs {
		if _, err := svc.IngestExperience(ctx, bad); err == nil {
			t.Errorf("非法输入 %s（source=%q）应当被拒绝", bad.ID, bad.IngestSource)
		}
	}

	// 6. 墓碑阻断：先建立墓碑，后写入同 source_event_id 必须拒绝
	if err := shadow.ApplyTombstone(ctx, c.RedactionTombstone{
		SourceEventID: "evt-tomb-blocked",
		OperatorID:    p.OwnerID,
		Operation:     c.PrivacyDelete,
		Reason:        c.PrivacyRequest,
		At:            t1.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("写入墓碑失败: %v", err)
	}
	_, err = svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID:            "exp-revive",
		SourceEventID: "evt-tomb-blocked",
		SourceSeq:     40,
		Original:      accA,
		Access:        p.Access{Scope: event.ScopePublic},
		IngestSource:  c.IngestInboundEvent,
		Body:          "试图复活被抹除事件",
	})
	if !errors.Is(err, c.ErrTombstoneBlocked) {
		t.Fatalf("墓碑阻断期望返回 ErrTombstoneBlocked，实际: %v", err)
	}
}

func TestExperienceServicePrivacyIsolationAndTombstoneRedaction(t *testing.T) {
	store, shadow, svc := openIsolatedPGForExperience(t)
	ctx := t.Context()

	accAlice := p.Account{Channel: event.ChannelDM, ExternalUserID: "synth-alice"}
	accBob := p.Account{Channel: event.ChannelLive, ExternalUserID: "synth-bob"}

	aliceID, err := shadow.ResolveOrCreate(ctx, accAlice)
	if err != nil {
		t.Fatalf("创建 Alice 身份失败: %v", err)
	}
	// 显式授权 Alice 的私聊通道
	aliceTrusted, err := shadow.Bind(ctx, p.Change{
		Account:  accAlice,
		Version:  aliceID.Version,
		At:       time.Unix(100, 0).UTC(),
		Operator: p.OwnerID,
		Reason:   "合成测试授权私聊",
	}, aliceID.PersonID, true)
	if err != nil {
		t.Fatalf("授权 Alice 私聊通道失败: %v", err)
	}

	bobID, err := shadow.ResolveOrCreate(ctx, accBob)
	if err != nil {
		t.Fatalf("创建 Bob 身份失败: %v", err)
	}

	base := time.Date(2026, 12, 20, 14, 0, 0, 0, time.UTC)

	// 写入 4 条不同隐私域经历
	records := []c.ExperienceIngestInput{
		{
			ID:            "exp-pub",
			SourceEventID: "evt-pub",
			SourceSeq:     101,
			OccurredAt:    base,
			Original:      accBob,
			Access:        p.Access{Scope: event.ScopePublic},
			IngestSource:  c.IngestInboundEvent,
			Body:          "公开讨论：珊瑚与海藻_100%",
		},
		{
			ID:            "exp-room-1",
			SourceEventID: "evt-room-1",
			SourceSeq:     102,
			OccurredAt:    base.Add(time.Minute),
			Original:      accBob,
			Access:        p.Access{Scope: event.ScopeRoom, ThreadID: "room-A", Channel: event.ChannelLive},
			IngestSource:  c.IngestInboundEvent,
			Body:          "房间A专属话题：珊瑚礁灯光",
		},
		{
			ID:            "exp-priv-alice",
			SourceEventID: "evt-priv-alice",
			SourceSeq:     103,
			OccurredAt:    base.Add(2 * time.Minute),
			Original:      accAlice,
			Access:        p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: aliceTrusted.PersonID},
			IngestSource:  c.IngestInboundEvent,
			Body:          "私聊秘密：Alice 的专属计划与珊瑚",
			Embedding:     makeUnitVector(7),
		},
		{
			ID:            "exp-retract-target",
			SourceEventID: "evt-retract-target",
			SourceSeq:     104,
			OccurredAt:    base.Add(3 * time.Minute),
			Original:      accBob,
			Access:        p.Access{Scope: event.ScopePublic},
			IngestSource:  c.IngestInboundEvent,
			Body:          "待撤回的公开误报：珊瑚",
			Embedding:     makeUnitVector(9),
		},
	}
	for _, rec := range records {
		if _, err := svc.IngestExperience(ctx, rec); err != nil {
			t.Fatalf("写入 %s 失败: %v", rec.ID, err)
		}
	}

	// 1. 公开受众只能看到 public，绝不能看到 room 与 user_private
	pubAudience := p.Audience{Account: accBob, PersonID: bobID.PersonID}
	gotPub, err := svc.QueryExperiences(ctx, c.ExperienceQuery{Audience: pubAudience, Text: "珊瑚"})
	if err != nil {
		t.Fatalf("公开查询失败: %v", err)
	}
	if len(gotPub) != 2 || gotPub[0].ID != "exp-retract-target" || gotPub[1].ID != "exp-pub" {
		t.Fatalf("公开受众查询结果越界或排序错误: %+v", gotPub)
	}

	// 验证通配符转义：查询 "_100%" 只命中含字面 "_100%" 的 exp-pub
	gotEscaped, err := svc.QueryExperiences(ctx, c.ExperienceQuery{Audience: pubAudience, Text: "_100%"})
	if err != nil {
		t.Fatalf("通配符转义查询失败: %v", err)
	}
	if len(gotEscaped) != 1 || gotEscaped[0].ID != "exp-pub" {
		t.Fatalf("通配符转义结果不符: %+v", gotEscaped)
	}

	// 2. 同房间受众可见 room-A + public，不可见 user_private
	roomAAudience := p.Audience{Account: accBob, PersonID: bobID.PersonID, ThreadID: "room-A"}
	gotRoomA, err := svc.QueryExperiences(ctx, c.ExperienceQuery{Audience: roomAAudience, ThreadID: "room-A"})
	if err != nil {
		t.Fatalf("房间A查询失败: %v", err)
	}
	if len(gotRoomA) != 1 || gotRoomA[0].ID != "exp-room-1" {
		t.Fatalf("房间A查询结果不符: %+v", gotRoomA)
	}

	// 不同房间看不到 room-A
	roomBAudience := p.Audience{Account: accBob, PersonID: bobID.PersonID, ThreadID: "room-B"}
	gotRoomB, err := svc.QueryExperiences(ctx, c.ExperienceQuery{Audience: roomBAudience, ThreadID: "room-A"})
	if err != nil {
		t.Fatalf("房间B查询失败: %v", err)
	}
	if len(gotRoomB) != 0 {
		t.Fatalf("房间B不应看到房间A数据: %+v", gotRoomB)
	}

	// 3. Alice 授权私聊受众可见自己的 user_private，未开启 IsPrivate 或冒充受众不可见
	alicePrivAudience := p.Audience{
		Account:             accAlice,
		PersonID:            aliceTrusted.PersonID,
		ThreadID:            "dm-alice",
		IsPrivate:           true,
		AllowPrivateChannel: true,
	}
	gotAlice, err := svc.QueryExperiences(ctx, c.ExperienceQuery{
		Audience: alicePrivAudience,
		PersonID: aliceTrusted.PersonID,
		Since:    base.Add(90 * time.Second),
		Until:    base.Add(150 * time.Second),
	})
	if err != nil {
		t.Fatalf("Alice 私聊查询失败: %v", err)
	}
	if len(gotAlice) != 1 || gotAlice[0].ID != "exp-priv-alice" {
		t.Fatalf("Alice 私聊查询结果不符: %+v", gotAlice)
	}

	// 即使调用方伪造 Bob 的 AllowPrivateChannel=true + OwnerPersonID=Alice，数据库层也会因 person_channel_identity 校验拒绝
	forgedAudience := p.Audience{
		Account:             accBob,
		PersonID:            aliceTrusted.PersonID,
		IsPrivate:           true,
		AllowPrivateChannel: true,
	}
	gotForged, err := svc.QueryExperiences(ctx, c.ExperienceQuery{Audience: forgedAudience, PersonID: aliceTrusted.PersonID})
	if err != nil {
		t.Fatalf("伪造受众查询失败: %v", err)
	}
	if len(gotForged) != 0 {
		t.Fatalf("跨用户伪造受众发生了隐私泄露: %+v", gotForged)
	}

	// 4. 抹除验证：Retract（retracted）与 PrivacyDelete（redacted）后，body=''、embedding=NULL 且查询绝不返回
	if err := svc.ApplyTombstone(ctx, c.RedactionTombstone{
		SourceEventID: "evt-retract-target",
		OperatorID:    p.OwnerID,
		Operation:     c.Retract,
		Reason:        c.Correction,
		At:            base.Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("Retract 抹除失败: %v", err)
	}
	if err := svc.ApplyTombstone(ctx, c.RedactionTombstone{
		SourceEventID: "evt-priv-alice",
		OperatorID:    p.OwnerID,
		Operation:     c.PrivacyDelete,
		Reason:        c.PrivacyRequest,
		At:            base.Add(6 * time.Minute),
	}); err != nil {
		t.Fatalf("PrivacyDelete 抹除失败: %v", err)
	}

	for _, tc := range []struct {
		id     string
		status string
	}{
		{"exp-retract-target", "retracted"},
		{"exp-priv-alice", "redacted"},
	} {
		var status, body string
		var embNull bool
		if err := store.DB.WithContext(ctx).Raw("SELECT status, body, embedding IS NULL FROM cog_experience WHERE id=?", tc.id).Row().Scan(&status, &body, &embNull); err != nil {
			t.Fatalf("检查抹除行 %s 失败: %v", tc.id, err)
		}
		if status != tc.status || body != "" || !embNull {
			t.Fatalf("抹除行 %s 状态异常: status=%s body=%q embNull=%v", tc.id, status, body, embNull)
		}
	}

	gotPubAfter, err := svc.QueryExperiences(ctx, c.ExperienceQuery{Audience: pubAudience, Text: "珊瑚"})
	if err != nil {
		t.Fatalf("抹除后公开查询失败: %v", err)
	}
	if len(gotPubAfter) != 1 || gotPubAfter[0].ID != "exp-pub" {
		t.Fatalf("retracted 条目仍被返回: %+v", gotPubAfter)
	}

	gotAliceAfter, err := svc.QueryExperiences(ctx, c.ExperienceQuery{Audience: alicePrivAudience, PersonID: aliceTrusted.PersonID})
	if err != nil {
		t.Fatalf("抹除后私聊查询失败: %v", err)
	}
	if len(gotAliceAfter) != 0 {
		t.Fatalf("redacted 条目仍被返回: %+v", gotAliceAfter)
	}
	if _, err := shadow.Experience(ctx, "exp-retract-target", pubAudience); err == nil {
		t.Fatal("retracted 条目经 Experience() 仍可见")
	}
	if _, err := shadow.Experience(ctx, "exp-priv-alice", alicePrivAudience); err == nil {
		t.Fatal("redacted 条目经 Experience() 仍可见")
	}

	// 5. system 作用域隔离：仅授权的主人私聊可见，普通用户与伪造受众不可见
	accOwner := p.Account{Channel: event.ChannelDM, ExternalUserID: "synth-owner"}
	ownerInit, err := shadow.ResolveOrCreate(ctx, accOwner)
	if err != nil {
		t.Fatalf("创建主人测试账号失败: %v", err)
	}
	ownerBound, err := shadow.Bind(ctx, p.Change{
		Account:  accOwner,
		Version:  ownerInit.Version,
		At:       time.Unix(101, 0).UTC(),
		Operator: p.OwnerID,
		Reason:   "合成测试绑定主人",
	}, p.OwnerID, true)
	if err != nil {
		t.Fatalf("绑定主人测试账号失败: %v", err)
	}
	if _, err := svc.IngestExperience(ctx, c.ExperienceIngestInput{
		ID:            "exp-sys-owner",
		SourceEventID: "evt-sys-owner",
		SourceSeq:     105,
		OccurredAt:    base.Add(7 * time.Minute),
		Original:      accOwner,
		Access:        p.Access{Scope: event.ScopeSystem, OwnerPersonID: p.OwnerID},
		IngestSource:  c.IngestInboundEvent,
		SourceType:    c.OwnerDirect,
		Body:          "系统级内部观察记录",
	}); err != nil {
		t.Fatalf("写入 system 经历失败: %v", err)
	}
	forgedOwner := p.Audience{Account: accBob, PersonID: p.OwnerID, IsPrivate: true, AllowPrivateChannel: true}
	gotForgedSys, err := svc.QueryExperiences(ctx, c.ExperienceQuery{Audience: forgedOwner, PersonID: p.OwnerID})
	if err != nil {
		t.Fatalf("伪造主人查询失败: %v", err)
	}
	if len(gotForgedSys) != 0 {
		t.Fatalf("伪造主人受众不应看到 system 记录: %+v", gotForgedSys)
	}
	ownerAud := p.Audience{Account: ownerBound.Account, PersonID: p.OwnerID, IsPrivate: true, AllowPrivateChannel: true}
	gotOwnerSys, err := svc.QueryExperiences(ctx, c.ExperienceQuery{Audience: ownerAud, PersonID: p.OwnerID})
	if err != nil {
		t.Fatalf("主人查询 system 失败: %v", err)
	}
	if len(gotOwnerSys) != 1 || gotOwnerSys[0].ID != "exp-sys-owner" {
		t.Fatalf("主人查询 system 结果不符: %+v", gotOwnerSys)
	}
}
