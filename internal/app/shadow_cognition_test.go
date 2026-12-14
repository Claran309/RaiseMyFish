package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pg "RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/jobs"
	sc "RaiseMyFish/internal/runtime/shadowcog"
	"github.com/jackc/pgx/v5"
	"gorm.io/gorm"
)

func shadowCheck(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func shadowDB(t *testing.T) (context.Context, *pg.Store, *pg.ShadowStore) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("仅限隔离 PG17")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || !strings.HasSuffix(cfg.Database, "_test") || cfg.Port == 55432 || (cfg.Host != "127.0.0.1" && cfg.Host != "localhost") || len(cfg.Fallbacks) != 0 {
		t.Fatal("拒绝非隔离库")
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	open := func(addr string) *pg.Store {
		s, e := pg.Open(ctx, addr, 5*time.Second, pg.PoolOptions{MaxOpen: 4, MaxIdle: 4})
		shadowCheck(t, e)
		t.Cleanup(func() { shadowCheck(t, s.Close()) })
		return s
	}
	admin := open(dsn).DB
	shadowCheck(t, pg.Migrate(ctx, admin))
	schema := fmt.Sprintf("consumer_%d", time.Now().UnixNano())
	shadowCheck(t, admin.WithContext(ctx).Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() {
		q, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		shadowCheck(t, admin.WithContext(q).Exec("DROP SCHEMA "+schema+" CASCADE").Error)
	})
	if strings.HasPrefix(dsn, "postgres") {
		u, e := url.Parse(dsn)
		shadowCheck(t, e)
		q := u.Query()
		q.Set("search_path", schema+",public")
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema + ",public"
	}
	t.Setenv("FISH_REFACTOR_DSN", dsn)
	s := open(dsn)
	shadowCheck(t, s.DB.WithContext(ctx).Exec("CREATE TABLE refactor_schema_migrations (LIKE public.refactor_schema_migrations INCLUDING ALL)").Error)
	shadowCheck(t, pg.Migrate(ctx, s.DB))
	return ctx, s, s.Events.Shadow()
}

func shadowAppend(t *testing.T, ctx context.Context, db *gorm.DB, n int) event.Event {
	id := fmt.Sprintf("fixture-%d", n)
	res, err := pg.NewStore(db).Events.Append(ctx, event.Event{ID: id, ThreadID: id, ActorID: "synthetic", Channel: event.ChannelLive, Text: "private-canary", Kind: event.KindMessage})
	shadowCheck(t, err)
	return res.Event
}
func shadowWorker(s sc.Store) *sc.Consumer { return sc.New(s, config.Default().ShadowMemory, nil, nil) }

func TestShadowFencePG(t *testing.T) {
	ctx, s, store := shadowDB(t)
	db := s.DB.WithContext(ctx)
	b := db.Begin()
	defer b.Rollback()
	shadowCheck(t, b.Exec("SELECT pg_current_xact_id()").Error)
	a := db.Begin()
	defer a.Rollback()
	shadowAppend(t, ctx, a, 1)
	shadowAppend(t, ctx, b, 2)
	shadowCheck(t, b.Commit().Error)
	w := shadowWorker(store)
	step := func(fast, safe int64) {
		t.Helper()
		shadowCheck(t, w.Step(ctx))
		if v := w.Status(); v.Fast != fast || v.Safe != safe {
			t.Fatalf("水位异常 %+v", v)
		}
	}
	step(2, 0)
	w = shadowWorker(store)
	step(2, 0)
	later := db.Begin()
	defer later.Rollback()
	shadowAppend(t, ctx, later, 3)
	shadowAppend(t, ctx, db, 4)
	shadowCheck(t, a.Commit().Error)
	step(4, 2)
	step(4, 2)
	shadowCheck(t, later.Commit().Error)
	step(4, 4)
	rollback := db.Begin()
	shadowAppend(t, ctx, rollback, 5)
	shadowCheck(t, rollback.Rollback().Error)
	shadowAppend(t, ctx, db, 4)
	shadowAppend(t, ctx, db, 7)
	shadowCheck(t, db.Exec("ALTER SEQUENCE event_log_seq_seq CACHE 2").Error)
	if w.Step(ctx) == nil || !w.Status().Unsafe || w.Status().Safe != 4 {
		t.Fatal("异常序列被放行")
	}
	shadowCheck(t, db.Exec("ALTER SEQUENCE event_log_seq_seq CACHE 1").Error)
	step(7, 7)
	gaps, err := store.Gaps(ctx)
	shadowCheck(t, err)
	if len(gaps) > 0 {
		t.Fatal("遗漏晚提交")
	}
}

type shadowFault struct {
	*pg.ShadowStore
	fail int64
	stop string
}

func (f shadowFault) RecordExperience(ctx context.Context, x c.ExperienceEvent) error {
	if f.stop == "before" {
		panic("crash")
	}
	if x.SourceSeq == f.fail {
		return errors.New("fixture")
	}
	return f.ShadowStore.RecordExperience(ctx, x)
}
func (f shadowFault) Schedule(ctx context.Context, r sc.Row) error {
	if f.stop == "enqueue" {
		return errors.New("queue unavailable")
	}
	return f.ShadowStore.Schedule(ctx, r)
}
func (f shadowFault) AdvanceFastSeq(ctx context.Context, n int64) error {
	if f.stop == "fast" {
		return errors.New("interrupted")
	}
	return f.ShadowStore.AdvanceFastSeq(ctx, n)
}

type lostComplete struct{ jobs.Store }

func (lostComplete) Complete(context.Context, string, int64) error { return errors.New("interrupted") }
func (f shadowFault) Queue() jobs.Store {
	if f.stop == "complete" {
		return lostComplete{f.ShadowStore.Queue()}
	}
	return f.ShadowStore.Queue()
}

func TestShadowCrashesPG(t *testing.T) {
	ctx, s, store := shadowDB(t)
	db := s.DB.WithContext(ctx)
	shadowAppend(t, ctx, db, 1)
	func() {
		defer func() {
			if recover() != "crash" {
				t.Fatal("未注入中断")
			}
		}()
		_ = shadowWorker(shadowFault{store, 0, "before"}).Step(ctx)
	}()
	for _, f := range []shadowFault{{store, 1, "enqueue"}, {store, 1, "fast"}, {store, 0, "complete"}} {
		if shadowWorker(f).Step(ctx) == nil {
			t.Fatal("未中断")
		}
		mark, err := store.Watermark(ctx)
		shadowCheck(t, err)
		if mark.FastSeq != 0 || mark.SafeSeq != 0 {
			t.Fatal(mark)
		}
	}
	shadowCheck(t, db.Exec("UPDATE job SET lease_until=?", time.Now().UTC().Add(-time.Second)).Error)
	shadowCheck(t, shadowWorker(store).Step(ctx))
	shadowAppend(t, ctx, db, 2)
	if shadowWorker(shadowFault{store, 0, "fast"}).Step(ctx) == nil {
		t.Fatal("未中断")
	}
	w := shadowWorker(store)
	shadowCheck(t, w.Step(ctx))
	var ok bool
	shadowCheck(t, db.Raw("SELECT (SELECT count(*) FROM cog_experience)=2 AND (SELECT count(*) FROM job WHERE status='done')=1").Row().Scan(&ok))
	if !ok || w.Status().Safe != 2 {
		t.Fatal(w.Status())
	}
}

func tomb(id string) c.RedactionTombstone {
	return c.RedactionTombstone{SourceEventID: id, OperatorID: p.OwnerID, Operation: c.PrivacyDelete, Reason: c.PrivacyRequest, At: time.Now()}
}
func TestShadowPagesPG(t *testing.T) {
	ctx, s, store := shadowDB(t)
	for i := 1; i <= 120; i++ {
		if i == 55 {
			shadowAppend(t, ctx, s.DB, 1)
			continue
		}
		e := shadowAppend(t, ctx, s.DB, i)
		if i%10 == 0 {
			shadowCheck(t, store.ApplyTombstone(ctx, tomb(e.ID)))
		}
	}
	shadowCheck(t, store.AdvanceFastSeq(ctx, 120))
	w := shadowWorker(shadowFault{store, 119, ""})
	shadowCheck(t, w.Step(ctx))
	if w.Status().Safe != 118 {
		t.Fatal(w.Status())
	}
	shadowCheck(t, s.DB.WithContext(ctx).Exec("UPDATE job SET status='done'").Error)
	shadowCheck(t, w.Step(ctx))
	if w.Status().Safe != 118 {
		t.Fatal("清理任务掩盖真实缺口")
	}
	w = shadowWorker(store)
	shadowCheck(t, w.Step(ctx))
	if w.Status().Safe != 120 {
		t.Fatal(w.Status())
	}
}

func TestShadowDeadPG(t *testing.T) {
	ctx, s, store := shadowDB(t)
	db := s.DB.WithContext(ctx)
	for i := 1; i <= 5; i++ {
		shadowAppend(t, ctx, db, i)
	}
	w := shadowWorker(shadowFault{store, 3, ""})
	for range 4 {
		shadowCheck(t, db.Exec("UPDATE job SET run_at=?", time.Now().UTC().Add(-time.Second)).Error)
		shadowCheck(t, w.Step(ctx))
		shadowCheck(t, w.Replay(ctx, 1, 5))
	}
	if v := w.Status(); v.Safe != 2 || v.OldestDead != 3 || !v.Blocked {
		t.Fatal(v)
	}
	cfg := postgresTestConfig(t)
	cfg.Web.Enabled = true
	t.Setenv(cfg.Operator.TokenEnv, "fixture")
	a, err := New(ctx, cfg)
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	a.Web.MountShadow(w)
	req := httptest.NewRequest("POST", "/api/shadow/dead-jobs/retry", strings.NewReader(`{"source_seq":3,"reason":"repair_confirmed"}`))
	req.Header.Set("Authorization", "Bearer fixture")
	rec := httptest.NewRecorder()
	a.Web.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatal(rec.Code)
	}
	var audited bool
	shadowCheck(t, db.Raw(`SELECT count(*)=1 FROM audit_log a JOIN job j ON a.subject=j.id
 WHERE actor='person:owner' AND action='shadow_dead_retry' AND detail::jsonb->>'reason'='repair_confirmed' AND detail::jsonb->>'source_seq'='3'`).Row().Scan(&audited))
	if !audited {
		t.Fatal("缺失审计")
	}
	w = shadowWorker(store)
	shadowCheck(t, w.Step(ctx))
	if w.Status().Safe != 5 {
		t.Fatal(w.Status())
	}
}
func TestShadowReplayPG(t *testing.T) {
	ctx, s, store := shadowDB(t)
	w := shadowWorker(store)
	old := shadowAppend(t, ctx, s.DB, 1)
	_, err := s.Events.Append(ctx, event.Event{ID: "revision", ThreadID: "fixture", Channel: event.ChannelSystem, Kind: event.KindOperatorNote, Text: "new", Payload: []byte(`{"supersedes_id":"fixture-1"}`)})
	shadowCheck(t, err)
	shadowCheck(t, w.Replay(ctx, 2, 2))
	account := p.Account{Channel: old.Channel, ExternalUserID: old.ActorID}
	who, err := store.ResolveOrCreate(ctx, account)
	shadowCheck(t, err)
	change := p.Change{Account: account, Version: who.Version, At: time.Now(), Operator: p.OwnerID, Reason: "fixture"}
	_, err = store.Bind(ctx, change, p.OwnerID, true)
	shadowCheck(t, err)
	change.Version++
	_, err = store.SplitMerged(ctx, change)
	shadowCheck(t, err)
	change.Version++
	current, err := store.Unbind(ctx, change)
	shadowCheck(t, err)
	shadowCheck(t, w.Replay(ctx, 1, 1))
	shadowCheck(t, w.Step(ctx))
	shadowCheck(t, w.Replay(ctx, 1, 2))
	x, err := store.Experience(ctx, old.ID, p.Audience{})
	shadowCheck(t, err)
	rev, err := store.Experience(ctx, "revision", p.Audience{})
	shadowCheck(t, err)
	if x.PersonID != current.PersonID || x.BindingVersion != current.Version || x.ClaimVeracity != c.UnverifiedClaim || rev.SupersedesID != x.ID {
		t.Fatal("归属或更正异常")
	}
	e := shadowAppend(t, ctx, s.DB, 3)
	shadowCheck(t, store.Schedule(ctx, sc.Row{ID: e.ID, Seq: e.Seq}))
	ch := make(chan error, 2)
	go func() { ch <- w.Step(ctx) }()
	go func() { ch <- shadowWorker(store).Replay(ctx, 1, 3) }()
	shadowCheck(t, store.ApplyTombstone(ctx, tomb(e.ID)))
	shadowCheck(t, <-ch)
	shadowCheck(t, <-ch)
	shadowCheck(t, w.Replay(ctx, 1, 3))
	shadowCheck(t, w.Step(ctx))
	if _, err = store.Experience(ctx, e.ID, p.Audience{}); err == nil || w.Status().Safe != 3 {
		t.Fatal("复活或卡住")
	}
}

