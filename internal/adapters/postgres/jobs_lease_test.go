package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/runtime/jobs"
)

func isolatedJobStore(t *testing.T, prefix string) *Store {
	t.Helper()
	baseDSN := os.Getenv("FISH_REFACTOR_DSN")
	if baseDSN == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 持久任务集成测试")
	}
	ctx := context.Background()
	admin, err := Open(ctx, baseDSN, 5*time.Second, PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := admin.Close(); closeErr != nil {
			t.Errorf("关闭管理连接失败：%v", closeErr)
		}
	})
	schema := fmt.Sprintf("%s_%d", prefix, time.Now().UTC().UnixNano())
	if err := admin.DB.WithContext(ctx).Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if dropErr := admin.DB.WithContext(context.WithoutCancel(ctx)).Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error; dropErr != nil {
			t.Errorf("清理临时 schema %s 失败：%v", schema, dropErr)
		}
	})
	store, err := Open(ctx, dsnWithSearchPath(t, baseDSN, schema), 5*time.Second, PoolOptions{MaxOpen: 6, MaxIdle: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("关闭测试存储失败：%v", closeErr)
		}
	})
	if err := Migrate(ctx, store.DB); err != nil {
		t.Fatalf("迁移失败：%v", err)
	}
	return store
}

// TestMigration0011PresenceAndMonotonicity 校验 0011 迁移存在且版本单调递增。
func TestMigration0011PresenceAndMonotonicity(t *testing.T) {
	steps, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) < 11 {
		t.Fatalf("期望至少 11 个迁移版本，实际 %d", len(steps))
	}
	step11 := steps[10]
	if step11.Version != 11 || step11.Name != "0011_jobs_lease_generation.sql" {
		t.Fatalf("版本 11 迁移文件异常：%+v", step11)
	}
}

