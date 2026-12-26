package postgres_test

import (
	"fmt"
	"math"
	"reflect"
	"testing"
	"time"

	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"gorm.io/gorm"
)

func memoryFixture(t *testing.T) (*gorm.DB, *pg.ShadowStore, p.ChannelIdentity, time.Time) {
	t.Helper()
	store, shadow := openMultiConnIsolatedPG(t, 5)
	now := time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC)
	ident, err := shadow.ResolveOrCreate(t.Context(), p.Account{Channel: event.ChannelDM, ExternalUserID: "memory-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	ident, err = shadow.Bind(t.Context(), p.Change{Account: ident.Account, Version: ident.Version, Operator: p.OwnerID, Reason: "合成测试", At: now}, p.OwnerID, true)
	if err != nil {
		t.Fatal(err)
	}
	return store.DB, shadow, ident, now
}

func memoryInput(i p.ChannelIdentity, at time.Time, seq int64, a p.Access) c.ExperienceInput {
	key := fmt.Sprintf("memory-%d", seq)
	return c.ExperienceInput{ExperienceEvent: c.ExperienceEvent{
		ID: key, SourceEventID: "source-" + key, SourceSeq: seq, OccurredAt: at, Original: i.Account, PersonID: i.PersonID, BindingVersion: i.Version,
		Access: a, EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.OwnerDirect, Status: c.Active, Body: "合成经历" + key,
	}, Modality: c.ModalityDialogue, TopicKey: "共同主题"}
}

func TestPG17GrowthMemoryLifecycle(t *testing.T) {
	db, shadow, i, at := memoryFixture(t)
	g := pg.NewGrowthStore(db)
	ctx := pg.WithSimNow(t.Context(), at)
	pub := p.Access{Scope: event.ScopePublic}
	vec := make([]float32, 1024)
	vec[0] = 1
	noise := memoryInput(i, at, 1, pub)
	for range 2 {
		if err := g.RecordGrowthExperience(ctx, noise); err != nil {
			t.Fatal(err)
		}
	}
	if err := shadow.SetEmbedding(ctx, noise.ID, false, i.Version, vec); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, 19)
	for range 19 {
		go func() {
			rows, err := g.SearchHotExperiences(ctx, p.Audience{}, pub, vec, 1)
			if err == nil && (len(rows) != 1 || rows[0].ID != noise.ID) {
				err = fmt.Errorf("热检索结果 %v", rows)
			}
			errs <- err
		}()
	}
	for range 19 {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	other := memoryInput(i, at, 2, pub)
	mark := memoryInput(i, at, 3, pub)
	mark.IsEmotionalMilestone = true
	for _, in := range []c.ExperienceInput{other, mark} {
		if err := g.RecordGrowthExperience(ctx, in); err != nil {
			t.Fatal(err)
		}
	}
	future := pg.WithSimNow(t.Context(), at.Add(180*24*time.Hour))
	if _, err := g.DecayGrowthMemory(future, "", 10); err != nil {
		t.Fatal(err)
	}
	check := func(want int) {
		t.Helper()
		if err := pg.WithGrowthTx(future, db, nil, func(tx *gorm.DB) error {
			var n int
			if err := tx.Raw(`SELECT cardinality(source_experience_ids) FROM episodic_rollups WHERE storage_tier='warm_summary' AND topic_key='共同主题'`).Row().Scan(&n); err != nil {
				return err
			}
			if n != want {
				return fmt.Errorf("摘要来源 %d，预期 %d", n, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	check(2)
	if err := pg.WithGrowthTx(future, db, nil, func(tx *gorm.DB) error {
		var matches int
		if err := tx.Raw(`SELECT count(*) FROM episode_access_stats s JOIN cog_experience e ON e.id=s.experience_id
 WHERE e.storage_tier=s.storage_tier AND ((e.id=? AND s.usage_count=20 AND e.storage_tier='cold_archive'
 AND e.embedding IS NOT NULL AND e.body=? AND abs(s.recall_prob-0.036823773)<0.00001)
 OR (e.id=? AND e.storage_tier='hot' AND s.recall_prob>0.84))`, noise.ID, noise.Body, mark.ID).Row().Scan(&matches); err != nil {
			return err
		}
		if matches != 2 {
			return fmt.Errorf("冷热状态或并发计数异常 %d", matches)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rows, err := g.SearchHotExperiences(future, p.Audience{}, pub, vec, 1); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if err := g.RewarmExperience(future, p.Audience{}, pub, noise.ID); err != nil {
		t.Fatal(err)
	}
	check(1)
	if rows, err := g.SearchHotExperiences(future, p.Audience{}, pub, vec, 1); err != nil || len(rows) != 1 || math.Abs(rows[0].Distance) > 1e-6 {
		t.Fatal(rows, err)
	}
}

func TestPG17GrowthMemoryScopeAndIntent(t *testing.T) {
	db, shadow, i, at := memoryFixture(t)
	g := pg.NewGrowthStore(db)
	ctx := pg.WithSimNow(t.Context(), at)
	self := memoryInput(i, at, 1, p.Access{Scope: c.GrowthScopeSelf})
	self.Modality = c.ModalityMediaWatch
	self.Importance = 6
	dm := memoryInput(i, at, 2, p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: p.OwnerID})
	owner := p.Audience{Account: i.Account, PersonID: p.OwnerID, IsPrivate: true, AllowPrivateChannel: true}
	vec := make([]float32, 1024)
	vec[1] = 1
	for _, in := range []c.ExperienceInput{self, dm} {
		if err := g.RecordGrowthExperience(ctx, in); err != nil {
			t.Fatal(err)
		}
		if err := shadow.SetEmbedding(ctx, in.ID, false, i.Version, vec); err != nil {
			t.Fatal(err)
		}
		if rows, err := g.SearchHotExperiences(ctx, p.Audience{}, in.Access, vec, 2); err != nil || len(rows) != 0 {
			t.Fatal(rows, err)
		}
		if rows, err := g.SearchHotExperiences(ctx, owner, in.Access, vec, 2); err != nil || len(rows) != 1 || rows[0].ID != in.ID {
			t.Fatal(rows, err)
		}
	}
	triggers, err := g.PollGrowthTriggers(ctx, at.Add(7*time.Hour), 6*time.Hour, 10)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tr := range triggers {
		if tr.Scope == c.GrowthScopeSelf && tr.OwnerPersonID == "" && reflect.DeepEqual(tr.SourceExperienceIDs, []string{self.ID}) && tr.RawPayload == self.Body {
			found = true
		}
	}
	if !found {
		t.Fatal("自主经历未进入静默窗口")
	}
	if err := pg.WithGrowthTx(ctx, db, nil, func(tx *gorm.DB) error {
		if err := tx.Exec(`INSERT INTO cog_commitment(id,person_id,original_channel,external_user_id,binding_version,debtor,creditor,action_summary,status,idempotency_key,source_experience_id,scope,owner_person_id,thread_id,channel,created_at)
 SELECT 'open',person_id,original_channel,external_user_id,binding_version,'agent','user','合成待办','active','open',id,scope,owner_person_id,thread_id,channel,rmf_now()
 FROM cog_experience WHERE id=?`, dm.ID).Error; err != nil {
			return err
		}
		return tx.Exec(`INSERT INTO persona_ledger(id,scope,layer,canonical_key,statement,confidence,curiosity_valence,created_at,last_acted_at)
 VALUES ('interest','self','L2_PREF','topic','兴趣',0.9,1,rmf_now()-interval '9 days',rmf_now()-interval '8 days'),
 ('recent','self','L2_PREF','recent','近期',0.9,1,rmf_now()-interval '9 days',rmf_now()-interval '7 days'),
 ('state','self','L5_STATE','energy','精力充足',1,0,rmf_now(),NULL)`).Error
	}); err != nil {
		t.Fatal(err)
	}
	if err := shadow.WithScopedTx(ctx, p.Audience{}, func(tx *gorm.DB) error {
		var n int
		if err := tx.Raw("SELECT count(*) FROM persona_ledger WHERE scope='self'").Row().Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			return fmt.Errorf("自主信息泄露")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{"commitment": "open", "curiosity": "interest", "unshared": self.ID, "state": "state"}
	for range 2 {
		signals, err := g.FetchIntentSignals(ctx, p.OwnerID, at)
		if err != nil || len(signals) != 4 {
			t.Fatal(signals, err)
		}
		for _, s := range signals {
			if s.SourceTable == "" || s.Detail == "" || expected[s.Kind] != s.SourceID {
				t.Fatal(s)
			}
		}
	}
	if _, err := g.FetchIntentSignals(ctx, "other", at); err == nil {
		t.Fatal("越权读取")
	}
	if err := pg.WithGrowthTx(ctx, db, nil, func(tx *gorm.DB) error {
		return tx.Exec("UPDATE cog_experience SET shared_at=rmf_now() WHERE id=?", self.ID).Error
	}); err != nil {
		t.Fatal(err)
	}
	if rows, err := g.FetchIntentSignals(ctx, p.OwnerID, at); err != nil || len(rows) != 3 {
		t.Fatal(rows, err)
	}
	if _, err := shadow.Bind(ctx, p.Change{Account: i.Account, Version: i.Version, Operator: p.OwnerID, Reason: "合成撤权", At: at.Add(time.Hour)}, p.OwnerID, false); err != nil {
		t.Fatal(err)
	}
	if rows, err := g.SearchHotExperiences(ctx, owner, dm.Access, vec, 2); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if rows, err := g.FetchIntentSignals(ctx, p.OwnerID, at); err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
}