func TestShadowContentionPG(t *testing.T) {
	ctx, s, _ := shadowDB(t)
	cfg := postgresTestConfig(t)
	cfg.DB.MaxOpen = 4
	cfg.ShadowMemory.Enabled = true
	cfg.ShadowMemory.TxTimeoutMS = 150
	a, err := New(ctx, cfg)
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	for i := 1; i <= 10; i++ {
		shadowAppend(t, ctx, s.DB, i)
	}
	db := s.DB.WithContext(ctx)
	shadowCheck(t, db.Exec(`CREATE FUNCTION slow_shadow() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN PERFORM pg_sleep(2); RAISE EXCEPTION 'fixture'; END $$`).Error)
	shadowCheck(t, db.Exec("CREATE TRIGGER slow BEFORE INSERT ON cog_experience FOR EACH ROW EXECUTE FUNCTION slow_shadow()").Error)
	run, cancel := context.WithCancel(ctx)
	shadowCheck(t, a.startShadow(run))
	defer func() { cancel(); a.background.Wait() }()
	var count int
	for count < 2 {
		shadowCheck(t, db.Raw("SELECT count(*) FROM job WHERE kind=?", sc.Kind).Row().Scan(&count))
		time.Sleep(10 * time.Millisecond)
	}
	claimed, err := a.Stores.Jobs.Claim(ctx, "fixture", 1, time.Now())
	shadowCheck(t, err)
	if len(claimed) != 0 {
		t.Fatal("通用队列误领影子任务")
	}
	for i := range 4 {
		q, stop := context.WithTimeout(ctx, 2*time.Second)
		id := fmt.Sprintf("live-fixture-%d", i)
		_, err = a.Ingest(q, event.Event{ID: id, ThreadID: id, ActorID: id, AddresseeID: "fish", Channel: event.ChannelLive, Kind: event.KindMessage, Text: "你好？"})
		shadowCheck(t, err)
		shadowCheck(t, a.Room.Wait(q, id))
		_, err = a.Tick(q)
		shadowCheck(t, err)
		snaps, e := a.Stores.Contexts.ListSnapshots(q, id, 1)
		shadowCheck(t, e)
		stop()
		if len(snaps) != 1 || strings.Contains(snaps[0].Rendered, "private-canary") {
			t.Fatal("现役上下文异常")
		}
	}
	if stats := requireDryRunStats(t, a); stats.Sent != 4 {
		t.Fatal(stats)
	}
}