func TestPostgresJobExpiredLeaseTakeover(t *testing.T) {
	ctx := context.Background()
	store := isolatedJobStore(t, "ef02_takeover")
	now := time.Now().UTC().Truncate(time.Microsecond)

	j, err := store.Jobs.Enqueue(ctx, "ef02-audit", json.RawMessage(`{"case":"takeover"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	if j.Generation != 0 {
		t.Fatalf("初始代次应为 0：got=%d", j.Generation)
	}

	first, err := store.Jobs.Claim(ctx, "worker-old", 1, now.Add(time.Second))
	if err != nil || len(first) != 1 || first[0].ID != j.ID {
		t.Fatalf("首次领取失败：got=%+v err=%v", first, err)
	}
	if first[0].Generation != 1 || first[0].LeaseOwner != "worker-old" || first[0].Attempts != 1 {
		t.Fatalf("首次领取元数据异常：%+v", first[0])
	}

	// 租约未过期时不可被抢占
	early, err := store.Jobs.Claim(ctx, "worker-early", 1, now.Add(30*time.Second))
	if err != nil || len(early) != 0 {
		t.Fatalf("租约未过期不应被抢占：got=%+v err=%v", early, err)
	}

	// 旧执行者退出，时钟快进 5 分钟超过 1 分钟租约
	second, err := store.Jobs.Claim(ctx, "worker-new", 1, now.Add(5*time.Minute))
	if err != nil || len(second) != 1 || second[0].ID != j.ID {
		t.Fatalf("过期租约应被新执行者接管：reclaimed=%d want=1 err=%v", len(second), err)
	}
	if second[0].Generation != 2 || second[0].LeaseOwner != "worker-new" || second[0].Attempts != 2 {
		t.Fatalf("接管后元数据异常：%+v", second[0])
	}
}

func TestPostgresJobStaleGenerationWritesAffectZeroRows(t *testing.T) {
	ctx := context.Background()
	store := isolatedJobStore(t, "ef02_stale")
	now := time.Now().UTC().Truncate(time.Microsecond)

	j, err := store.Jobs.Enqueue(ctx, "ef02-stale", json.RawMessage(`{"n":1}`), now)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Jobs.Claim(ctx, "worker-old", 1, now)
	if err != nil || len(first) != 1 {
		t.Fatalf("首次领取失败：%v", err)
	}
	oldJob := first[0]

	second, err := store.Jobs.Claim(ctx, "worker-new", 1, now.Add(2*time.Minute))
	if err != nil || len(second) != 1 {
		t.Fatalf("接管失败：%v", err)
	}
	newJob := second[0]

	// 旧执行者迟到 Renew / Complete / Retry / Dead 必须影响 0 行并返回 ErrLeaseLost
	if err := store.Jobs.Renew(ctx, oldJob.ID, oldJob.Generation, now.Add(4*time.Minute)); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("旧代次 Renew 应返回 ErrLeaseLost：got=%v", err)
	}
	if err := store.Jobs.Complete(ctx, oldJob.ID, oldJob.Generation); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("旧代次 Complete 应返回 ErrLeaseLost：got=%v", err)
	}
	if err := store.Jobs.Retry(ctx, oldJob.ID, oldJob.Generation, "stale_retry", now.Add(4*time.Minute)); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("旧代次 Retry 应返回 ErrLeaseLost：got=%v", err)
	}
	if err := store.Jobs.Dead(ctx, oldJob, "stale_dead"); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("旧代次 Dead 应返回 ErrLeaseLost：got=%v", err)
	}

	// 验证数据库状态仍由新执行者持有且死信表为 0 行
	var status, owner string
	var gen int64
	if err := store.DB.WithContext(ctx).Raw(`SELECT status, lease_owner, generation FROM job WHERE id = ?`, j.ID).
		Row().Scan(&status, &owner, &gen); err != nil {
		t.Fatal(err)
	}
	if status != string(jobs.StatusRunning) || owner != "worker-new" || gen != 2 {
		t.Fatalf("旧执行者迟到写入污染了新状态：status=%s owner=%s gen=%d", status, owner, gen)
	}
	var dlqCount int
	if err := store.DB.WithContext(ctx).Raw(`SELECT count(*) FROM dead_letter WHERE subject_id = ?`, j.ID).Scan(&dlqCount).Error; err != nil {
		t.Fatal(err)
	}
	if dlqCount != 0 {
		t.Fatalf("旧代次 Dead 不应写入 dead_letter：count=%d", dlqCount)
	}

	// 新执行者续租后完成
	if err := store.Jobs.Renew(ctx, newJob.ID, newJob.Generation, now.Add(5*time.Minute)); err != nil {
		t.Fatalf("新代次 Renew 失败：%v", err)
	}
	if err := store.Jobs.Complete(ctx, newJob.ID, newJob.Generation); err != nil {
		t.Fatalf("新代次 Complete 失败：%v", err)
	}
	// 验证死信写失败时事务原子回滚（预置同 ID dead_letter 触发主键冲突）
	j2, err := store.Jobs.Enqueue(ctx, "ef02-dlq-fail", json.RawMessage(`{"n":2}`), now)
	if err != nil {
		t.Fatal(err)
	}
	claimed2, err := store.Jobs.Claim(ctx, "worker-dlq", 1, now)
	if err != nil || len(claimed2) != 1 {
		t.Fatalf("领取 j2 失败：%v", err)
	}
	if err := store.DB.WithContext(ctx).Exec(`INSERT INTO dead_letter(id,source,subject_id,stage,error_code,payload,created_at)
		VALUES (?,?,?,?,?,'{}'::jsonb,?)`, "dlq-"+j2.ID, "job", j2.ID, j2.Kind, "preexisting", now).Error; err != nil {
		t.Fatal(err)
	}
	if err := store.Jobs.Dead(ctx, claimed2[0], "max_attempts"); err == nil {
		t.Fatal("dead_letter 写入冲突时 Dead 应返回错误")
	}
	var status2 string
	if err := store.DB.WithContext(ctx).Raw(`SELECT status FROM job WHERE id = ?`, j2.ID).Scan(&status2).Error; err != nil {
		t.Fatal(err)
	}
	if status2 != string(jobs.StatusRunning) {
		t.Fatalf("dead_letter 写入失败应回滚 job 状态，期望 running 实际 %s", status2)
	}
}

func TestPostgresJobConcurrentClaimExpiredLease(t *testing.T) {
	ctx := context.Background()
	store := isolatedJobStore(t, "ef02_conc")
	now := time.Now().UTC().Truncate(time.Microsecond)

	j, err := store.Jobs.Enqueue(ctx, "ef02-conc", json.RawMessage(`{}`), now)
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.Jobs.Claim(ctx, "worker-init", 1, now)
	if err != nil || len(first) != 1 {
		t.Fatalf("首次领取失败：%v", err)
	}

	const workers = 6
	var wg sync.WaitGroup
	results := make(chan jobs.Job, workers)
	errCh := make(chan error, workers)
	reclaimAt := now.Add(5 * time.Minute)
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)
		owner := fmt.Sprintf("worker-%d", i)
		go func() {
			defer wg.Done()
			<-start
			got, claimErr := store.Jobs.Claim(ctx, owner, 1, reclaimAt)
			if claimErr != nil {
				errCh <- claimErr
				return
			}
			for _, item := range got {
				results <- item
			}
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errCh)

	for err := range errCh {
		t.Fatalf("并发 Claim 报错：%v", err)
	}
	var claimed []jobs.Job
	for item := range results {
		claimed = append(claimed, item)
	}
	if len(claimed) != 1 || claimed[0].ID != j.ID || claimed[0].Generation != 2 {
		t.Fatalf("并发接管应恰有 1 个成功且 generation=2：got=%+v", claimed)
	}
}

func TestPostgresJobMigration0011UpgradeCompatibility(t *testing.T) {
	baseDSN := os.Getenv("FISH_REFACTOR_DSN")
	if baseDSN == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 0011 迁移兼容测试")
	}
	ctx := context.Background()
	admin, err := Open(ctx, baseDSN, 5*time.Second, PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := admin.Close(); closeErr != nil {
			t.Errorf("关闭管理连接失败：%v", closeErr)
		}
	})

	schema := fmt.Sprintf("ef02_upg_%d", time.Now().UTC().UnixNano())
	if err := admin.DB.WithContext(ctx).Exec("CREATE SCHEMA " + schema).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if dropErr := admin.DB.WithContext(context.WithoutCancel(ctx)).Exec("DROP SCHEMA IF EXISTS " + schema + " CASCADE").Error; dropErr != nil {
			t.Errorf("清理临时 schema %s 失败：%v", schema, dropErr)
		}
	})

	store, err := Open(ctx, dsnWithSearchPath(t, baseDSN, schema), 5*time.Second, PoolOptions{MaxOpen: 2, MaxIdle: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := store.Close(); closeErr != nil {
			t.Errorf("关闭测试存储失败：%v", closeErr)
		}
	})

	// 1. 仅应用 0001..0010 模拟旧库
	steps, err := migrations()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.DB.WithContext(ctx).Exec(`CREATE TABLE refactor_schema_migrations (
		version BIGINT PRIMARY KEY,
		name TEXT NOT NULL,
		checksum TEXT NOT NULL,
		applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
	)`).Error; err != nil {
		t.Fatal(err)
	}
	for _, step := range steps[:10] {
		if err := store.DB.WithContext(ctx).Exec(step.SQL).Error; err != nil {
			t.Fatalf("应用旧迁移 %d 失败：%v", step.Version, err)
		}
		if err := store.DB.WithContext(ctx).Exec(
			`INSERT INTO refactor_schema_migrations(version,name,checksum) VALUES (?,?,?)`,
			step.Version, step.Name, step.Checksum,
		).Error; err != nil {
			t.Fatal(err)
		}
	}

	// 2. 插入三条历史存量 running 行：已过期、lease_until 为 NULL、未过期
	baseNow := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	if err := store.DB.WithContext(ctx).Exec(`INSERT INTO job(id,kind,payload,status,attempts,run_at,lease_owner,lease_until,created_at,updated_at)
		VALUES
		('legacy-expired','audit','{}'::jsonb,'running',1,?,'old-1',?,?,?),
		('legacy-null-lease','audit','{}'::jsonb,'running',1,?,'old-2',NULL,?,?),
		('legacy-active','audit','{}'::jsonb,'running',1,?,'old-3',?,?,?)`,
		baseNow.Add(-10*time.Minute), baseNow.Add(-5*time.Minute), baseNow.Add(-10*time.Minute), baseNow.Add(-10*time.Minute),
		baseNow.Add(-8*time.Minute), baseNow.Add(-8*time.Minute), baseNow.Add(-8*time.Minute),
		baseNow.Add(-30*time.Second), baseNow.Add(30*time.Second), baseNow.Add(-30*time.Second), baseNow.Add(-30*time.Second),
	).Error; err != nil {
		t.Fatalf("插入历史 running 行失败：%v", err)
	}

	// 3. 升级到 0011，校验默认 generation=0 且幂等安全
	if err := Migrate(ctx, store.DB); err != nil {
		t.Fatalf("升级到 0011 失败：%v", err)
	}
	if err := Migrate(ctx, store.DB); err != nil {
		t.Fatalf("重复执行 Migrate 应幂等：%v", err)
	}
	var legacyGen int64
	if err := store.DB.WithContext(ctx).Raw(`SELECT generation FROM job WHERE id = 'legacy-expired'`).Scan(&legacyGen).Error; err != nil {
		t.Fatal(err)
	}
	if legacyGen != 0 {
		t.Fatalf("存量 running 行默认 generation 应为 0：got=%d", legacyGen)
	}

	// 4. 在 baseNow 时刻接管：应接管 legacy-expired 与 legacy-null-lease，不抢占 legacy-active
	claimed, err := store.Jobs.Claim(ctx, "worker-new", 10, baseNow)
	if err != nil {
		t.Fatal(err)
	}
	if len(claimed) != 2 {
		t.Fatalf("期望接管 2 条过期/空租约历史 running 行，实际 %d：%+v", len(claimed), claimed)
	}
	for _, c := range claimed {
		if c.Generation != 1 || c.LeaseOwner != "worker-new" {
			t.Fatalf("历史行接管后应推进 generation=1：%+v", c)
		}
		// 旧代次 0 迟到提交必须失败
		if err := store.Jobs.Complete(ctx, c.ID, 0); !errors.Is(err, jobs.ErrLeaseLost) {
			t.Fatalf("历史代次 0 迟到 Complete 应返回 ErrLeaseLost：got=%v", err)
		}
	}

	// 5. 时钟推进超过 legacy-active 租约后，也可安全接管
	later, err := store.Jobs.Claim(ctx, "worker-new-2", 10, baseNow.Add(45*time.Second))
	if err != nil || len(later) != 1 || later[0].ID != "legacy-active" || later[0].Generation != 1 {
		t.Fatalf("未过期历史行到期后应可安全接管：%+v err=%v", later, err)
	}
}

func TestPostgresJobSamePeriodRestartIdempotent(t *testing.T) {
	ctx := context.Background()
	store := isolatedJobStore(t, "ef02_restart")
	now := time.Now().UTC().Truncate(time.Microsecond)

	j, err := store.Jobs.Enqueue(ctx, "idem", json.RawMessage(`{"period":"20261209"}`), now)
	if err != nil {
		t.Fatal(err)
	}
	// 进程 A 领取后异常退出（未提交 Complete）
	first, err := store.Jobs.Claim(ctx, "proc-a", 1, now)
	if err != nil || len(first) != 1 {
		t.Fatalf("进程 A 领取失败：%v", err)
	}

	// 同周期内进程 B 重启，在租约过期后通过 Runner 接管并完成
	var execCount int
	runnerB, err := jobs.NewRunner(store.Jobs, map[string]jobs.Handler{
		"idem": func(_ context.Context, job jobs.Job) error {
			execCount++
			if job.Generation != 2 || job.LeaseOwner != "proc-b" {
				return fmt.Errorf("意外代次/持有者：gen=%d owner=%s", job.Generation, job.LeaseOwner)
			}
			return nil
		},
	}, "proc-b", 3, nil, func() time.Time { return now.Add(2 * time.Minute) })
	if err != nil {
		t.Fatal(err)
	}
	n, err := runnerB.Step(ctx, 4)
	if err != nil || n != 1 || execCount != 1 {
		t.Fatalf("进程 B 接管执行失败：n=%d exec=%d err=%v", n, execCount, err)
	}
	// 进程 A 迟到提交必须返回 ErrLeaseLost 且不改变 done 状态
	if err := store.Jobs.Complete(ctx, j.ID, first[0].Generation); !errors.Is(err, jobs.ErrLeaseLost) {
		t.Fatalf("旧进程迟到 Complete 应返回 ErrLeaseLost：got=%v", err)
	}
	var status string
	if err := store.DB.WithContext(ctx).Raw(`SELECT status FROM job WHERE id = ?`, j.ID).Scan(&status).Error; err != nil {
		t.Fatal(err)
	}
	if status != string(jobs.StatusDone) {
		t.Fatalf("最终状态应为 done：got=%s", status)
	}
}
