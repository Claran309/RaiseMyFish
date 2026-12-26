package postgres_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

func TestPG17PersonaGrowthVersions(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	account, err := shadow.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: "synthetic-persona"})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	const scope = c.ConsolidationScopeGlobal
	current := func() string {
		t.Helper()
		var key string
		if err := pg.WithGrowthTx(ctx, store.DB, nil, func(tx *gorm.DB) error {
			return tx.Raw("SELECT snapshot_id FROM persona_snapshots WHERE is_current AND scope='self'").Row().Scan(&key)
		}); err != nil {
			t.Fatal(err)
		}
		return key
	}
	assertStatus := func(key, status string, n int) {
		t.Helper()
		var got string
		var count int
		if err := pg.WithGrowthTx(ctx, store.DB, nil, func(tx *gorm.DB) error {
			return tx.Raw("SELECT status,cardinality(conflict_evidence_ids) FROM persona_ledger WHERE id=?", key).Row().Scan(&got, &count)
		}); err != nil || got != status || count != n {
			t.Fatalf("%s 状态 %s 冲突数 %d 错误 %v", key, got, count, err)
		}
	}
	commit := func(i int, stance float32) {
		t.Helper()
		at := start.Add(time.Duration(i) * 24 * time.Hour)
		sim := pg.WithSimNow(ctx, at)
		exp, job := fmt.Sprintf("exp-%d", i), fmt.Sprintf("job-%d", i)
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: exp, SourceEventID: "src-" + exp, SourceSeq: int64(100 + i), OccurredAt: at,
			Original: account.Account, PersonID: account.PersonID, BindingVersion: account.Version,
			Access: p.Access{Scope: event.ScopePublic}, EventAuthenticity: c.RecordedInbound,
			ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "合成习惯",
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.Growth.EnqueueExtractionJob(sim, c.GrowthExtractionJob{
			ID: job, Scope: event.ScopePublic, WindowStart: at, WindowEnd: at, SourceExperienceIDs: []string{exp}, Status: c.GrowthJobExtracted,
		}); err != nil {
			t.Fatal(err)
		}
		lease, err := store.Growth.AcquirePhase2Lease(sim, p.OwnerID, scope, "persona", time.Minute)
		if err != nil || lease == nil {
			t.Fatalf("获取租约 %v", err)
		}
		entry := c.PersonaLedgerEntry{ID: fmt.Sprintf("habit-%d", i), Scope: c.GrowthScopeSelf, Layer: c.LayerL4Habit,
			CanonicalKey: "habit.tea", Statement: "下午泡茶", EvidenceEpisodeIDs: []string{exp}, Stance: stance, Confidence: .5}
		apply := func(entries ...c.PersonaLedgerEntry) error {
			return store.Growth.CommitPhase2Consolidation(sim, p.OwnerID, scope, lease.FencingToken, lease.OwnershipToken, []string{job}, entries)
		}
		if i == 0 {
			bogus := entry
			bogus.EvidenceEpisodeIDs = []string{exp, "forged"}
			if err := apply(bogus); !errors.Is(err, c.ErrGrowthInvalidPayload) {
				t.Fatalf("伪造证据 %v", err)
			}
			bogus = entry
			bogus.ID = "duplicate"
			bogus.CanonicalKey = "HABIT-Tea"
			if err := apply(entry, bogus); !errors.Is(err, c.ErrGrowthInvalidPayload) {
				t.Fatalf("同批重复 %v", err)
			}
		}
		if i == 1 {
			bogus := entry
			bogus.EvidenceEpisodeIDs = []string{"exp-0"}
			if err := apply(bogus); !errors.Is(err, c.ErrGrowthInvalidPayload) {
				t.Fatalf("挪用历史作业 %v", err)
			}
		}
		if err := apply(entry); err != nil {
			t.Fatal(err)
		}
	}
	commit(0, .1)
	first := current()
	commit(1, -.1)
	disputed := current()
	assertStatus("habit-0", "contested", 1)
	commit(2, -.1)
	latest := current()
	assertStatus("habit-0", "superseded", 1)
	assertStatus("habit-2", "active", 0)
	if err := pg.WithGrowthTx(ctx, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Exec("UPDATE persona_snapshots SET rendered_static_block='篡改' WHERE is_current").Error
	}); err == nil {
		t.Fatal("快照可变")
	}
	if err := store.Growth.RollbackPersonaSnapshot(ctx, p.OwnerID, scope, first); !errors.Is(err, c.ErrFencingTokenMismatch) {
		t.Fatalf("过期 CAS %v", err)
	}
	if err := store.Growth.RollbackPersonaSnapshot(ctx, p.OwnerID, scope, latest); err != nil || current() != disputed {
		t.Fatalf("回退冲突版本 %v", err)
	}
	assertStatus("habit-0", "contested", 1)
	assertStatus("habit-2", "archived", 0)
	if err := store.Growth.RollbackPersonaSnapshot(ctx, p.OwnerID, scope, disputed); err != nil || current() != first {
		t.Fatalf("回退首版 %v", err)
	}
	assertStatus("habit-0", "active", 0)
	if err := store.Growth.TombstonePersona(ctx, p.OwnerID, scope, "habit-0", "主人驳回"); err != nil {
		t.Fatal(err)
	}
	root := current()
	commit(3, .1)
	if current() != root {
		t.Fatal("墓碑条目复活")
	}
	assertStatus("habit-0", "rejected", 0)
	if err := store.Growth.RollbackPersonaSnapshot(ctx, p.OwnerID, scope, root); err == nil {
		t.Fatal("回退穿越墓碑")
	}
}

