package inmem_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

type temporalContract interface {
	ShadowContract
	c.TemporalStore
}

func TestTemporal(t *testing.T) { runTemporal(t, inmem.NewShadowStore()) }

func TestPGTemporal(t *testing.T) {
	s, db := isolated(t, false)
	var ctype string
	var count int
	check(t, db.Raw("SELECT datctype,cardinality(show_trgm('中文')) FROM pg_database WHERE datname=current_database()").Row().Scan(&ctype, &count))
	if (ctype != "C.UTF-8" && ctype != "zh_CN.UTF-8") || count == 0 {
		t.Fatalf("中文检索不可用 %s %d", ctype, count)
	}
	runTemporal(t, s)
	var pgErr interface{ SQLState() string }
	err := db.Exec("UPDATE cog_commitment SET status='active' WHERE status='fulfilled'").Error
	if !errors.As(err, &pgErr) || pgErr.SQLState() != "23514" {
		t.Fatalf("终态回退未被触发器拒绝 %v", err)
	}
	err = db.Exec(`INSERT INTO cog_state_edge(id,person_id,original_channel,external_user_id,binding_version,slot_key,tier,cardinality_mode,value_json,summary_text,status,confidence,valid_from,valid_until,source_experience_id,scope,owner_person_id,channel,thread_id)
 SELECT 'duplicate',person_id,original_channel,external_user_id,binding_version,slot_key,tier,cardinality_mode,value_json,summary_text,status,confidence,valid_from,valid_until,source_experience_id,scope,owner_person_id,channel,thread_id FROM cog_state_edge WHERE status='active' LIMIT 1`).Error
	if !errors.As(err, &pgErr) || pgErr.SQLState() != "23P01" {
		t.Fatalf("排他约束未拒绝重叠 %v", err)
	}
}

