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
		if len(got.Edges) == 0 || got.Edges[0].SummaryText != want || got.Edges[0].Status != "active" {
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
}
