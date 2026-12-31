package inmem_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"RaiseMyFish/internal/adapters/inmem"
	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

// 先限制单地址测试库，再核对服务端。仅原生 harness 同端口清单附加进程归属校验。
func ownedPG(t *testing.T, ctx context.Context) (*pg.Store, string) {
	t.Helper()
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未提供隔离 PG17")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil || !strings.HasSuffix(cfg.Database, "_test") || cfg.Port == 55432 ||
		(cfg.Host != "127.0.0.1" && cfg.Host != "localhost") || len(cfg.Fallbacks) != 0 {
		t.Fatal("拒绝非本地隔离目标")
	}
	admin, err := pg.Open(ctx, dsn, 5*time.Second, pg.PoolOptions{})
	check(t, err)
	t.Cleanup(func() {
		if err := admin.Close(); err != nil {
			t.Error(err)
		}
	})
	var valid bool
	check(t, admin.DB.WithContext(ctx).Raw(`SELECT current_database()=? AND inet_server_port()<>55432
 AND (inet_server_addr() <<= '127.0.0.0/8'::inet OR inet_server_addr()='::1'::inet OR inet_server_addr() <<= '172.16.0.0/12'::inet OR inet_server_addr() <<= '10.0.0.0/8'::inet OR inet_server_addr() <<= '192.168.0.0/16'::inet)
 AND current_setting('server_version_num')::int/10000>=17`, cfg.Database).Row().Scan(&valid))
	if !valid {
		t.Fatal("服务端不是本机 PG17+ 隔离测试库")
	}
	root, err := filepath.Abs("../../..")
	check(t, err)
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(strings.ToLower(root))))
	tmp := filepath.Join(root, ".worktree-tmp")
	runs, err := filepath.Glob(filepath.Join(tmp, "active-runs", "*.json"))
	check(t, err)
	for _, file := range runs {
		var run struct {
			Backend, WorktreeSha256, RunID, PGDataDir string
			Port, PID                                 int
		}
		raw, err := os.ReadFile(file) // #nosec G304 -- 仅枚举当前工作树的运行清单
		check(t, err)
		check(t, json.Unmarshal(raw, &run))
		if run.Backend != "local" || run.Port != int(cfg.Port) {
			continue
		}
		dir := filepath.Join(tmp, "pg17-"+run.RunID, "pgdata")
		if run.WorktreeSha256 != hash || filepath.Base(file) != run.RunID+".json" || !strings.EqualFold(dir, filepath.Clean(run.PGDataDir)) {
			t.Fatal("原生清单归属不匹配")
		}
		pid, err := os.ReadFile(filepath.Join(dir, "postmaster.pid")) // #nosec G304 -- 已核对运行记录的目录
		check(t, err)
		lines := strings.Split(string(pid), "\n")
		if len(lines) < 4 || strings.TrimSpace(lines[0]) != strconv.Itoa(run.PID) || strings.TrimSpace(lines[3]) != strconv.Itoa(run.Port) {
			t.Fatal("集群进程不匹配")
		}
		var data string
		check(t, admin.DB.WithContext(ctx).Raw(`SELECT current_setting('data_directory'), inet_server_port()=?
 AND abs(extract(epoch from pg_postmaster_start_time())-?::bigint)<5`, run.Port, strings.TrimSpace(lines[2])).Row().Scan(&data, &valid))
		if !valid || !strings.EqualFold(filepath.Clean(data), dir) {
			t.Fatal("服务端不属于当前运行")
		}
	}
	return admin, dsn
}