func runTemporal(t *testing.T, s temporalContract) {
	ctx := t.Context()
	a, b := pair(t, s)
	a, err := s.Bind(ctx, change(a), a.PersonID, true)
	check(t, err)
	u := p.Audience{Account: a.Account, PersonID: a.PersonID, IsPrivate: true, AllowPrivateChannel: true}
	e := experience(a, "tea", 1)
	e.Access = p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: a.PersonID}
	check(t, s.RecordExperience(ctx, e))
	e2 := experience(a, "coffee", 2)
	e2.Access = e.Access
	check(t, s.RecordExperience(ctx, e2))
	now := time.Now().UTC().Truncate(time.Microsecond)
	start := now.Add(time.Hour)
	end := start.Add(time.Hour)
	in := c.StateInput{Origin: c.OriginOf(e), SlotKey: "drink", Tier: "hard_constraint", CardinalityMode: "exclusive", ValueJSON: `"tea"`, SummaryText: "茶", Confidence: 1}
	for _, tier := range []string{"ephemeral_mood", "joke_or_hypothetical", ""} {
		bad := in
		bad.Tier = tier
		_, err := s.PutState(ctx, bad)
		rejected(t, err)
	}
	bad := in
	bad.Access = p.Access{Scope: event.ScopePublic}
	_, err = s.PutState(ctx, bad)
	rejected(t, err)
	bad = in
	bad.Original = b.Account
	_, err = s.PutState(ctx, bad)
	rejected(t, err)
	original, err := s.PutState(ctx, in)
	check(t, err)
	if !original.ValidFrom.Equal(e.OccurredAt) {
		t.Fatal("未使用经历发生时间")
	}
	in.Origin = c.OriginOf(e2)
	in.ValueJSON = `"coffee"`
	in.SummaryText = "咖啡"
	in.StatedEffectiveTime = start
	in.ValidUntil = end
	conflict, err := s.PutState(ctx, in)
	check(t, err)
	if conflict.Status != "disputed" || conflict.DisputedWith != original.ID {
		t.Fatal("冲突未关联")
	}
	query := func(u p.Audience, at time.Time) c.Truth { v, err := s.TruthAt(ctx, u, at); check(t, err); return v }
	if got := query(u, start); len(got.Edges) != 2 || got.Edges[0].ID != original.ID || got.Edges[1].Status != "disputed" {
		t.Fatal("冲突覆盖现行值")
	}
	in.ExplicitCorrection = true
	n, err := s.PutState(ctx, in)
	check(t, err)
	if !n.SupersededAt.IsZero() {
		t.Fatal("未来结束时间关闭了记录轴")
	}
	for at, want := range map[time.Time]string{e.OccurredAt: "茶", now: "茶", start: "咖啡", end: "茶"} {
		got := query(u, at)
		if len(got.Edges) != 1 || got.Edges[0].SummaryText != want || got.Edges[0].Status != "active" {
			t.Fatalf("区间错误 %v %+v", at, got)
		}
	}
	if got := query(u, start); !got.Covered[e.ID].Equal(start) {
		t.Fatal("历史覆盖缺失")
	}
	for at, want := range map[time.Time]string{original.RecordedAt: original.ID, n.RecordedAt: n.ID} {
		edges, err := s.StatesAsOf(ctx, u, start, at)
		check(t, err)
		if len(edges) != 1 || edges[0].ID != want {
			t.Fatal("记录时间轴丢失")
		}
	}
	// 并发写互不相交的过去片段，不得覆盖未来预约或丢失左右残余。
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Go(func() {
			v := in
			v.StatedEffectiveTime = now.Add(time.Duration(i-6) * time.Hour)
			v.ValidUntil = v.StatedEffectiveTime.Add(time.Hour)
			v.SummaryText = fmt.Sprint(i)
			if _, err := s.PutState(ctx, v); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for i := range 6 {
		got := query(u, now.Add(time.Duration(i-6)*time.Hour))
		if len(got.Edges) != 1 || got.Edges[0].SummaryText != fmt.Sprint(i) {
			t.Fatal("并发片段丢失")
		}
	}
	wake := make(chan struct{}, 2)
	listen, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() {
		done <- s.ListenReminders(listen, func() {
			select {
			case wake <- struct{}{}:
			default:
			}
		})
	}()
	wait := func() {
		select {
		case <-wake:
		case err := <-done:
			t.Fatal(err)
		case <-time.After(4 * time.Second):
			t.Fatal("缺少通知")
		}
	}
	wait()
	v := c.CommitmentInput{Origin: c.OriginOf(e), Final: true, Debtor: "agent", Creditor: "user", ActionSummary: "喝水", CapabilityTag: "reminder", DeliveryThread: "qq:test:private:same", DueAt: now, RemindAt: now, IdempotencyKey: "synthetic"}
	invalid := v
	invalid.BindingVersion++
	_, err = s.PutCommitment(ctx, invalid)
	rejected(t, err)
	saved, err := s.PutCommitment(ctx, v)
	check(t, err)
	wait()
	stop()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("监听未报告取消")
		}
	case <-time.After(4 * time.Second):
		t.Fatal("监听未退出")
	}
	again, err := s.PutCommitment(ctx, v)
	check(t, err)
	if saved.ID != again.ID {
		t.Fatal("重复承诺")
	}
	v.ActionSummary = "不同动作"
	_, err = s.PutCommitment(ctx, v)
	rejected(t, err)
	for _, other := range []p.Audience{{Account: b.Account, PersonID: a.PersonID, IsPrivate: true, AllowPrivateChannel: true}, {Account: a.Account, PersonID: a.PersonID, AllowPrivateChannel: true}, {Account: a.Account, PersonID: a.PersonID, IsPrivate: true}} {
		got := query(other, start)
		if len(got.Edges)+len(got.Commitments)+len(got.Covered) != 0 {
			t.Fatal("越权读取")
		}
	}
	if len(query(u, start).Commitments) != 1 {
		t.Fatal("可见承诺缺失")
	}
	claims := make(chan c.Commitment, 4)
	for range 4 {
		wg.Go(func() {
			batch, err := s.ClaimReminders(ctx, 1)
			if err != nil {
				t.Error(err)
			}
			for _, item := range batch {
				claims <- item
			}
		})
	}
	wg.Wait()
	if len(claims) != 1 || (<-claims).LeaseLockedUntil.Before(now.Add(time.Minute)) {
		t.Fatal("租约重复或过短")
	}
	check(t, s.Transition(ctx, v.Origin, saved.ID, "active", "fulfilled"))
	rejected(t, s.Transition(ctx, v.Origin, saved.ID, "fulfilled", "active"))
	if saved.SourceEventID != e.SourceEventID {
		t.Fatal("经历 ID 与原事件 ID 混用")
	}
	check(t, s.ApplyTombstone(ctx, c.RedactionTombstone{SourceEventID: e2.SourceEventID, OperatorID: p.OwnerID, Operation: c.PrivacyDelete, Reason: c.PrivacyRequest, At: now}))
	hidden, err := s.StatesAsOf(ctx, u, start, n.RecordedAt)
	check(t, err)
	if len(hidden) != 0 || len(query(u, start).Edges) != 0 {
		t.Fatal("历史时点绕过墓碑")
	}
	_, err = s.Unbind(ctx, change(a))
	check(t, err)
	if len(query(u, now).Edges) != 0 {
		t.Fatal("失效绑定泄露")
	}
	_, err = s.PutState(ctx, in)
	rejected(t, err)
	runDisputedLifecycle(t, s)
}

