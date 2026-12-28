package pg

import (
	"context"
	"crypto/rand"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	basepg "RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/person"
)

var _ StoreAPI = (*Store)(nil)

// Option 配置自主经历 PG17 仓储行为。
type Option func(*Store)

// WithExactScanThreshold 覆盖小库精确扫描与 HNSW iterative_scan 的切换阈值（默认 500）。
func WithExactScanThreshold(threshold int) Option {
	return func(s *Store) {
		if threshold > 0 {
			s.exactScanThreshold = threshold
		}
	}
}

// Store 封装基于 PG17 + FORCE RLS（companion_app）的自主经历仓储。
type Store struct {
	db                 *gorm.DB
	exactScanThreshold int
}

// New 构造自主经历 PG17 仓储（构造函数注入，无全局变量）。
func New(db *gorm.DB, opts ...Option) *Store {
	s := &Store{
		db:                 db,
		exactScanThreshold: DefaultExactScanThreshold,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

func (s *Store) ensureDB() error {
	if s == nil || s.db == nil {
		return fmt.Errorf("%w: 数据库连接未初始化", ErrInvalidArgument)
	}
	return nil
}

func validateOwnerPersonID(ownerPersonID string) (string, error) {
	id := strings.TrimSpace(ownerPersonID)
	if id == "" || id == "*" {
		return "", fmt.Errorf("%w: owner_person_id 不能为空或通配符", ErrInvalidArgument)
	}
	return id, nil
}

// withTenantWriteTx 在非特权 companion_app + FORCE RLS 读写事务中执行租户操作。
func (s *Store) withTenantWriteTx(ctx context.Context, ownerPersonID string, fn func(tx *gorm.DB) error) error {
	if err := s.ensureDB(); err != nil {
		return err
	}
	owner, err := validateOwnerPersonID(ownerPersonID)
	if err != nil {
		return err
	}
	return basepg.WithScopedTxOptions(ctx, s.db, person.Audience{PersonID: owner}, basepg.ScopedTxOptions{
		TxOpts: &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: false},
	}, fn)
}

// withTenantReadTx 在非特权 companion_app + FORCE RLS 只读事务中执行租户查询。
func (s *Store) withTenantReadTx(ctx context.Context, ownerPersonID string, fn func(tx *gorm.DB) error) error {
	if err := s.ensureDB(); err != nil {
		return err
	}
	owner, err := validateOwnerPersonID(ownerPersonID)
	if err != nil {
		return err
	}
	return basepg.WithScopedTxOptions(ctx, s.db, person.Audience{PersonID: owner}, basepg.ScopedTxOptions{
		TxOpts: &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true},
	}, fn)
}

// withDispatchTx 以非特权 companion_app（空 app.person_id）调用 SECURITY DEFINER 领票函数。
func (s *Store) withDispatchTx(ctx context.Context, fn func(tx *gorm.DB) error) error {
	if err := s.ensureDB(); err != nil {
		return err
	}
	return basepg.WithScopedTxOptions(ctx, s.db, person.Audience{}, basepg.ScopedTxOptions{
		TxOpts: &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: false},
	}, fn)
}

func dbNow(tx *gorm.DB) (time.Time, error) {
	var now time.Time
	if err := tx.Raw("SELECT rmf_now() + CASE WHEN nullif(current_setting('app.sim_now',true),'') IS NULL THEN clock_timestamp()-transaction_timestamp() ELSE interval '0' END").Row().Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("读取 rmf_now() 失败: %w", err)
	}
	return now.UTC(), nil
}

func normalizeJSONObject(raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "{}", nil
	}
	if !json.Valid([]byte(trimmed)) || trimmed[0] != '{' {
		return "", fmt.Errorf("%w: JSON 字段必须为合法对象", ErrInvalidArgument)
	}
	return trimmed, nil
}

func normalizeJSONArray(raw json.RawMessage) (string, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return "[]", nil
	}
	if !json.Valid([]byte(trimmed)) || trimmed[0] != '[' {
		return "", fmt.Errorf("%w: JSON 字段必须为合法数组", ErrInvalidArgument)
	}
	return trimmed, nil
}

// formatHalfVec 校验 1024 维有限非零向量并以 float64 归一化，避免 halfvec 溢出或零范数。
func formatHalfVec(values []float32) (string, error) {
	if len(values) != EmbeddingDimensions {
		return "", fmt.Errorf("%w: 向量维度必须为 %d，实际 %d", ErrInvalidEmbedding, EmbeddingDimensions, len(values))
	}
	var squared float64
	for _, v := range values {
		fv := float64(v)
		if math.IsNaN(fv) || math.IsInf(fv, 0) {
			return "", fmt.Errorf("%w: 向量包含非有限值", ErrInvalidEmbedding)
		}
		squared += fv * fv
	}
	if squared == 0 || math.IsNaN(squared) || math.IsInf(squared, 0) {
		return "", fmt.Errorf("%w: 向量范数必须大于 0", ErrInvalidEmbedding)
	}
	norm := math.Sqrt(squared)
	buf := make([]byte, 0, len(values)*8+2)
	buf = append(buf, '[')
	for i, v := range values {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = strconv.AppendFloat(buf, float64(v)/norm, 'g', -1, 32)
	}
	buf = append(buf, ']')
	return string(buf), nil
}