func isolated(t *testing.T, upgrade bool) (*pg.ShadowStore, *gorm.DB) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	t.Cleanup(cancel)
	admin, dsn := ownedPG(t, ctx)
	schema := "shadow_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	check(t, admin.DB.WithContext(ctx).Exec("CREATE SCHEMA "+schema).Error)
	t.Cleanup(func() {
		clean, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer stop()
		if err := admin.DB.WithContext(clean).Exec("DROP SCHEMA " + schema + " CASCADE").Error; err != nil {
			t.Error(err)
		}
	})
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		check(t, err)
		q := u.Query()
		q.Set("search_path", schema+",public")
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema + ",public"
	}
	store, err := pg.Open(ctx, dsn, 5*time.Second, pg.PoolOptions{})
	check(t, err)
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	db := store.DB.WithContext(ctx)
	if upgrade {
		upgradeShadow(t, ctx, db)
	}
	check(t, pg.Migrate(ctx, db))
	return pg.NewShadowStore(db), db
}

func TestPostgresShadow(t *testing.T) {
	factory := func(t *testing.T) ShadowContract { s, _ := isolated(t, false); return s }
	RunPersonContract(t, factory)
	RunCognitionContract(t, factory)
}

const appendEvent = `INSERT INTO event_log(id,dedupe_key,channel,thread_id,kind,text,occurred_at) VALUES (?,?,'qq','thread','message','synthetic',now())`

func upgradeShadow(t *testing.T, ctx context.Context, db *gorm.DB) {
	t.Helper()
	files, err := filepath.Glob("../postgres/schema/*.sql")
	check(t, err)
	if len(files) < 12 || filepath.Base(files[11]) != "0012_cognition_shadow.sql" {
		t.Fatal("缺少 0012")
	}
	check(t, db.Exec(`CREATE TABLE refactor_schema_migrations(version bigint PRIMARY KEY,name text NOT NULL,checksum text NOT NULL,applied_at timestamptz NOT NULL DEFAULT now())`).Error)
	for i, file := range files[:11] {
		data, err := os.ReadFile(file) // #nosec G304 -- 仓库迁移目录
		check(t, err)
		check(t, db.Exec(string(data)).Error)
		check(t, db.Exec("INSERT INTO refactor_schema_migrations(version,name,checksum) VALUES (?,?,?)", i+1, filepath.Base(file), fmt.Sprintf("%x", sha256.Sum256(data))).Error)
	}
	check(t, db.Exec(appendEvent, "original", "original").Error)
	check(t, pg.LegacyImportReady(ctx, db))
	// 在升级前固定旧表集合。按名称重新解析，仍能捕获旧表被删除或重建。
	var oldTables string
	check(t, db.Raw(`SELECT jsonb_agg(relname)::text FROM pg_class
 WHERE relnamespace=current_schema()::regnamespace AND relkind='r'`).Row().Scan(&oldTables))
	// 0027 的三个时间索引和 0031 的公开昵称索引单独验证，原索引仍按完整定义和顺序比较。
	snapshot := func(upgraded bool) string {
		var result string
		check(t, db.Raw(`WITH old AS (SELECT oid FROM pg_class WHERE relnamespace=current_schema()::regnamespace AND relkind='r' AND relname IN (SELECT jsonb_array_elements_text(?::jsonb)))
 SELECT jsonb_build_array(
 (SELECT jsonb_agg(to_jsonb(a) ORDER BY attrelid,attnum) FROM pg_attribute a WHERE attrelid IN (SELECT oid FROM old)),
 (SELECT jsonb_agg(pg_get_constraintdef(oid) ORDER BY oid) FROM pg_constraint WHERE conrelid IN (SELECT oid FROM old)),
 (SELECT jsonb_agg(pg_get_indexdef(indexrelid) ORDER BY indexrelid) FROM pg_index WHERE indrelid IN (SELECT oid FROM old)
  AND NOT (? AND indexrelid IN (to_regclass('idx_context_expiry'),to_regclass('idx_attempt_expiry'),to_regclass('idx_action_warm'),to_regclass('event_log_public_nickname_idx')))),
 (SELECT jsonb_agg(e) FROM event_log e))::text`, oldTables, upgraded).Row().Scan(&result))
		return result
	}
	before := snapshot(false)
	check(t, pg.Migrate(ctx, db))
	check(t, pg.Ready(ctx, db))
	check(t, pg.LegacyImportReady(ctx, db))
	var versions string
	check(t, db.Raw("SELECT string_agg(version::text,',' ORDER BY version) FROM refactor_schema_migrations WHERE version<=12").Row().Scan(&versions))
	var matched int
	check(t, db.Raw(`SELECT count(*) FROM (VALUES
 ('context_snapshot','idx_context_expiry','created_at'),
 ('delivery_attempt','idx_attempt_expiry','finished_at'),
 ('action','idx_action_warm','acked_at'),
 ('gate_decision_log','idx_gate_expiry','created_at')
) expected(tbl,idx,col)
JOIN pg_index i ON i.indrelid=to_regclass(expected.tbl) AND i.indexrelid=to_regclass(expected.idx)
WHERE i.indisvalid AND NOT i.indisunique AND i.indnatts=2
 AND split_part(pg_get_indexdef(i.indexrelid,1,true),' ',1)=expected.col
 AND split_part(pg_get_indexdef(i.indexrelid,2,true),' ',1)='id'`).Row().Scan(&matched))
	if matched != 4 {
		t.Fatalf("0027 时间索引不匹配，实际 %d", matched)
	}
	// 由同一版本 PG 规范化期望谓词，避免依赖 pg_get_expr 的空格和括号格式。
	check(t, db.Exec(`CREATE TABLE nickname_index_fixture (LIKE event_log)`).Error)
	check(t, db.Exec(`CREATE INDEX nickname_index_expected ON nickname_index_fixture(actor_name,channel)
 WHERE scope='public' AND kind='message' AND actor_id<>'' AND octet_length(actor_name) BETWEEN 1 AND 256`).Error)
	var valid bool
	check(t, db.Raw(`SELECT i.indisvalid AND NOT i.indisunique AND i.indnatts=2
 AND pg_get_indexdef(i.indexrelid,1,true)='actor_name'
 AND pg_get_indexdef(i.indexrelid,2,true)='channel'
 AND pg_get_expr(i.indpred,i.indrelid)=pg_get_expr(e.indpred,e.indrelid)
 FROM pg_index i, pg_index e WHERE i.indrelid='event_log'::regclass
 AND i.indexrelid='event_log_public_nickname_idx'::regclass
 AND e.indexrelid='nickname_index_expected'::regclass`).Row().Scan(&valid))
	if !valid {
		t.Fatal("0031 公开昵称索引不匹配")
	}
	if before != snapshot(true) || versions != "1,2,3,4,5,6,7,8,9,10,11,12" {
		t.Fatal("升级改变旧结构、数据或迁移顺序")
	}
}

