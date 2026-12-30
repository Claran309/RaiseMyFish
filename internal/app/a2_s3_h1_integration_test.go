package app

import (
	"RaiseMyFish/internal/adapters/inmem"
	pg "RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/attention"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/runtime/toolruntime"
	"context"
	"errors"
	"fmt"
	"gorm.io/gorm"
	"os"
	"strings"
	"testing"
	"time"
)

func TestH1Delivery(t *testing.T) {
	ctx := t.Context()
	b := inmem.New()
	app, err := NewDemo(ctx, DemoOptions{Backend: b, AutoApproveDM: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := app.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	shadow := b.Shadow()
	if err := shadow.EnsureOwnerPrivateTrust(ctx, event.ChannelQQ, []string{"peer"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Hour)
	w := newRuntimeWriter(app.Stores, "fish", func() time.Time { return now })
	e := event.Event{ID: "source", Channel: event.ChannelQQ, ThreadID: "qq:fish:private:peer", ActorID: "peer", Source: "onebot", Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "一分钟后叫我一声", OccurredAt: now}
	if _, err := b.EventLog.Append(ctx, e); err != nil {
		t.Fatal(err)
	}
	s := toolruntime.WriteSubject{OpportunityID: "first", EventIDs: []string{e.ID}, Audience: event.Audience{ActorID: e.ActorID, ThreadID: e.ThreadID, Channel: e.Channel, Private: true}}
	if err := b.Attention.SaveOpportunity(ctx, attention.Opportunity{ID: s.OpportunityID, Channel: e.Channel, ThreadID: e.ThreadID, AddresseeID: e.ActorID, EventIDs: s.EventIDs, Status: attention.StatusClaimed}); err != nil {
		t.Fatal(err)
	}
	scope := toolruntime.Scope{ActorID: e.ActorID, ThreadID: e.ThreadID, ContextRequest: cc.Request{Audience: s.Audience, ThreadID: e.ThreadID, PrivateMemoryAuthorized: true, SnapshotID: "turn", Opportunity: &cc.Opportunity{ID: s.OpportunityID, EventIDs: s.EventIDs, AddresseeID: e.ActorID}}}
	tool := toolruntime.WriteTools(w)[1]
	if tool.Name != "commitment_upsert" {
		t.Fatal(tool.Name)
	}
	for _, test := range []struct {
		action string
		due    time.Time
		code   string
	}{{"叫我一声", now, "due_at_in_past"}, {"帮我转账", now.Add(time.Minute), "invalid_reminder_action"}, {"叫我一声", now.Add(time.Minute), ""}} {
		raw := fmt.Sprintf(`{"kind":"reminder","action_summary":%q,"due_at":%q}`, test.action, test.due.Format(time.RFC3339))
		out, err := tool.Run(ctx, raw, scope)
		if test.code != "" {
			if err == nil || !strings.Contains(err.Error(), test.code) {
				t.Fatal(test.code, err)
			}
			continue
		}
		if err != nil || !out.Verified {
			t.Fatal(err)
		}
	}
	batch, err := shadow.ClaimReminders(ctx, 1)
	if err != nil || len(batch) != 1 {
		t.Fatal(err, len(batch))
	}
	v := batch[0]
	if err := app.deliverReminder(ctx, shadow, v); err != nil {
		t.Fatal(err)
	}
	if stats, ok := app.DryRunStats(); !ok || stats.Sent != 1 {
		t.Fatal(stats)
	}
}

type microFixture struct{ reasoner.Reasoner }

func (microFixture) Generate(context.Context, reasoner.Request) (reasoner.Response, error) {
	return reasoner.Response{Text: `{"Key":"茶","Quote":"我喜欢茉莉茶"}`}, nil
}

func TestH1PGVectors(t *testing.T) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("需要隔离 PG17")
	}
	if !strings.Contains(dsn, "_test") {
		t.Fatal("需要测试库")
	}
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	db, err := pg.Open(ctx, dsn, 5*time.Second, pg.PoolOptions{})
	must(err)
	defer func() { must(db.Close()) }()
	must(pg.Migrate(ctx, db.DB))
	s := pg.NewShadowStore(db.DB)
	s.SetCrossChannelMode("shared_all")
	must(s.EnsureOwnerPrivateTrust(ctx, event.ChannelQQ, []string{"h1-peer"}))
	emb := &fakeEmbedder{err: errors.New("暂不可用")}
	b := inmem.New()
	a := &App{Now: time.Now, Stores: Stores{Experiences: s, Jobs: b.Jobs, Memory: b.Memory}, Reasoner: microFixture{}, Embedder: emb}
	must(a.initJobs())
	e := event.Event{ID: "h1-source", Channel: event.ChannelQQ, ThreadID: "qq:fish:private:h1-peer", ActorID: "h1-peer", Source: "onebot", Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "我喜欢茉莉茶", OccurredAt: time.Now()}
	saved, err := db.Events.Append(ctx, e)
	must(err)
	e = saved.Event
	u, _, err := verifiedWriter(ctx, s, e)
	must(err)
	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{ID: e.ID, SourceEventID: e.ID, SourceSeq: e.Seq, Original: u.Account, Access: person.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: u.PersonID}, IngestSource: c.IngestInboundEvent, Body: e.Text})
	must(err)
	must(a.extractMicro(ctx, []event.Event{e}))
	check := func(want bool) {
		t.Helper()
		must(pg.WithSystemTxOptions(ctx, db.DB, pg.ScopedTxOptions{}, func(tx *gorm.DB) error {
			var core, exp, half bool
			err := tx.Raw("SELECT m.embedding_half IS NOT NULL,e.embedding IS NOT NULL,e.embedding_half IS NOT NULL FROM core_memory_index m JOIN cog_experience e ON e.source_event_id=m.source_event_id WHERE m.source_event_id=? AND m.status='active'", e.ID).Row().Scan(&core, &exp, &half)
			if core != want || exp != want || half != want {
				t.Errorf("向量状态 %t %t %t", core, exp, half)
			}
			return err
		}))
	}
	check(false)
	emb.err = nil
	must(a.enqueuePendingEmbeddings(ctx, 100))
	n, err := a.Jobs.Step(ctx, 200)
	must(err)
	if n == 0 {
		t.Fatal("未回填")
	}
	check(true)
	vec := make([]float32, 1024)
	vec[0] = 1
	q := c.RecallQuery{Embedding: vec, PersonID: u.PersonID}
	hits, err := s.RecallExperiences(ctx, u, q)
	must(err)
	if len(hits) == 0 || hits[0].VectorScore <= 0 {
		t.Fatal("经历向量未命中")
	}
	rows, err := s.RecallCoreMemory(ctx, u, q)
	must(err)
	if len(rows) == 0 || rows[0].Summary != e.Text {
		t.Fatal(rows)
	}
	e.ID = "h1-direct"
	e.ActorID = "h1-ordinary"
	e.ThreadID = "qq:fish:private:" + e.ActorID
	_, err = s.ResolveOrCreate(ctx, person.Account{Channel: event.ChannelQQ, ExternalUserID: e.ActorID})
	must(err)
	saved, err = db.Events.Append(ctx, e)
	must(err)
	e = saved.Event
	must(a.extractMicro(ctx, []event.Event{e}))
	must(pg.WithSystemTxOptions(ctx, db.DB, pg.ScopedTxOptions{}, func(tx *gorm.DB) error {
		var ok bool
		err := tx.Raw("SELECT vector_dims(embedding_half)=1024 FROM core_memory_index WHERE source_event_id=?", e.ID).Row().Scan(&ok)
		if !ok {
			t.Error("直写缺向量")
		}
		return err
	}))
}
func TestH1SharedWrite(t *testing.T) {
	ctx := t.Context()
	b := inmem.New()
	app, err := NewDemo(ctx, DemoOptions{Backend: b, AutoApproveDM: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := app.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	shadow := b.Shadow()
	if err := shadow.EnsureOwnerPrivateTrust(ctx, event.ChannelQQ, []string{"peer"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Add(-time.Hour)
	w := newRuntimeWriter(app.Stores, "fish", func() time.Time { return now })
	e := event.Event{ID: "source", Channel: event.ChannelQQ, ThreadID: "qq:fish:private:peer", ActorID: "peer", Source: "onebot", Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "请跨渠道共享通用约定：每周五读书", OccurredAt: now}
	if _, err := b.EventLog.Append(ctx, e); err != nil {
		t.Fatal(err)
	}
	s := toolruntime.WriteSubject{OpportunityID: "first", EventIDs: []string{e.ID}, Audience: event.Audience{ActorID: e.ActorID, ThreadID: e.ThreadID, Channel: e.Channel, Private: true}}
	if err := b.Attention.SaveOpportunity(ctx, attention.Opportunity{ID: s.OpportunityID, Channel: e.Channel, ThreadID: e.ThreadID, AddresseeID: e.ActorID, EventIDs: s.EventIDs, Status: attention.StatusClaimed}); err != nil {
		t.Fatal(err)
	}

	account := person.Account{Channel: event.ChannelQQ, ExternalUserID: e.ActorID}
	v0, err := shadow.ResolveOrCreate(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	_, err = shadow.Bind(ctx, person.Change{Account: account, Version: v0.Version, Operator: person.OwnerID, At: time.Now(), Reason: "授权夹具"}, person.OwnerID, true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.UpsertMemory(ctx, s, toolruntime.MemoryInput{Origin: "user", CanonicalKey: "week", Content: "每周五读书", SharedCrossChannel: true})
	if err != nil {
		t.Fatal(err)
	}
	v, err := shadow.ListCoreMemory(ctx, person.Audience{Account: person.Account{Channel: event.ChannelQQ}, ThreadID: "qq:group:test"}, 1)
	if err != nil || len(v) != 1 || !v[0].SharedCrossChannel {
		t.Fatal(err, v)
	}
}

type s4Model struct {
	reasoner.Reasoner
	output string
}

func (m s4Model) Generate(context.Context, reasoner.Request) (reasoner.Response, error) {
	return reasoner.Response{Text: m.output}, nil
}
func TestS4Micro(t *testing.T) {
	ctx := t.Context()
	s := inmem.NewShadowStore()
	s.SetCrossChannelMode("shared_all")
	a := &App{Stores: Stores{Experiences: s}, Embedder: &fakeEmbedder{}}
	for i, tc := range []struct{ msg, output, want string }{
		{"最近我在学 Go，别忘了", `{"facts":[{"key":"错","quote":"捏造的"},{"topic":"学习","quote":"最近我在学　Go。"}]}`, "最近我在学 Go"},
		{"我喜欢吃苹果", `[{"key":"水果","content":"我喜欢吃苹果。"}]`, "我喜欢吃苹果"},
	} {
		actor := fmt.Sprintf("peer%d", i)
		if i == 0 {
			if err := s.EnsureOwnerPrivateTrust(ctx, event.ChannelQQ, []string{actor}); err != nil {
				t.Fatal(err)
			}
		}
		_, err := s.ResolveOrCreate(ctx, person.Account{Channel: event.ChannelQQ, ExternalUserID: actor})
		if err != nil {
			t.Fatal(err)
		}
		e := event.Event{ID: actor, Channel: event.ChannelQQ, ActorID: actor, ThreadID: "qq:fish:private:" + actor, Scope: event.ScopeUserPrivate, Kind: event.KindMessage, Source: "onebot", Text: tc.msg}
		batch := []event.Event{e}
		if i == 1 {
			e.Text = "你记一下就行"
			e.ID += "more"
			batch = append(batch, e)
		}
		a.Reasoner = s4Model{output: tc.output}
		if err := a.extractMicro(ctx, batch); err != nil {
			t.Error(err)
			continue
		}
		rows, err := s.ListCoreMemory(ctx, person.Audience{Account: person.Account{Channel: event.ChannelQQ}, ThreadID: "qq:group:test"}, 10)
		if err != nil || len(rows) != i+1 || rows[0].Summary != tc.want {
			t.Error(err, rows)
		}
		// R3 F-01: 普通未验证 QQ 用户私聊写下的核心记忆，本人在后续私聊中也必须可读回。
		if i == 1 {
			selfRows, err := s.ListCoreMemory(ctx, person.Audience{Account: person.Account{Channel: event.ChannelQQ, ExternalUserID: actor}, ThreadID: e.ThreadID, IsPrivate: true}, 10)
			if err != nil || len(selfRows) != 1 || selfRows[0].Summary != tc.want {
				t.Errorf("普通用户私聊应读回本人核心记忆: err=%v rows=%+v", err, selfRows)
			}
		}
	}
}
func TestS4RejectFabrication(t *testing.T) {
	for _, tc := range [][2]string{{"我喜欢吃苹果", "我喜欢吃梨"}, {"我喜欢吃啥？", "我喜欢吃啥"}, {"我在学 Go", "我在学 Rust"}} {
		if got := microQuote(tc[0], tc[1]); got != "" {
			t.Error(got)
		}
	}
}
func TestS4SelfSpeaker(t *testing.T) {
	s := inmem.NewShadowStore()
	a := &App{Stores: Stores{Experiences: s}}
	a.Config.Channels.QQ.SelfID = "synthetic-bot"
	acc := person.Account{Channel: event.ChannelLive, ExternalUserID: "synthetic-bot"}
	e := event.Event{Channel: event.ChannelQQ, Kind: event.KindMessage, ActorID: acc.ExternalUserID}
	if res, err := a.Ingest(t.Context(), e); err != nil || res.Inserted {
		t.Fatal(res, err)
	}
	if covered, err := (speakerShadow{app: a}).Covered(t.Context(), e); err != nil || !covered {
		t.Fatal(covered, err)
	}
	if err := a.ensureSpeaker(t.Context(), acc); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.LookupIdentity(t.Context(), acc); ok || err != nil {
		t.Fatal("自身建档", err)
	}
}