func runDisputedLifecycle(t *testing.T, s temporalContract) {
	t.Helper()
	ctx := t.Context()
	actor, err := s.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: "disputed-user"})
	check(t, err)
	actor, err = s.Bind(ctx, change(actor), actor.PersonID, true)
	check(t, err)
	other, err := s.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelDM, ExternalUserID: "disputed-other"})
	check(t, err)
	u := p.Audience{Account: actor.Account, PersonID: actor.PersonID, IsPrivate: true, AllowPrivateChannel: true}
	unauth := p.Audience{Account: other.Account, PersonID: actor.PersonID, IsPrivate: true, AllowPrivateChannel: true}

	priv := p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: actor.PersonID}
	mkExp := func(id string, seq int64) c.ExperienceEvent {
		ev := experience(actor, id, seq)
		ev.Access = priv
		check(t, s.RecordExperience(ctx, ev))
		return ev
	}
	eBase := mkExp("disp-base", 101)
	eConf := mkExp("disp-conf", 102)
	eCorr := mkExp("disp-corr", 103)
	eCorr2 := mkExp("disp-corr2", 104)
	eTombOrig := mkExp("disp-tomb-orig", 105)
	eTombConf := mkExp("disp-tomb-conf", 106)

	edgesForSlot := func(aud p.Audience, at time.Time, slot string) []c.StateEdge {
		t.Helper()
		tr, err := s.TruthAt(ctx, aud, at)
		check(t, err)
		var out []c.StateEdge
		for _, edge := range tr.Edges {
			if edge.SlotKey == slot {
				out = append(out, edge)
			}
		}
		return out
	}
	assertActiveOnly := func(at time.Time, slot, wantSummary string) {
		t.Helper()
		got := edgesForSlot(u, at, slot)
		if len(got) != 1 || got[0].Status != "active" || got[0].SummaryText != wantSummary {
			t.Fatalf("slot=%s at=%v 期望仅保留单条活跃边(%s)，实际=%+v", slot, at, wantSummary, got)
		}
	}
	assertActiveAndDisputed := func(at time.Time, slot, wantActive, wantDisputed string) {
		t.Helper()
		got := edgesForSlot(u, at, slot)
		if len(got) != 2 || got[0].Status != "active" || got[0].SummaryText != wantActive || got[1].Status != "disputed" || got[1].SummaryText != wantDisputed {
			t.Fatalf("slot=%s at=%v 期望活跃(%s)+冲突(%s)，实际=%+v", slot, at, wantActive, wantDisputed, got)
		}
	}
	assertEmpty := func(aud p.Audience, at time.Time, slot string) {
		t.Helper()
		if got := edgesForSlot(aud, at, slot); len(got) != 0 {
			t.Fatalf("slot=%s at=%v 期望空结果，实际=%+v", slot, at, got)
		}
	}

	base := time.Now().UTC().Truncate(time.Microsecond)
	t0 := base
	t1 := base.Add(1 * time.Hour)
	t2 := base.Add(2 * time.Hour)
	t3 := base.Add(3 * time.Hour)
	t3b := base.Add(3*time.Hour + 30*time.Minute)
	t4 := base.Add(4 * time.Hour)
	t5 := base.Add(5 * time.Hour)

	// 1. 明确全量纠正原硬约束后，disputed 不得滞留 TruthAt。
	fullSlot := "diet.full_corr"
	h1, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eBase), SlotKey: fullSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"no_peanut"`, SummaryText: "禁花生", Confidence: 1, StatedEffectiveTime: t0,
	})
	check(t, err)
	d1, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eConf), SlotKey: fullSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"allow_peanut"`, SummaryText: "可吃花生", Confidence: 0.8, StatedEffectiveTime: t1,
	})
	check(t, err)
	if d1.Status != "disputed" || d1.DisputedWith != h1.ID {
		t.Fatalf("全量纠正前未生成冲突边: %+v", d1)
	}
	assertActiveAndDisputed(t1, fullSlot, "禁花生", "可吃花生")
	_, err = s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eCorr), SlotKey: fullSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"desensitized"`, SummaryText: "已脱敏", Confidence: 1, StatedEffectiveTime: t0, ExplicitCorrection: true,
	})
	check(t, err)
	assertActiveOnly(t0, fullSlot, "已脱敏")
	assertActiveOnly(t1, fullSlot, "已脱敏")
	assertActiveOnly(t4, fullSlot, "已脱敏")

	// 2. 未来生效的明确纠正仅覆盖 [t2, ∞)，Overlay 生成左残段 [t0, t2)：
	//    t2 之前原硬约束残段仍生效，冲突不得提前消除；到达 t2 及之后冲突必须消失。
	futureSlot := "diet.future_corr"
	h2, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eBase), SlotKey: futureSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"no_caffeine"`, SummaryText: "禁咖啡因", Confidence: 1, StatedEffectiveTime: t0,
	})
	check(t, err)
	d2, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eConf), SlotKey: futureSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"espresso"`, SummaryText: "喝浓缩", Confidence: 0.7, StatedEffectiveTime: t1, ValidUntil: t4,
	})
	check(t, err)
	if d2.Status != "disputed" || d2.DisputedWith != h2.ID {
		t.Fatalf("未来纠正前未生成冲突边: %+v", d2)
	}
	assertActiveAndDisputed(t1, futureSlot, "禁咖啡因", "喝浓缩")
	assertActiveAndDisputed(t2, futureSlot, "禁咖啡因", "喝浓缩")
	_, err = s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eCorr), SlotKey: futureSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"decaf"`, SummaryText: "可低因", Confidence: 1, StatedEffectiveTime: t2, ExplicitCorrection: true,
	})
	check(t, err)
	assertActiveAndDisputed(t1, futureSlot, "禁咖啡因", "喝浓缩")
	assertActiveAndDisputed(t2.Add(-time.Microsecond), futureSlot, "禁咖啡因", "喝浓缩")
	assertActiveOnly(t2, futureSlot, "可低因")
	assertActiveOnly(t3, futureSlot, "可低因")

	// 3. 中段部分明确纠正与二次链式拆分：左/右有效残段仍保留冲突，被覆盖区间消除冲突。
	partialSlot := "diet.partial_corr"
	h3, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eBase), SlotKey: partialSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"no_lactose"`, SummaryText: "禁乳糖", Confidence: 1, StatedEffectiveTime: t0,
	})
	check(t, err)
	d3, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eConf), SlotKey: partialSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"milk"`, SummaryText: "喝纯奶", Confidence: 0.75, StatedEffectiveTime: t1, ValidUntil: t5,
	})
	check(t, err)
	if d3.Status != "disputed" || d3.DisputedWith != h3.ID {
		t.Fatalf("部分纠正前未生成冲突边: %+v", d3)
	}
	_, err = s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eCorr), SlotKey: partialSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"yogurt"`, SummaryText: "时段可酸奶", Confidence: 1, StatedEffectiveTime: t2, ValidUntil: t3, ExplicitCorrection: true,
	})
	check(t, err)
	assertActiveAndDisputed(t1, partialSlot, "禁乳糖", "喝纯奶")
	assertActiveOnly(t2, partialSlot, "时段可酸奶")
	assertActiveAndDisputed(t3, partialSlot, "禁乳糖", "喝纯奶")
	// 对右残段 [t3, ∞) 再次部分明确纠正 [t3, t3b)，验证链式残段 [t3b, ∞)。
	_, err = s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eCorr2), SlotKey: partialSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"latte"`, SummaryText: "时段可拿铁", Confidence: 1, StatedEffectiveTime: t3, ValidUntil: t3b, ExplicitCorrection: true,
	})
	check(t, err)
	assertActiveAndDisputed(t1, partialSlot, "禁乳糖", "喝纯奶")
	assertActiveOnly(t2, partialSlot, "时段可酸奶")
	assertActiveOnly(t3, partialSlot, "时段可拿铁")
	assertActiveAndDisputed(t3b, partialSlot, "禁乳糖", "喝纯奶")
	assertActiveOnly(t5, partialSlot, "禁乳糖")

	// 4. 原硬约束自然生效/到期边界（半开区间 [t1, t3)）：生效前与到期后 disputed 均不得出现。
	expSlot := "diet.expiring"
	h4, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eBase), SlotKey: expSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"no_spicy"`, SummaryText: "恢复期禁辣", Confidence: 1, StatedEffectiveTime: t1, ValidUntil: t3,
	})
	check(t, err)
	d4, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eConf), SlotKey: expSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"spicy"`, SummaryText: "想吃辣锅", Confidence: 0.9, StatedEffectiveTime: t0, ValidUntil: t4,
	})
	check(t, err)
	if d4.Status != "disputed" || d4.DisputedWith != h4.ID {
		t.Fatalf("自然到期场景未生成冲突边: %+v", d4)
	}
	assertEmpty(u, t0, expSlot)
	assertEmpty(u, t1.Add(-time.Microsecond), expSlot)
	assertActiveAndDisputed(t1, expSlot, "恢复期禁辣", "想吃辣锅")
	assertActiveAndDisputed(t3.Add(-time.Microsecond), expSlot, "恢复期禁辣", "想吃辣锅")
	assertEmpty(u, t3, expSlot)
	assertEmpty(u, t3.Add(10*time.Minute), expSlot)

	// 5. 原硬约束目标不可见（越权受众或被墓碑撤回）时，即使冲突边本身仍活跃可见也不得滞留。
	tombSlot := "diet.tombstone"
	h5, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eTombOrig), SlotKey: tombSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"no_shellfish"`, SummaryText: "禁贝类", Confidence: 1, StatedEffectiveTime: t0,
	})
	check(t, err)
	d5, err := s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(eTombConf), SlotKey: tombSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"shellfish"`, SummaryText: "想吃扇贝", Confidence: 0.8, StatedEffectiveTime: t1,
	})
	check(t, err)
	if d5.Status != "disputed" || d5.DisputedWith != h5.ID {
		t.Fatalf("墓碑场景未生成冲突边: %+v", d5)
	}
	assertActiveAndDisputed(t1, tombSlot, "禁贝类", "想吃扇贝")
	assertEmpty(unauth, t1, tombSlot)
	check(t, s.ApplyTombstone(ctx, c.RedactionTombstone{
		SourceEventID: eTombOrig.SourceEventID, OperatorID: p.OwnerID,
		Operation: c.PrivacyDelete, Reason: c.PrivacyRequest, At: base,
	}))
	assertEmpty(u, t1, tombSlot)

	// 6. NB-1 跨账号 Overlay 拆户兼容：superseded_by 指向拆出后归属另一主体的边时，inmem 与 PG17 均须同主体限定且零泄露。
	qqAcc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "熬夜冠军阿哲_nb1_qq"}
	dmAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "熬夜冠军阿哲_nb1_dm"}
	qqID, err := s.ResolveOrCreate(ctx, qqAcc)
	check(t, err)
	qqID, err = s.Bind(ctx, change(qqID), qqID.PersonID, true)
	check(t, err)
	dmID, err := s.ResolveOrCreate(ctx, dmAcc)
	check(t, err)
	dmID, err = s.Bind(ctx, change(dmID), qqID.PersonID, true)
	check(t, err)
	nbPriv := p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: qqID.PersonID}
	mkNB := func(idObj p.ChannelIdentity, eid string, seq int64) c.ExperienceEvent {
		ev := experience(idObj, eid, seq)
		ev.Access = nbPriv
		check(t, s.RecordExperience(ctx, ev))
		return ev
	}
	nbBase := mkNB(qqID, "nb1-base", 201)
	nbConf := mkNB(qqID, "nb1-conf", 202)
	nbCorr := mkNB(dmID, "nb1-corr", 203)
	nbSlot := "diet.nb1_cross_split"
	_, err = s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(nbBase), SlotKey: nbSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"no_mango"`, SummaryText: "芒果过敏", Confidence: 1, StatedEffectiveTime: t0,
	})
	check(t, err)
	_, err = s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(nbConf), SlotKey: nbSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"mango"`, SummaryText: "想喝杨枝甘露", Confidence: 0.7, StatedEffectiveTime: t1,
	})
	check(t, err)
	_, err = s.PutState(ctx, c.StateInput{
		Origin: c.OriginOf(nbCorr), SlotKey: nbSlot, Tier: "hard_constraint", CardinalityMode: "exclusive",
		ValueJSON: `"retest"`, SummaryText: "医院复查窗口", Confidence: 1, StatedEffectiveTime: t2, ValidUntil: t3, ExplicitCorrection: true,
	})
	check(t, err)
	qqAud := p.Audience{Account: qqAcc, PersonID: qqID.PersonID, IsPrivate: true, AllowPrivateChannel: true}
	if got := edgesForSlot(qqAud, t1, nbSlot); len(got) != 2 {
		t.Fatalf("NB-1 拆户前 t1 期望 2 条边，实际 %+v", got)
	}
	dmSplit, err := s.SplitMerged(ctx, change(dmID))
	check(t, err)
	dmSplit, err = s.Bind(ctx, change(dmSplit), dmSplit.PersonID, true)
	check(t, err)
	if got := edgesForSlot(qqAud, t1, nbSlot); len(got) != 1 || got[0].Status != "active" || got[0].SummaryText != "芒果过敏" {
		t.Fatalf("NB-1 拆户后 QQ 端 t1 期望仅保留自身有效残段，实际 %+v", got)
	}
	dmAud := p.Audience{Account: dmAcc, PersonID: dmSplit.PersonID, IsPrivate: true, AllowPrivateChannel: true}
	if got := edgesForSlot(dmAud, t2, nbSlot); len(got) != 1 || got[0].SummaryText != "医院复查窗口" {
		t.Fatalf("NB-1 拆户后 DM 端 t2 期望仅见自身边，实际 %+v", got)
	}
	if got := edgesForSlot(dmAud, t1, nbSlot); len(got) != 0 {
		t.Fatalf("NB-1 拆户后 DM 端 t1 不得泄露 QQ 端状态，实际 %+v", got)
	}
}