func TestShadowUpgrade(t *testing.T) { isolated(t, true) }

func watermarkContract(t *testing.T, s ShadowContract, w c.WatermarkStore) {
	ctx := t.Context()
	a, _ := pair(t, s)
	check(t, s.RecordExperience(ctx, experience(a, "2", 2)))
	check(t, s.ApplyTombstone(ctx, stone(experience(a, "3", 3), c.PrivacyDelete)))
	rejected(t, w.AdvanceFastSeq(ctx, -1))
	rejected(t, w.AdvanceSafeSeq(ctx, -1))
	check(t, w.AdvanceFastSeq(ctx, 4))
	state, err := w.Watermark(ctx)
	check(t, err)
	if state != (c.WatermarkState{FastSeq: 4}) {
		t.Fatal(state)
	}
	check(t, w.AdvanceSafeSeq(ctx, 1))
	rejected(t, w.AdvanceFastSeq(ctx, 3))
	rejected(t, w.AdvanceSafeSeq(ctx, 0))
	rejected(t, w.AdvanceSafeSeq(ctx, 5))
	gaps, err := w.Gaps(ctx)
	check(t, err)
	if !slices.Equal(gaps, []c.Gap{{SourceEventID: "src-4", SourceSeq: 4}}) {
		t.Fatal(gaps)
	}
}