func TestShadowCLI(t *testing.T) {
	file := filepath.Join(t.TempDir(), "test.toml")
	shadowCheck(t, os.WriteFile(file, []byte("config_version=2\n"), 0600))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/api/shadow/status" || r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(401)
			return
		}
		_, _ = w.Write([]byte(`{"enabled":true,"safe_seq":5,"body":"public-canary room-canary user_private-canary system-canary"}`))
	}))
	defer srv.Close()
	out, code := captureStdout(t, func() int {
		return CtlMain([]string{"--url", srv.URL, "--config", file, "--token", "fixture", "shadow", "status"}, "test")
	})
	if code != 0 || strings.Contains(out, "canary") || !strings.Contains(out, `"safe_seq":5`) {
		t.Fatal("CLI 脱敏失败")
	}
}

func TestShadowAudiencePG(t *testing.T) {
	ctx, s, store := shadowDB(t)
	w := shadowWorker(store)
	cfg := postgresTestConfig(t)
	cfg.Web.Enabled = true
	t.Setenv(cfg.Operator.TokenEnv, "fixture")
	a, err := New(ctx, cfg)
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	a.Web.MountShadow(w)
	for _, scope := range []event.Scope{event.ScopePublic, event.ScopeRoom, event.ScopeUserPrivate, event.ScopeSystem} {
		id := string(scope) + "-canary"
		_, err = s.Events.Append(ctx, event.Event{ID: id, ThreadID: "private-room", ActorID: "actor-canary", Kind: event.KindMessage, Channel: event.ChannelLive, Text: id, Scope: scope})
		shadowCheck(t, err)
		shadowCheck(t, w.Step(ctx))
		access := p.Access{Scope: scope}
		switch scope {
		case event.ScopeRoom:
			access.Channel = event.ChannelLive
			access.ThreadID = "private-room"
		case event.ScopeSystem:
			access.OwnerPersonID = p.OwnerID
		case event.ScopeUserPrivate:
			who, e := store.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelLive, ExternalUserID: "actor-canary"})
			shadowCheck(t, e)
			access.OwnerPersonID = who.PersonID
		}
		view := c.Projection{ID: id, Body: id, Access: access, Status: c.Active, EvidenceIDs: []c.Evidence{{ID: id, BindingVersion: 1}}}
		shadowCheck(t, store.UpsertUnit(ctx, c.CognitionUnit{Projection: view, Kind: c.EpisodicNote, ValidFrom: time.Now().Add(-time.Hour)}))
		shadowCheck(t, store.UpsertEpisode(ctx, c.ParentEpisode{Projection: view}))
	}
	for _, unit := range []bool{true, false} {
		views, e := store.Views(ctx, p.Audience{}, unit, 50)
		shadowCheck(t, e)
		if len(views) != 1 || views[0].Body != "public-canary" {
			t.Fatal("受众越界")
		}
	}
	_, err = s.Events.Append(ctx, event.Event{ID: "drill", ThreadID: "other", ActorID: "external", Channel: event.ChannelLive, Text: "ask", ReplyTo: "other"})
	shadowCheck(t, err)
	shadowCheck(t, w.Step(ctx))
	if v := w.Compare(); v.Count != 5 || v.Main == 0 || v.Saved != v.Main || v.Drill != 0 {
		t.Fatal(v)
	}
	for _, path := range []string{"status", "compare"} {
		r := httptest.NewRequest("GET", "/api/shadow/"+path, nil)
		r.Header.Set("Authorization", "Bearer fixture")
		rec := httptest.NewRecorder()
		a.Web.Handler().ServeHTTP(rec, r)
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "canary") {
			t.Fatal("响应泄漏")
		}
	}
}

