package pg

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

var (
	// ErrNotFound 表示目标记录不存在或受 FORCE RLS 隔离不可见。
	ErrNotFound = errors.New("自主经历记录不存在")
	// ErrActiveSessionExists 表示同角色同世界已存在活跃或待恢复会话。
	ErrActiveSessionExists = errors.New("同角色同世界已存在活跃或待恢复会话")
	// ErrStaleFencingToken 表示写入携带的 fencing_token 或 lease_owner 已过期被接管。
	ErrStaleFencingToken = errors.New("围栏令牌或租约持有者已过期")
	// ErrLeaseExpired 表示会话租约已过期，禁止继续写入。
	ErrLeaseExpired = errors.New("会话租约已过期")
	// ErrInvalidTransition 表示会话状态流转非法。
	ErrInvalidTransition = errors.New("会话状态迁移非法")
	// ErrBudgetExceeded 表示触及单会话或日度硬预算上限。
	ErrBudgetExceeded = errors.New("触及自主经历硬预算上限")
	// ErrReservationExpired 表示预算预留单已超时被僵尸回收。
	ErrReservationExpired = errors.New("预算预留单已过期回收")
	// ErrReservationNotPending 表示预算预留单状态不是 pending 或结算参数冲突。
	ErrReservationNotPending = errors.New("预算预留单已结算或状态冲突")
	// ErrKillSwitchActive 表示命中 global/world/owner 三级急停开关。
	ErrKillSwitchActive = errors.New("命中自主经历三级急停开关")
	// ErrInvalidEvidence 表示经历引用的证据步骤不存在或不属于当前会话。
	ErrInvalidEvidence = errors.New("自主经历引用的证据步骤无效")
	// ErrInvalidEmbedding 表示向量维度、范数或模型标识非法。
	ErrInvalidEmbedding = errors.New("自主经历向量或模型标识无效")
	// ErrInvalidArgument 表示调用入参不合法。
	ErrInvalidArgument = errors.New("自主经历仓储参数非法")
)

func isPGConstraint(err error, code, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code && pgErr.ConstraintName == constraint
}