func TestMemoryWatermark(t *testing.T) {
	s, log := inmem.NewShadowStore(), inmem.New().EventLog
	for i := 1; i <= 5; i++ {
		id := "src-" + strconv.Itoa(i)
		_, err := log.Append(t.Context(), event.Event{ID: id, DedupeKey: id, Channel: event.ChannelQQ, ThreadID: "thread"})
		check(t, err)
	}
	watermarkContract(t, s, inmem.NewWatermarkStore(s, log))
}
func TestPGWatermark(t *testing.T) {
	s, db := isolated(t, false)
	for i := 1; i <= 5; i++ {
		id := "src-" + strconv.Itoa(i)
		check(t, db.Exec(appendEvent, id, id).Error)
	}
	watermarkContract(t, s, s)
}

// 序号 1 晚提交，2 永久空洞，3 已可见且被墓碑覆盖。第一次空结果并不安全。
func TestPGWatermarkLateCommit(t *testing.T) {
	ctx := t.Context()
	s, db := isolated(t, false)
	check(t, db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec(appendEvent, "late", "late").Error; err != nil {
			return err
		}
		check(t, db.Exec("SELECT nextval(pg_get_serial_sequence('event_log','seq'))").Error)
		check(t, db.Exec(appendEvent, "src-seen", "seen").Error)
		check(t, s.ApplyTombstone(ctx, stone(c.ExperienceEvent{SourceEventID: "src-seen"}, c.Retract)))
		check(t, s.AdvanceFastSeq(ctx, 3))
		gaps, err := s.Gaps(ctx)
		check(t, err)
		if len(gaps) != 0 {
			t.Fatal(gaps)
		}
		return nil
	}))
	gaps, err := s.Gaps(ctx)
	check(t, err)
	if !slices.Equal(gaps, []c.Gap{{SourceEventID: "late", SourceSeq: 1}}) {
		t.Fatal(gaps)
	}
}

// 在第一事务即将写表时暂停，观察第二连接确实在等该事务的 advisory 锁后才放行。
func interleave(t *testing.T, db *gorm.DB, prefix string, first, second func() error) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	reached, release := make(chan int, 1), make(chan struct{})
	var once sync.Once
	check(t, db.Callback().Raw().Before("gorm:raw").Register("shadow:pause", func(tx *gorm.DB) {
		if !strings.HasPrefix(tx.Statement.SQL.String(), prefix) {
			return
		}
		once.Do(func() {
			var pid int
			if err := tx.Statement.ConnPool.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
				t.Error(err)
				return
			}
			reached <- pid
			select {
			case <-release:
			case <-ctx.Done():
			}
		})
	}))
	defer func() { check(t, db.Callback().Raw().Remove("shadow:pause")) }()
	var workers sync.WaitGroup
	defer workers.Wait()
	defer cancel()
	a, b := make(chan error, 1), make(chan error, 1)
	workers.Go(func() { a <- first() })
	var pid int
	select {
	case pid = <-reached:
	case err := <-a:
		t.Fatalf("未到同步点 %s: %v", prefix, err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	workers.Go(func() { b <- second() })
	for {
		var waiting bool
		check(t, db.WithContext(ctx).Raw(`SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND NOT granted AND ?=ANY(pg_blocking_pids(pid)))`, pid).Row().Scan(&waiting))
		if waiting {
			break
		}
	}
	close(release)
	check(t, <-a)
	return <-b
}

func TestPGShadowInterleaving(t *testing.T) {
	for _, tc := range []struct{ name, prefix string }{
		{"record", "INSERT INTO cog_experience"}, {"delete", "INSERT INTO cog_redaction_tombstone"},
		{"link", "INSERT INTO cog_evidence_link"}, {"rebuild", "UPDATE cog_unit SET version"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, db := isolated(t, false)
			ctx := t.Context()
			a, _ := pair(t, s)
			x, y := experience(a, "x", 1), experience(a, "y", 2)
			first := func() error { return s.RecordExperience(ctx, x) }
			second := func() error { return s.ApplyTombstone(ctx, stone(x, c.PrivacyDelete)) }
			switch tc.name {
			case "delete":
				first, second = second, first
			case "link":
				check(t, first())
				first = func() error { return s.UpsertEpisode(ctx, c.ParentEpisode{Projection: projection(x)}) }
			case "rebuild":
				check(t, first())
				check(t, s.RecordExperience(ctx, y))
				put(t, s, projection(x, y))
				check(t, s.ApplyTombstone(ctx, stone(y, c.Retract)))
				first = func() error { return s.Rebuild(ctx, c.Target{ID: "item", IsUnit: true}, 2) }
			}
			err := interleave(t, db, tc.prefix, first, second)
			if tc.name == "delete" {
				rejected(t, err)
			} else {
				check(t, err)
			}
			_, err = s.Experience(ctx, x.ID, p.Audience{})
			rejected(t, err)
			rejected(t, s.RecordExperience(ctx, x))
			if tc.name == "link" || tc.name == "rebuild" {
				state, err := s.ProjectionState(ctx, c.Target{ID: "item", IsUnit: tc.name == "rebuild"})
				check(t, err)
				if state.Status != c.Retracted || len(state.EvidenceIDs) > 0 {
					t.Fatal(state)
				}
			}
		})
	}
}