func generateID(prefix string) (string, error) {
	var raw [12]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("生成随机标识失败: %w", err)
	}
	return fmt.Sprintf("%s_%d_%s", prefix, time.Now().UTC().UnixNano(), hex.EncodeToString(raw[:])), nil
}

var shanghaiTZ = time.FixedZone("UTC+8", 8*3600)

func resolveBucketDate(bucketDate time.Time, now time.Time) time.Time {
	t := bucketDate
	if t.IsZero() {
		t = now.In(shanghaiTZ)
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

func bucketDateLiteral(d time.Time) string {
	return d.Format("2006-01-02")
}

// textArray 用于以 PG text[] 形式读写字符串切片。
type textArray []string

func (a textArray) Value() (driver.Value, error) {
	if len(a) == 0 {
		return "{}", nil
	}
	parts := make([]string, 0, len(a))
	for _, item := range a {
		escaped := strings.ReplaceAll(item, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		parts = append(parts, `"`+escaped+`"`)
	}
	return "{" + strings.Join(parts, ",") + "}", nil
}

func (a *textArray) Scan(value any) error {
	if value == nil {
		*a = nil
		return nil
	}
	var raw string
	switch v := value.(type) {
	case []byte:
		raw = string(v)
	case string:
		raw = v
	default:
		return fmt.Errorf("无法扫描 text[] 类型 %T", value)
	}
	*a = parseTextArray(raw)
	return nil
}

func parseTextArray(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "{}" {
		return nil
	}
	raw = strings.TrimPrefix(raw, "{")
	raw = strings.TrimSuffix(raw, "}")
	var out []string
	var cur strings.Builder
	inQuote := false
	escaped := false
	hasToken := false
	flush := func() {
		if hasToken || cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
			hasToken = false
		}
	}
	for _, r := range raw {
		switch {
		case escaped:
			cur.WriteRune(r)
			escaped = false
			hasToken = true
		case r == '\\':
			escaped = true
		case r == '"':
			inQuote = !inQuote
			hasToken = true
		case r == ',' && !inQuote:
			flush()
		default:
			cur.WriteRune(r)
			hasToken = true
		}
	}
	flush()
	return out
}

func checkActiveKillSwitchTx(tx *gorm.DB, ownerPersonID, worldID string) (KillSwitchState, error) {
	rows, err := tx.Raw(`
		SELECT id, switch_scope, owner_person_id, world_id, scope, active, reason, updated_by, activated_at, created_at, updated_at
		FROM autonomous_kill_switches
		WHERE active = true
		  AND (
		      switch_scope = 'global'
		      OR (switch_scope = 'world' AND world_id = ?)
		      OR (switch_scope = 'owner' AND owner_person_id = ?)
		  )
		ORDER BY CASE switch_scope WHEN 'global' THEN 1 WHEN 'world' THEN 2 ELSE 3 END, id ASC`,
		strings.TrimSpace(worldID), ownerPersonID,
	).Rows()
	if err != nil {
		return KillSwitchState{}, fmt.Errorf("查询三级急停开关失败: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var state KillSwitchState
	for rows.Next() {
		ks, err := scanKillSwitch(rows)
		if err != nil {
			return KillSwitchState{}, fmt.Errorf("扫描急停开关失败: %w", err)
		}
		state.Switches = append(state.Switches, ks)
	}
	if err := rows.Err(); err != nil {
		return KillSwitchState{}, fmt.Errorf("遍历急停开关失败: %w", err)
	}
	if len(state.Switches) > 0 {
		state.Active = true
		state.EffectiveScope = state.Switches[0].SwitchScope
		state.Reason = state.Switches[0].Reason
	}
	return state, nil
}

func scanNullableTime(nt sql.NullTime) *time.Time {
	if !nt.Valid {
		return nil
	}
	u := nt.Time.UTC()
	return &u
}

func checkSessionLeaseGuard(sess Session, now time.Time, fencingToken int64, leaseOwner string, allowPreempting bool) error {
	if allowPreempting {
		if sess.Status != SessionStatusLeasedRunning && sess.Status != SessionStatusPreempting {
			return fmt.Errorf("%w: 当前状态 %s 不允许租约写入", ErrInvalidTransition, sess.Status)
		}
	} else {
		if sess.Status != SessionStatusLeasedRunning {
			return fmt.Errorf("%w: 当前状态 %s 不允许该写入", ErrInvalidTransition, sess.Status)
		}
	}
	if fencingToken <= 0 || sess.FencingToken != fencingToken {
		return fmt.Errorf("%w: 期望 token=%d 实际=%d", ErrStaleFencingToken, sess.FencingToken, fencingToken)
	}
	if owner := strings.TrimSpace(leaseOwner); owner != "" && sess.LeaseOwner != owner {
		return fmt.Errorf("%w: 持有者不匹配", ErrStaleFencingToken)
	}
	if !allowPreempting && sess.PreemptRequestedAt != nil {
		return ErrInvalidTransition
	}
	if sess.HardDeadlineAt != nil && !sess.HardDeadlineAt.After(now) {
		return ErrLeaseExpired
	}
	if sess.LeaseUntil == nil || !sess.LeaseUntil.After(now) {
		return ErrLeaseExpired
	}
	return nil
}