func TestShadowReceiptsPG(t *testing.T) {
	ctx, s, store := shadowDB(t)
	for _, id := range []string{"confirmed", "dry-fixture", "missing"} {
		proposal := action.Proposal{ID: id, IdempotencyKey: id, ThreadID: "thread", Channel: event.ChannelLive, ActorID: "self", Text: "fixture"}
		_, _, err := s.Actions.Propose(ctx, proposal)
		shadowCheck(t, err)
		_, err = s.Actions.Authorize(ctx, id, action.Decision{Allowed: true})
		shadowCheck(t, err)
		now := time.Now().UTC().Truncate(time.Microsecond)
		if id != "missing" {
			_, err = s.Actions.RecordReceipt(ctx, action.Receipt{ActionID: id, Verified: true, ReceivedAt: now, PlatformMsgID: id})
			shadowCheck(t, err)
		}
		e, ok := (action.Action{Proposal: proposal, Status: action.StatusAcked, AckedAt: &now}).AckedEvent("")
		if !ok {
			t.Fatal("回执夹具无效")
		}
		e.ID = id
		_, err = s.Events.Append(ctx, e)
		shadowCheck(t, err)
	}
	shadowCheck(t, shadowWorker(store).Step(ctx))
	for _, id := range []string{"confirmed", "dry-fixture", "missing"} {
		x, err := store.Experience(ctx, id, p.Audience{Account: p.Account{Channel: event.ChannelLive}, ThreadID: "thread"})
		shadowCheck(t, err)
		if (x.EventAuthenticity == c.ActionVerified) != (id == "confirmed") {
			t.Fatal("回执真实性异常", id)
		}
	}
}