func TestPG17PersonaEvidenceBindingAndCap(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	at := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	ctx := pg.WithSimNow(t.Context(), at)
	const scope = c.ConsolidationScopeGlobal
	for i := range 2 {
		key := fmt.Sprintf("binding-%d", i)
		account, err := shadow.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: key})
		if err != nil {
			t.Fatal(err)
		}
		if err := shadow.RecordExperience(ctx, c.ExperienceEvent{
			ID: key, SourceEventID: "src-" + key, SourceSeq: int64(400 + i), OccurredAt: at, Original: account.Account,
			PersonID: account.PersonID, BindingVersion: account.Version, Access: p.Access{Scope: event.ScopePublic},
			EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Status: c.Active, Body: "合成习惯",
		}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			// 正常 Bind 会同步重归属经历，这里显式构造不一致版本。
			if err := pg.WithGrowthTx(ctx, store.DB, nil, func(tx *gorm.DB) error {
				return tx.Exec("UPDATE cog_experience SET binding_version=binding_version+1 WHERE id=?", key).Error
			}); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := store.Growth.EnqueueExtractionJob(ctx, c.GrowthExtractionJob{ID: "cap", Scope: event.ScopePublic, WindowStart: at, WindowEnd: at, SourceExperienceIDs: []string{"binding-0", "binding-1"}, Status: c.GrowthJobExtracted}); err != nil {
		t.Fatal(err)
	}
	lease, err := store.Growth.AcquirePhase2Lease(ctx, p.OwnerID, scope, "cap", time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("获取租约 %v", err)
	}
	commit := func(entries []c.PersonaLedgerEntry) error {
		return store.Growth.CommitPhase2Consolidation(ctx, p.OwnerID, scope, lease.FencingToken, lease.OwnershipToken, []string{"cap"}, entries)
	}
	entry := c.PersonaLedgerEntry{Scope: c.GrowthScopeSelf, Layer: c.LayerL4Habit, CanonicalKey: "habit", Statement: "日间散步", EvidenceEpisodeIDs: []string{"binding-0"}}
	if err := commit([]c.PersonaLedgerEntry{entry}); !errors.Is(err, c.ErrGrowthInvalidPayload) {
		t.Fatalf("旧绑定未拦截 %v", err)
	}
	var entries []c.PersonaLedgerEntry
	for i := range 13 {
		entry.ID = fmt.Sprintf("cap-%02d", i)
		entry.CanonicalKey = entry.ID
		entry.Confidence = .4 + float32(i)/100
		entry.EvidenceEpisodeIDs = []string{"binding-1"}
		entries = append(entries, entry)
	}
	if err := commit(entries); err != nil {
		t.Fatal(err)
	}
	var active, archived int
	if err := pg.WithGrowthTx(ctx, store.DB, nil, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT count(*) FILTER (WHERE status='active'), count(*) FILTER (WHERE id='cap-00' AND status='archived')
 FROM persona_ledger WHERE layer='L4_HABIT'`).Row().Scan(&active, &archived)
	}); err != nil || active != 12 || archived != 1 {
		t.Fatalf("习惯活跃 %d 淘汰 %d 错误 %v", active, archived, err)
	}
}