func TestPGShadowIdentityCAS(t *testing.T) {
	for _, op := range []p.Operation{p.Bind, p.Unbind, p.Split} {
		t.Run(string(op), func(t *testing.T) {
			ctx := t.Context()
			s, db := isolated(t, false)
			a, b := pair(t, s)
			v, err := s.Bind(ctx, change(a), b.PersonID, true)
			check(t, err)
			write := func() error {
				var err error
				switch op {
				case p.Bind:
					_, err = s.Bind(ctx, change(v), p.OwnerID, true)
				case p.Unbind:
					_, err = s.Unbind(ctx, change(v))
				case p.Split:
					_, err = s.SplitMerged(ctx, change(v))
				}
				return err
			}
			rejected(t, interleave(t, db, "UPDATE person_channel_identity", write, write))
			log, err := s.MergeLog(ctx, v.Account)
			check(t, err)
			if len(log) != 2 || log[1].Operation != op {
				t.Fatal(log)
			}
		})
	}
}

func TestPGShadowWatermarkRace(t *testing.T) {
	ctx := t.Context()
	s, db := isolated(t, false)
	check(t, s.AdvanceFastSeq(ctx, 5))
	check(t, interleave(t, db, "UPDATE cog_shadow_watermark", func() error { return s.AdvanceSafeSeq(ctx, 3) }, func() error { return s.AdvanceFastSeq(ctx, 7) }))
	state, err := pg.NewShadowStore(db).Watermark(ctx)
	check(t, err)
	if state != (c.WatermarkState{SafeSeq: 3, FastSeq: 7}) {
		t.Fatal(state)
	}
}

func TestPGShadowRollback(t *testing.T) {
	ctx := t.Context()
	s, db := isolated(t, false)
	a, _ := pair(t, s)
	x := experience(a, "erase", 1)
	check(t, s.RecordExperience(ctx, x))
	put(t, s, projection(x))
	check(t, db.Exec(`CREATE FUNCTION fail_erasure() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'injected'; END $$;
 CREATE TRIGGER fail_erasure BEFORE UPDATE ON cog_unit FOR EACH ROW EXECUTE FUNCTION fail_erasure()`).Error)
	mark := stone(x, c.PrivacyDelete)
	if err := s.ApplyTombstone(ctx, mark); err == nil || !strings.Contains(err.Error(), "injected") {
		t.Fatalf("未触发故障 %v", err)
	}
	_, err := s.Tombstone(ctx, x.SourceEventID)
	rejected(t, err)
	got, err := s.Experience(ctx, x.ID, p.Audience{})
	check(t, err)
	if got != x {
		t.Fatal("经历未回滚")
	}
	ep, err := s.Episode(ctx, "item", p.Audience{})
	check(t, err)
	unit, err := s.Unit(ctx, "item", p.Audience{})
	check(t, err)
	for _, v := range []c.Projection{ep.Projection, unit.Projection} {
		if v.Version != 1 || v.Body != projection(x).Body || !slices.Equal(v.EvidenceIDs, projection(x).EvidenceIDs) {
			t.Fatal("条目未回滚")
		}
	}
	check(t, db.Exec("DROP TRIGGER fail_erasure ON cog_unit").Error)
	check(t, s.ApplyTombstone(ctx, mark))
	blocked(t, s, c.Retracted, nil)
}

