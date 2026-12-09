# 持久任务队列（Jobs）契约

## Job 结构

```go
type Job struct {
    ID         string
    Kind       string
    Payload    json.RawMessage
    Status     Status // ready / running / done / dead
    Attempts   int
    Generation int64  // 单调递增领取/租约代次，入队初始为 0，每次 Claim 递增 1
    RunAt      time.Time
    LeaseOwner string
    LeaseUntil *time.Time
    LastError  string
    CreatedAt  time.Time
    UpdatedAt  time.Time
}
```

## Store 端口

```go
type Store interface {
    Enqueue(ctx context.Context, kind string, payload json.RawMessage, runAt time.Time) (Job, error)
    Claim(ctx context.Context, owner string, limit int, now time.Time) ([]Job, error)
    Renew(ctx context.Context, id string, generation int64, leaseUntil time.Time) error
    Complete(ctx context.Context, id string, generation int64) error
    Retry(ctx context.Context, id string, generation int64, code string, runAt time.Time) error
    Dead(ctx context.Context, job Job, code string) error
    ListDead(ctx context.Context, limit int) ([]Job, error)
}
```

## 租约接管与代次校验语义

1. **领取与过期接管（`Claim`）**：
   - 允许领取 `status = 'ready' AND run_at <= now` 的就绪任务，以及 `status = 'running' AND (lease_until IS NULL OR lease_until <= now)` 的过期租约任务（含历史存量 `running` 行）。
   - PostgreSQL 必须使用单条 `SELECT ... FOR UPDATE SKIP LOCKED` + `UPDATE ... RETURNING` 原子完成状态更新、`attempts + 1`、`generation + 1`、`lease_owner` 与 `lease_until = now + DefaultLeaseDuration` 写入。
   - `Runner.Step` 按实际空闲槽位逐条领取（单槽位 `limit = 1` 循环，最多处理调用方指定的 `limit` 条），避免批量囤积导致排在后方的任务未执行即租约过期。

2. **代次校验与失租错误（`Renew` / `Complete` / `Retry` / `Dead`）**：
   - 所有运行态提交操作必须在仓储层原子校验 `WHERE id = ? AND status = 'running' AND generation = ?`。
   - 代次不匹配或任务已不在 `running` 状态时，影响 `0` 行并返回 `jobs.ErrLeaseLost`，绝不覆写新执行者结果。
   - `Dead` 必须在同一事务内先完成代次校验的 `job` 状态更新，再写入 `dead_letter`；若死信写入失败则回滚 `job` 状态并返回错误。

3. **续租与错误传播（`Runner`）**：
   - 慢任务执行期间由后台受控 goroutine 定时调用 `Renew` 续租；若续租返回 `ErrLeaseLost`，立即取消处理器上下文并向上返回失租错误，不触发 `Complete`、`Retry` 或 `Dead`。
   - `Runner.dead` 显式返回写死信错误，不吞错。
