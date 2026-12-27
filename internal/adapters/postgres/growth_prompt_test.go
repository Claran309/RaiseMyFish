package postgres_test

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/contextproviders"
)

func TestPG17GrowthPromptSnapshotScopeAndPrivacyInvalidation(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	simCtx := pg.WithSimNow(ctx, now)

	// 1. 建立两位授权私聊用户（阿哲、烤冷面）与主人账号
	azheAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "gp_azhe"}
	laodanAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "gp_laodan"}
	azheLiveAcc := p.Account{Channel: event.ChannelLive, ExternalUserID: "gp_azhe_live"}
	ownerAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "gp_owner"}

	azhe, err := shadow.ResolveOrCreate(ctx, azheAcc)
	if err != nil {
		t.Fatal(err)
	}
	azhe, err = shadow.Bind(ctx, p.Change{Account: azheAcc, Version: azhe.Version, Operator: p.OwnerID, Reason: "授权私聊", At: now}, azhe.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}
	azheLive, err := shadow.ResolveOrCreate(ctx, azheLiveAcc)
	if err != nil {
		t.Fatal(err)
	}
	azheLive, err = shadow.Bind(ctx, p.Change{Account: azheLiveAcc, Version: azheLive.Version, Operator: p.OwnerID, Reason: "绑定公开直播号", At: now}, azhe.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}

	laodan, err := shadow.ResolveOrCreate(ctx, laodanAcc)
	if err != nil {
		t.Fatal(err)
	}
	laodan, err = shadow.Bind(ctx, p.Change{Account: laodanAcc, Version: laodan.Version, Operator: p.OwnerID, Reason: "授权私聊", At: now}, laodan.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}

	owner, err := shadow.ResolveOrCreate(ctx, ownerAcc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Bind(ctx, p.Change{Account: ownerAcc, Version: owner.Version, Operator: p.OwnerID, Reason: "绑定主人", At: now}, p.OwnerID, true); err != nil {
		t.Fatal(err)
	}

	// 2. 通过真实 Phase 2 巩固生成两版全局 persona_snapshots，并验证当前快照读取与回滚切换
	if err := store.Growth.InsertPersonaLedgerAsOperator(simCtx, c.PersonaLedgerEntry{
		ID: "pl-gp-l0", Scope: c.GrowthScopeSelf, Layer: c.LayerL0Core,
		CanonicalKey: "core.honest", Statement: "保持真实陪伴不造假",
	}); err != nil {
		t.Fatal(err)
	}
	commitHabit := func(idx int, key, stmt string) {
		t.Helper()
		at := now.Add(time.Duration(idx) * 24 * time.Hour)
		sctx := pg.WithSimNow(ctx, at)
		expID := fmt.Sprintf("gp-exp-%d", idx)
		jobID := fmt.Sprintf("gp-job-%d", idx)
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: expID, SourceEventID: "src-" + expID, SourceSeq: int64(500 + idx), OccurredAt: at,
			Original: azheLiveAcc, PersonID: azhe.PersonID, BindingVersion: azheLive.Version,
			Access: p.Access{Scope: event.ScopePublic}, EventAuthenticity: c.RecordedInbound,
			ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: stmt,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Growth.EnqueueExtractionJob(sctx, c.GrowthExtractionJob{
			ID: jobID, Scope: event.ScopePublic, WindowStart: at, WindowEnd: at, SourceExperienceIDs: []string{expID}, Status: c.GrowthJobExtracted,
		}); err != nil {
			t.Fatal(err)
		}
		lease, err := store.Growth.AcquirePhase2Lease(sctx, p.OwnerID, c.ConsolidationScopeGlobal, fmt.Sprintf("gp-w-%d", idx), time.Minute)
		if err != nil || lease == nil {
			t.Fatalf("获取 global_self 租约失败：%v", err)
		}
		if err := store.Growth.CommitPhase2Consolidation(sctx, p.OwnerID, c.ConsolidationScopeGlobal, lease.FencingToken, lease.OwnershipToken, []string{jobID}, []c.PersonaLedgerEntry{{
			ID: fmt.Sprintf("pl-gp-h-%d", idx), Scope: c.GrowthScopeSelf, Layer: c.LayerL4Habit,
			CanonicalKey: key, Statement: stmt, EvidenceEpisodeIDs: []string{expID}, Stance: 0.1, Confidence: 0.6,
		}}); err != nil {
			t.Fatalf("提交全局习惯 %d 失败：%v", idx, err)
		}
	}
	commitHabit(1, "habit.tea", "午后泡一杯桂花乌龙")
	stV1, err := store.Growth.ReadGrowthPromptState(simCtx, corecontext.GrowthPromptQuery{
		Channel: event.ChannelLive, ThreadID: "live:room:1", ActorID: azheLiveAcc.ExternalUserID, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if stV1.StaticSnapshot.SnapshotID == "" || !strings.Contains(stV1.StaticSnapshot.RenderedStaticBlock, "午后泡一杯桂花乌龙") {
		t.Fatalf("未读到当前全局静态快照：%+v", stV1.StaticSnapshot)
	}
	commitHabit(2, "habit.walk", "傍晚散步吹风")
	stV2, err := store.Growth.ReadGrowthPromptState(simCtx, corecontext.GrowthPromptQuery{
		Channel: event.ChannelLive, ThreadID: "live:room:1", ActorID: azheLiveAcc.ExternalUserID, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if stV2.StaticSnapshot.SnapshotID == stV1.StaticSnapshot.SnapshotID || !strings.Contains(stV2.StaticSnapshot.RenderedStaticBlock, "傍晚散步吹风") {
		t.Fatalf("新静态快照未生效：v1=%+v v2=%+v", stV1.StaticSnapshot, stV2.StaticSnapshot)
	}
	if err := store.Growth.RollbackPersonaSnapshot(pg.WithSimNow(ctx, now.Add(48*time.Hour)), p.OwnerID, c.ConsolidationScopeGlobal, stV2.StaticSnapshot.SnapshotID); err != nil {
		t.Fatal(err)
	}
	stRolled, err := store.Growth.ReadGrowthPromptState(simCtx, corecontext.GrowthPromptQuery{
		Channel: event.ChannelLive, ThreadID: "live:room:1", ActorID: azheLiveAcc.ExternalUserID, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if stRolled.StaticSnapshot.SnapshotID != stV1.StaticSnapshot.SnapshotID || strings.Contains(stRolled.StaticSnapshot.RenderedStaticBlock, "傍晚散步吹风") {
		t.Fatalf("回滚后静态快照未切回 v1：%+v", stRolled.StaticSnapshot)
	}

	// 3. 写入私密 L3_RELATION（含真实证据绑定）、房间 L3_RELATION 与全局 L5_STATE
	if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
		ID: "gp-priv-azhe-exp", SourceEventID: "src-gp-priv-azhe", SourceSeq: 601, OccurredAt: now,
		Original: azhe.Account, PersonID: azhe.PersonID, BindingVersion: azhe.Version,
		Access:            p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: azhe.PersonID},
		EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "阿哲私聊说在准备复试",
	}); err != nil {
		t.Fatal(err)
	}
	if err := pg.WithSystemTxOptions(simCtx, store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		return tx.Exec(`
			INSERT INTO persona_ledger (id, owner_person_id, channel, thread_id, scope, layer, canonical_key, target_person_id, statement, evidence_episode_ids)
			VALUES ('pl-rel-azhe-priv', ?, '', '', 'user_private', 'L3_RELATION', 'rel.azhe.priv', ?, '阿哲绝密：复试有点紧张', ARRAY['gp-priv-azhe-exp']),
			       ('pl-rel-laodan-priv', ?, '', '', 'user_private', 'L3_RELATION', 'rel.laodan.priv', ?, '烤冷面绝密：下周去成都', '{}'),
			       ('pl-rel-room-1', '', 'qq', 'qq:group:888', 'room', 'L3_RELATION', 'rel.room.888', '', '群内爱聊夜宵', '{}'),
			       ('pl-l5-mood', '', '', '', 'self', 'L5_STATE', 'mood.now', '', '刚晒完太阳很放松', '{}')`,
			azhe.PersonID, azhe.PersonID, laodan.PersonID, laodan.PersonID,
		).Error
	}); err != nil {
		t.Fatal(err)
	}

	// 4. 单连接池连续验证多受众零串读：阿哲私聊 / 烤冷面私聊 / 公开直播伪造 Private=true / QQ 群伪造 Private=true
	azheState, err := store.Growth.ReadGrowthPromptState(simCtx, corecontext.GrowthPromptQuery{
		Channel: event.ChannelQQ, ThreadID: "qq:private:azhe", ActorID: azheAcc.ExternalUserID, Private: true, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !azheState.Scope.PrivateVerified || azheState.Scope.VerifiedScope != event.ScopeUserPrivate || azheState.Scope.PersonID != azhe.PersonID || azheState.Scope.BindingVersion != azhe.Version {
		t.Fatalf("阿哲私聊作用域复核异常：%+v", azheState.Scope)
	}
	if len(azheState.Relations) != 1 || azheState.Relations[0].ID != "pl-rel-azhe-priv" {
		t.Fatalf("阿哲私聊应仅见本人私密关系：%+v", azheState.Relations)
	}
	if len(azheState.L5States) != 1 || azheState.L5States[0].Statement != "刚晒完太阳很放松" {
		t.Fatalf("未读到全局 L5_STATE：%+v", azheState.L5States)
	}

	laodanState, err := store.Growth.ReadGrowthPromptState(simCtx, corecontext.GrowthPromptQuery{
		Channel: event.ChannelQQ, ThreadID: "qq:private:laodan", ActorID: laodanAcc.ExternalUserID, Private: true, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(laodanState.Relations) != 1 || laodanState.Relations[0].ID != "pl-rel-laodan-priv" {
		t.Fatalf("烤冷面私聊应仅见本人私密关系，不得串读阿哲：%+v", laodanState.Relations)
	}

	forgedLive, err := store.Growth.ReadGrowthPromptState(simCtx, corecontext.GrowthPromptQuery{
		Channel: event.ChannelLive, ThreadID: "live:room:100", ActorID: azheLiveAcc.ExternalUserID, Private: true, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if forgedLive.Scope.PrivateVerified || len(forgedLive.Relations) != 0 {
		t.Fatalf("公开直播伪造 Private=true 不得读取私密关系：scope=%+v rels=%+v", forgedLive.Scope, forgedLive.Relations)
	}

	forgedGroup, err := store.Growth.ReadGrowthPromptState(simCtx, corecontext.GrowthPromptQuery{
		Channel: event.ChannelQQ, ThreadID: "qq:group:888", ActorID: azheAcc.ExternalUserID, Private: true, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if forgedGroup.Scope.PrivateVerified || len(forgedGroup.Relations) != 1 || forgedGroup.Relations[0].ID != "pl-rel-room-1" {
		t.Fatalf("QQ 群伪造 Private=true 仅可见本群 room 关系，不得提权私密：scope=%+v rels=%+v", forgedGroup.Scope, forgedGroup.Relations)
	}

	// 5. 接入真实 Compiler + SessionRelationCache，验证隐私撤权立即使 Zone 2 冻结缓存失效
	relCache := corecontext.NewSessionRelationCache(corecontext.SessionRelationCacheOptions{MaxEntries: 16, TTL: time.Hour})
	pack := persona.Pack{Meta: persona.Meta{Name: "pgfish", Version: "v1"}, Constitution: "不泄露私密。", Soul: "肥鱼", Rules: "真实", Samples: "在。", Contexts: map[string]string{"qq_private": "私聊自然。"}}
	compiler, err := corecontext.NewCompiler(contextproviders.All(contextproviders.Deps{
		GrowthPrompt: store.Growth, RelationCache: relCache, Persona: pack, SelfID: "fish", Self: store.Self, Memory: store.Memory, Now: func() time.Time { return now },
	}), nil, 12000, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	dmScene := scene.New(scene.Thread{ID: "qq:private:azhe", Kind: scene.KindDM, Channel: event.ChannelQQ, PeerID: azheAcc.ExternalUserID, Private: true, CreatedAt: now})
	dmReq := corecontext.Request{
		ThreadID: dmScene.ThreadID, Scene: dmScene,
		Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: dmScene.ThreadID, ActorID: azheAcc.ExternalUserID, Private: true},
		SelfID:   "fish", Now: now,
	}
	s1, err := compiler.Compile(simCtx, dmReq)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(s1.PromptPlan.Zone2Session, "阿哲绝密：复试有点紧张") {
		t.Fatalf("授权私聊 Zone 2 应含阿哲私密关系：%q", s1.PromptPlan.Zone2Session)
	}
	s2, err := compiler.Compile(simCtx, dmReq)
	if err != nil {
		t.Fatal(err)
	}
	if !s2.PromptPlan.Zone2CacheHit {
		t.Fatal("同会话第 2 轮应命中 Zone 2 冻结缓存")
	}

	// 撤销阿哲私聊权限：下一次编译必须立即失效且 0 私密内容
	if _, err := shadow.Bind(ctx, p.Change{Account: azheAcc, Version: azhe.Version, Operator: p.OwnerID, Reason: "隐私撤权", At: now.Add(time.Minute)}, azhe.PersonID, false); err != nil {
		t.Fatal(err)
	}
	s3, err := compiler.Compile(simCtx, dmReq)
	if err != nil {
		t.Fatal(err)
	}
	if s3.PromptPlan.Zone2CacheHit || strings.Contains(s3.PromptPlan.Zone2Session, "复试有点紧张") || strings.Contains(s3.Rendered, "复试有点紧张") {
		t.Fatalf("隐私撤权后 Zone 2 必须立即失效并清除私密内容：hit=%v z2=%q", s3.PromptPlan.Zone2CacheHit, s3.PromptPlan.Zone2Session)
	}

	// 5b. 墓碑驳回与删除验证：烤冷面私聊先冻结进缓存，随后 TombstonePersona 驳回，下一次编译绝不得从缓存重放
	laodanScene := scene.New(scene.Thread{ID: "qq:private:laodan", Kind: scene.KindDM, Channel: event.ChannelQQ, PeerID: laodanAcc.ExternalUserID, Private: true, CreatedAt: now})
	laodanReq := corecontext.Request{
		ThreadID: laodanScene.ThreadID, Scene: laodanScene,
		Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: laodanScene.ThreadID, ActorID: laodanAcc.ExternalUserID, Private: true},
		SelfID:   "fish", Now: now,
	}
	l1, err := compiler.Compile(simCtx, laodanReq)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(l1.PromptPlan.Zone2Session, "烤冷面绝密：下周去成都") {
		t.Fatalf("烤冷面私聊 Zone 2 应包含其私密关系：%q", l1.PromptPlan.Zone2Session)
	}
	if err := store.Growth.TombstonePersona(simCtx, laodan.PersonID, c.PrivateDMScope(laodan.PersonID), "pl-rel-laodan-priv", "主人删除私密关系"); err != nil {
		t.Fatal(err)
	}
	l2, err := compiler.Compile(simCtx, laodanReq)
	if err != nil {
		t.Fatal(err)
	}
	if l2.PromptPlan.Zone2CacheHit || strings.Contains(l2.PromptPlan.Zone2Session, "下周去成都") || strings.Contains(l2.Rendered, "下周去成都") {
		t.Fatalf("墓碑删除后 Zone 2 绝不得从缓存重放已删关系：hit=%v z2=%q", l2.PromptPlan.Zone2CacheHit, l2.PromptPlan.Zone2Session)
	}

	// 6. 单连接池复用零 GUC 残留核验
	var leakedPerson, leakedScope, leakedPriv, leakedSim string
	if err := store.DB.WithContext(ctx).Raw(`
		SELECT coalesce(current_setting('app.person_id', true), ''),
		       coalesce(current_setting('app.scope', true), ''),
		       coalesce(current_setting('app.private_verified', true), ''),
		       coalesce(current_setting('app.sim_now', true), '')`).Row().Scan(&leakedPerson, &leakedScope, &leakedPriv, &leakedSim); err != nil {
		t.Fatal(err)
	}
	if leakedPerson != "" || leakedScope != "" || leakedPriv != "" || leakedSim != "" {
		t.Fatalf("单连接池复用后 GUC 残留：person=%q scope=%q priv=%q sim=%q", leakedPerson, leakedScope, leakedPriv, leakedSim)
	}
}

func TestPG17GrowthPromptTwentyTurnPrefixStabilityEndToEnd(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	baseNow := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	acc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "gp_20t_user"}
	ident, err := shadow.ResolveOrCreate(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	ident, err = shadow.Bind(ctx, p.Change{Account: acc, Version: ident.Version, Operator: p.OwnerID, Reason: "授权私聊", At: baseNow}, ident.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}
	const snapSHA = "6666666666666666666666666666666666666666666666666666666666666666"
	if err := pg.WithSystemTxOptions(pg.WithSimNow(ctx, baseNow), store.DB, pg.ScopedTxOptions{Actor: "operator"}, func(tx *gorm.DB) error {
		if err := tx.Exec(`
			INSERT INTO persona_snapshots (snapshot_id, owner_person_id, scope, rendered_static_block, content_sha256, is_current)
			VALUES ('ps-pg-20t', '', 'self', 'L0_CORE core "真实陪伴"\nL2_PREF music "喜欢轻音乐"', ?, true)`, snapSHA).Error; err != nil {
			return err
		}
		return tx.Exec(`
			INSERT INTO persona_ledger (id, owner_person_id, channel, thread_id, scope, layer, canonical_key, target_person_id, statement)
			VALUES ('pl-20t-rel', ?, '', '', 'user_private', 'L3_RELATION', 'rel.20t', ?, '二十轮长聊搭子'),
			       ('pl-20t-l5', '', '', '', 'self', 'L5_STATE', 'mood.20t', '', '第1轮状态')`,
			ident.PersonID, ident.PersonID,
		).Error
	}); err != nil {
		t.Fatal(err)
	}

	relCache := corecontext.NewSessionRelationCache(corecontext.SessionRelationCacheOptions{MaxEntries: 16, TTL: 6 * time.Hour})
	pack := persona.Pack{
		Meta: persona.Meta{Name: "pg20t", Version: "v1"}, Constitution: "L0 安全宪法。",
		Soul: "肥鱼核心。", Rules: "不编造。", Samples: "嗯。", Contexts: map[string]string{"qq_private": "私聊自然。"},
	}
	compiler, err := corecontext.NewCompiler(contextproviders.All(contextproviders.Deps{
		GrowthPrompt: store.Growth, RelationCache: relCache, Persona: pack, SelfID: "fish", Self: store.Self, Memory: store.Memory,
		Now: func() time.Time { return baseNow },
	}), nil, 12000, func() time.Time { return baseNow })
	if err != nil {
		t.Fatal(err)
	}

	sc := scene.New(scene.Thread{ID: "qq:private:gp_20t_user", Kind: scene.KindDM, Channel: event.ChannelQQ, PeerID: acc.ExternalUserID, Private: true, CreatedAt: baseNow})
	var firstBP1 []byte
	var firstZone2 string
	var prevBP2 []byte

	for i := 0; i < 20; i++ {
		turnNow := baseNow.Add(time.Duration(i*7+1) * time.Minute)
		turnCtx := pg.WithSimNow(ctx, turnNow)
		if err := pg.WithGrowthTx(turnCtx, store.DB, &turnNow, func(tx *gorm.DB) error {
			return tx.Exec("UPDATE persona_ledger SET statement = ?, updated_at = rmf_now() WHERE id = 'pl-20t-l5'", fmt.Sprintf("第%d轮实时L5状态", i+1)).Error
		}); err != nil {
			t.Fatal(err)
		}

		evID := fmt.Sprintf("pg-20t-u-%02d", i+1)
		sc = scene.Apply(sc, event.Event{
			ID: evID, Seq: int64(i*2 + 1), Channel: event.ChannelQQ, ThreadID: sc.ThreadID,
			ActorID: acc.ExternalUserID, ActorName: "搭子", Kind: event.KindMessage,
			Text: fmt.Sprintf("第%d轮对话内容", i+1), Scope: event.ScopeUserPrivate, OccurredAt: turnNow,
		}, "fish")

		snap, err := compiler.Compile(turnCtx, corecontext.Request{
			ThreadID:    sc.ThreadID,
			Scene:       sc,
			Audience:    event.Audience{Channel: event.ChannelQQ, ThreadID: sc.ThreadID, ActorID: acc.ExternalUserID, Private: true},
			SelfID:      "fish",
			ToolSchemas: "- recall_experiences：检索经历",
			Opportunity: &corecontext.Opportunity{
				ID: fmt.Sprintf("pg-20t-opp-%02d", i+1), AddresseeID: acc.ExternalUserID, EventIDs: []string{evID},
				Triggers: []corecontext.Trigger{{EventID: evID, ActorID: acc.ExternalUserID, ActorName: "搭子", Text: fmt.Sprintf("第%d轮对话内容", i+1), OccurredAt: turnNow}},
			},
			Now: turnNow,
		})
		if err != nil {
			t.Fatalf("PG 第 %d 轮编译失败：%v", i+1, err)
		}
		plan := snap.PromptPlan
		if plan.Zone4Tokens > corecontext.MaxDynamicSuffixTokens {
			t.Fatalf("PG 第 %d 轮 Zone 4 超出 900 tokens：%d", i+1, plan.Zone4Tokens)
		}
		if !strings.Contains(plan.Zone4Dynamic, fmt.Sprintf("第%d轮实时L5状态", i+1)) {
			t.Fatalf("PG 第 %d 轮 Zone 4 未读取最新 L5_STATE：%s", i+1, plan.Zone4Dynamic)
		}
		if i > 0 && !plan.Zone2CacheHit {
			t.Fatalf("PG 第 %d 轮应命中 Zone 2 会话冻结缓存", i+1)
		}

		bp1 := plan.PrefixBytesBeforeBreakpoint1("")
		bp2 := plan.PrefixBytesBeforeBreakpoint2("")
		if i == 0 {
			firstBP1 = bp1
			firstZone2 = plan.Zone2Session
		} else {
			if !bytes.Equal(firstBP1, bp1) {
				t.Fatalf("PG 第 %d 轮 Zone 1 发生扰动", i+1)
			}
			if plan.Zone2Session != firstZone2 {
				t.Fatalf("PG 第 %d 轮 Zone 2 发生扰动", i+1)
			}
			if !bytes.HasPrefix(bp2, prevBP2) {
				t.Fatalf("PG 第 %d 轮 Breakpoint 2 前缀破坏追加稳定性", i+1)
			}
		}
		prevBP2 = bp2

		sc = scene.Apply(sc, event.Event{
			ID: fmt.Sprintf("pg-20t-b-%02d", i+1), Seq: int64(i*2 + 2), Channel: event.ChannelQQ, ThreadID: sc.ThreadID,
			ActorID: "fish", ActorName: "肥鱼", AddresseeID: acc.ExternalUserID, Kind: event.KindActionSent,
			Text: fmt.Sprintf("第%d轮肥鱼回复", i+1), Scope: event.ScopeUserPrivate, OccurredAt: turnNow.Add(2 * time.Second),
		}, "fish")
	}
}
