package postgres_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/growth"
)

// 只替换模型，保留真实的租约、候选转换、证据核验和提交。
type personaProposals []c.GrowthCandidate

func (rows personaProposals) ConsolidateStep(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
	return c.GrowthStepResult{Done: true, Proposals: rows, InputTokens: 1, OutputTokens: 1}, nil
}

func TestPG17PersonaPhase2TargetsAndCuriosity(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const day = 24 * time.Hour
	var people []p.ChannelIdentity
	for i := range 2 {
		u, err := shadow.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: fmt.Sprintf("persona-target-%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		people = append(people, u)
	}
	run := func(round int, proposals personaProposals) time.Time {
		t.Helper()
		begin := start.Add(time.Duration(round) * 3 * day)
		end := begin.Add(2 * day)
		var ids []string
		for i := range 3 {
			key := fmt.Sprintf("persona-exp-%d-%d", round, i)
			u := people[i%2]
			if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
				ID: key, SourceEventID: "src-" + key, SourceSeq: int64(500 + round*3 + i), OccurredAt: begin.Add(time.Duration(i) * day),
				Original: u.Account, PersonID: u.PersonID, BindingVersion: u.Version, Access: p.Access{Scope: event.ScopePublic},
				EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "茶叶品种交流",
			}); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, key)
		}
		if err := store.Growth.EnqueueExtractionJob(pg.WithSimNow(ctx, end), c.GrowthExtractionJob{
			ID: fmt.Sprintf("persona-job-%d", round), Scope: event.ScopePublic, Status: c.GrowthJobExtracted,
			WindowStart: begin, WindowEnd: end, SourceExperienceIDs: ids,
		}); err != nil {
			t.Fatal(err)
		}
		proposals = append(proposals, c.GrowthCandidate{Layer: c.LayerL2Pref, CanonicalKey: "tea", Statement: "想了解茶叶品种", EvidenceEpisodeIDs: ids, DeltaConfidence: .2, CuriosityValence: .75})
		now := end.Add(day)
		svc := growth.NewService(growth.Config{Clock: func() time.Time { return now }}, store.Growth, nil, proposals, nil, nil)
		out, err := svc.RunPhase2Once(pg.WithSimNow(ctx, now), p.OwnerID, c.ConsolidationScopeGlobal)
		if err != nil || !out.Committed || out.WrittenLedger != 1 || out.SkippedProposals != len(proposals)-1 {
			t.Fatalf("第 %d 轮巩固 %+v，错误 %v", round, out, err)
		}
		for _, skip := range out.SkipReasons {
			if skip.Layer != c.LayerL3Relation || skip.Reason != "global_self_l3_forbidden" {
				t.Fatalf("意外的门控结果 %+v", skip)
			}
		}
		return now
	}
	var relations personaProposals
	for i, u := range people {
		relations = append(relations, c.GrowthCandidate{Layer: c.LayerL3Relation, CanonicalKey: "teafriend", Statement: "一起聊茶", TargetPersonID: u.PersonID, EvidenceEpisodeIDs: []string{fmt.Sprintf("persona-exp-0-%d", i)}})
	}
	first := run(0, relations)
	// 全局巩固不得写入个人关系。独立预置历史行，继续验证不同对象可共用键、同一对象不可重复活跃。
	for _, rel := range relations {
		if err := store.Growth.InsertPersonaLedgerAsOperator(ctx, c.PersonaLedgerEntry{
			Scope: c.GrowthScopeSelf, Layer: rel.Layer, CanonicalKey: rel.CanonicalKey,
			TargetPersonID: rel.TargetPersonID, Statement: rel.Statement, Version: 1,
		}); err != nil {
			t.Fatal(err)
		}
	}
	var targets int
	if err := pg.WithGrowthTx(ctx, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT count(DISTINCT target_person_id) FROM persona_ledger
			WHERE scope='self' AND layer='L3_RELATION' AND canonical_key='teafriend' AND status='active'`).Row().Scan(&targets)
	}); err != nil || targets != 2 {
		t.Fatalf("全局关系对象数 %d，错误 %v", targets, err)
	}
	// 用不同版本绕开版本唯一约束，单独验证同一对象的活跃唯一索引。
	err := store.Growth.InsertPersonaLedgerAsOperator(ctx, c.PersonaLedgerEntry{
		Scope: c.GrowthScopeSelf, Layer: c.LayerL3Relation, CanonicalKey: "teafriend", TargetPersonID: people[0].PersonID,
		Version: 2, Statement: "重复活跃版本",
	})
	var dbErr *pgconn.PgError
	if !errors.As(err, &dbErr) || dbErr.Code != "23505" || dbErr.ConstraintName != "uq_persona_ledger_single_active" {
		t.Fatalf("同一对象活跃约束失效 %v", err)
	}
	check := func(at time.Time, wantID string) {
		t.Helper()
		signals, err := store.Growth.FetchIntentSignals(ctx, p.OwnerID, at)
		if err != nil {
			t.Fatal(err)
		}
		var got []c.IntentSignal
		for _, s := range signals {
			if s.Kind == "curiosity" {
				got = append(got, s)
			}
		}
		if wantID == "" {
			if len(got) != 0 {
				t.Fatalf("过早投影 %+v", got)
			}
			return
		}
		if len(got) != 1 || got[0].SourceTable != "persona_ledger" || got[0].SourceID != wantID || got[0].Detail != "想了解茶叶品种" {
			t.Fatalf("好奇心投影 %+v，期望版本 %s", got, wantID)
		}
	}
	check(first.Add(8*day), "") // 第一轮置信度仅 0.7。
	second := run(1, nil)
	var active string
	if err := pg.WithGrowthTx(ctx, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT id FROM persona_ledger WHERE layer='L2_PREF' AND canonical_key='tea'
			AND status='active' AND version=2 AND curiosity_valence=0.75 AND confidence>=0.8`).Row().Scan(&active)
	}); err != nil {
		t.Fatal(err)
	}
	check(second.Add(7*day), "")
	check(second.Add(7*day+time.Second), active)
}