func TestPGShadowVectors(t *testing.T) {
	ctx := t.Context()
	s, db := isolated(t, false)
	a, _ := pair(t, s)
	vector := make([]float32, 1024)
	vector[0] = 1
	for i, id := range []string{"near", "far", "missing", "private", "expired"} {
		e := experience(a, id, int64(i+1))
		if id == "private" {
			e.Access = p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: a.PersonID}
		}
		check(t, s.RecordExperience(ctx, e))
		u := c.CognitionUnit{Projection: projection(e), Kind: c.EpisodicNote}
		u.ID = id
		if id == "expired" {
			u.ValidUntil = time.Unix(1, 0)
		}
		check(t, s.UpsertUnit(ctx, u))
		if id == "missing" {
			continue
		}
		values := slices.Clone(vector)
		if id == "far" {
			values[0] = -1
		}
		for _, unit := range []bool{false, true} {
			check(t, s.SetEmbedding(ctx, id, unit, 1, values))
		}
	}
	_, err := s.Unit(ctx, "expired", p.Audience{})
	rejected(t, err)
	for _, unit := range []bool{false, true} {
		query := "UPDATE cog_experience SET embedding=?::vector WHERE id='missing'"
		if unit {
			query = "UPDATE cog_unit SET embedding=?::vector WHERE id='missing'"
		}
		for _, bad := range []string{"0", "NaN", "Infinity", "-Infinity", "dimension"} {
			values := make([]float32, 1024)
			literal := "[" + bad + strings.Repeat(",0", 1023) + "]"
			if bad == "dimension" {
				values = vector[:10]
				literal = "[1]"
			} else {
				f, err := strconv.ParseFloat(bad, 32)
				check(t, err)
				values[0] = float32(f)
			}
			rejected(t, s.SetEmbedding(ctx, "missing", unit, 1, values))
			_, err := s.Nearest(ctx, unit, p.Audience{}, values, 10)
			rejected(t, err)
			err = db.Exec(query, literal).Error
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || (bad == "0" && pgErr.Code != "23514") || (bad != "0" && !strings.HasPrefix(pgErr.Code, "22")) {
				t.Fatalf("向量 %s 未被预期的数据库防线拒绝: %v", bad, err)
			}
		}
		got, err := s.Nearest(ctx, unit, p.Audience{}, vector, 10)
		check(t, err)
		want := []string{"expired", "near", "far"}
		if unit {
			want = want[1:]
		}
		if len(got) != len(want) {
			t.Fatal(got)
		}
		for i, m := range got {
			if m.ID != want[i] || math.IsNaN(m.Distance) || math.IsInf(m.Distance, 0) {
				t.Fatal(got)
			}
		}
	}
	check(t, s.ApplyTombstone(ctx, stone(experience(a, "near", 1), c.PrivacyDelete)))
	var erased bool
	check(t, db.Raw(`SELECT bool_and(body='' AND embedding IS NULL) FROM (
 SELECT body,embedding FROM cog_unit WHERE id='near' UNION ALL SELECT body,embedding FROM cog_experience WHERE id='near') q`).Row().Scan(&erased))
	if !erased {
		t.Fatal("向量或正文残留")
	}
}
