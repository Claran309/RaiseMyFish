package self

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

// ErrUnsafeSnapshotPayload 表示快照载荷包含严禁落库的敏感凭据标记。
var ErrUnsafeSnapshotPayload = errors.New("自身状态快照禁止存放凭据或密钥")

// StateSnapshot 对应 0021 self_state_snapshot 表的领域模型。
type StateSnapshot struct {
	SnapshotKey   string          `json:"snapshot_key"`
	Domain        event.Domain    `json:"domain"`
	Scope         event.Scope     `json:"scope"`
	OwnerPersonID string          `json:"owner_person_id"`
	Channel       event.Channel   `json:"channel"`
	ThreadID      string          `json:"thread_id"`
	StateHash     string          `json:"state_hash"`
	StateJSON     json.RawMessage `json:"state_json"`
	ObservedAt    time.Time       `json:"observed_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

// SnapshotSaveResult 描述一次带 state_hash 快速零变更短路的快照写入结果。
type SnapshotSaveResult struct {
	Snapshot StateSnapshot
	Changed  bool
	Previous *StateSnapshot
}

// StateSnapshotStore 定义 PG17 与 inmem 对称实现的自身感知状态快照仓储端口。
type StateSnapshotStore interface {
	// GetSnapshot 供受控后台生产者与消费者按确定性 key 读取快照。
	GetSnapshot(ctx context.Context, key string) (StateSnapshot, error)
	// UpsertSnapshot 写入快照并在 state_hash 及元数据未变化时零变更短路返回 Changed=false。
	UpsertSnapshot(ctx context.Context, snap StateSnapshot) (SnapshotSaveResult, error)
	// CompareAndSwapSnapshot 仅在当前快照 state_hash 与 expectedHash 一致时原子更新；
	// expectedHash 为空时仅当键不存在时插入；不一致时返回 swapped=false 且不覆盖并发写入的新快照。
	CompareAndSwapSnapshot(ctx context.Context, expectedHash string, snap StateSnapshot) (SnapshotSaveResult, bool, error)
	// ListSnapshotsByDomain 供受控后台按域列举快照（按 updated_at DESC）。
	ListSnapshotsByDomain(ctx context.Context, domain event.Domain, limit int) ([]StateSnapshot, error)
	// ListSnapshotsByPrefix 按 snapshot_key 升序分页扫描指定前缀快照（afterKey 排他下界），防止大数据集饿死旧键。
	ListSnapshotsByPrefix(ctx context.Context, domain event.Domain, prefix, afterKey string, limit int) ([]StateSnapshot, error)
	// GetVisibleSnapshot 在受众 RLS 边界下读取快照（PG 走 WithScopedTx + companion_app）。
	GetVisibleSnapshot(ctx context.Context, audience person.Audience, key string) (StateSnapshot, error)
	// ListVisibleSnapshots 在受众 RLS 边界下列举快照（PG 走 WithScopedTx + companion_app）。
	ListVisibleSnapshots(ctx context.Context, audience person.Audience, domain event.Domain, limit int) ([]StateSnapshot, error)
}

var forbiddenSnapshotSecrets = []string{
	"sessdata",
	"bili_jct",
	"dedeuserid",
	"cookie",
	"authorization",
	"bearer ",
	"-----begin ",
	"private_key",
	"api_key",
	"access_token",
	"refresh_token",
}

// CanonicalStateHash 将 JSON 规范化（键排序、去空白）并计算小写十六进制 SHA-256 哈希。
func CanonicalStateHash(raw json.RawMessage) (json.RawMessage, string, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		trimmed = []byte("{}")
	}
	var decoded any
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return nil, "", fmt.Errorf("快照 JSON 无效: %w", err)
	}
	if decoded == nil {
		decoded = map[string]any{}
	}
	canonical, err := json.Marshal(decoded)
	if err != nil {
		return nil, "", fmt.Errorf("规范化快照 JSON 失败: %w", err)
	}
	sum := sha256.Sum256(canonical)
	return json.RawMessage(canonical), hex.EncodeToString(sum[:]), nil
}

// Normalize 校验并补齐快照元数据、规范化 JSON 与 SHA-256 哈希，并拦截明文凭据。
func (s StateSnapshot) Normalize(now time.Time) (StateSnapshot, error) {
	s.SnapshotKey = strings.TrimSpace(s.SnapshotKey)
	if s.SnapshotKey == "" || len(s.SnapshotKey) > 256 {
		return StateSnapshot{}, errors.New("snapshot_key 不能为空且不超过 256 字节")
	}
	switch s.Domain {
	case event.System, event.Account, event.Environment:
	default:
		return StateSnapshot{}, fmt.Errorf("快照域无效: %q", s.Domain)
	}
	if s.Scope == "" {
		s.Scope = event.ScopeSystem
	}
	if !s.Scope.Valid() {
		return StateSnapshot{}, fmt.Errorf("快照作用域无效: %q", s.Scope)
	}
	s.OwnerPersonID = strings.TrimSpace(s.OwnerPersonID)
	s.ThreadID = strings.TrimSpace(s.ThreadID)
	if s.Channel != "" && !s.Channel.Valid() {
		return StateSnapshot{}, fmt.Errorf("快照通道无效: %q", s.Channel)
	}
	switch s.Scope {
	case event.ScopeSystem:
		if s.OwnerPersonID == "" {
			s.OwnerPersonID = person.OwnerID
		}
		if s.OwnerPersonID != person.OwnerID {
			return StateSnapshot{}, errors.New("system 作用域快照仅允许归属主人主体")
		}
	case event.ScopeUserPrivate:
		if s.OwnerPersonID == "" {
			return StateSnapshot{}, errors.New("user_private 快照缺少 owner_person_id")
		}
	case event.ScopeRoom:
		if !s.Channel.Valid() || s.ThreadID == "" {
			return StateSnapshot{}, errors.New("room 快照缺少有效的 channel 或 thread_id")
		}
		s.OwnerPersonID = ""
	case event.ScopePublic:
		s.OwnerPersonID = ""
	}
	canonical, hash, err := CanonicalStateHash(s.StateJSON)
	if err != nil {
		return StateSnapshot{}, err
	}
	lowerPayload := strings.ToLower(string(canonical))
	for _, marker := range forbiddenSnapshotSecrets {
		if strings.Contains(lowerPayload, marker) {
			return StateSnapshot{}, fmt.Errorf("%w: 命中 %q", ErrUnsafeSnapshotPayload, marker)
		}
	}
	if s.StateHash != "" && s.StateHash != hash {
		return StateSnapshot{}, errors.New("state_hash 与规范化 state_json 不一致")
	}
	s.StateJSON = canonical
	s.StateHash = hash
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if s.ObservedAt.IsZero() {
		s.ObservedAt = now
	} else {
		s.ObservedAt = s.ObservedAt.UTC()
	}
	s.ObservedAt = s.ObservedAt.Truncate(time.Microsecond)
	if s.UpdatedAt.IsZero() {
		s.UpdatedAt = now
	} else {
		s.UpdatedAt = s.UpdatedAt.UTC()
	}
	s.UpdatedAt = s.UpdatedAt.Truncate(time.Microsecond)
	return s, nil
}

// SnapshotVisible 是 0021 self_state_snapshot FORCE RLS 策略的纯领域等价判定。
// privateVerified 必须由仓储复核 person_channel_identity 后传入，绝不信任调用方自声明。
func SnapshotVisible(s StateSnapshot, audience person.Audience, privateVerified bool) bool {
	audienceScope := event.ScopePublic
	if audience.Channel.Valid() && strings.TrimSpace(audience.ThreadID) != "" {
		audienceScope = event.ScopeRoom
	}
	if privateVerified {
		if strings.TrimSpace(audience.PersonID) == person.OwnerID {
			audienceScope = event.ScopeSystem
		} else if strings.TrimSpace(audience.PersonID) != "" {
			audienceScope = event.ScopeUserPrivate
		}
	}
	// 无任何有效受众上下文时 fail-closed（与 PG17 未设 GUC 一致：至少需提供合法受众或显式 public 场景）
	switch s.Scope {
	case event.ScopePublic:
		return audienceScope == event.ScopePublic || audienceScope == event.ScopeRoom ||
			audienceScope == event.ScopeUserPrivate || audienceScope == event.ScopeSystem
	case event.ScopeRoom:
		return (audienceScope == event.ScopeRoom || audienceScope == event.ScopeUserPrivate || audienceScope == event.ScopeSystem) &&
			s.Channel == audience.Channel && s.ThreadID == strings.TrimSpace(audience.ThreadID)
	case event.ScopeUserPrivate:
		return (audienceScope == event.ScopeUserPrivate || audienceScope == event.ScopeSystem) &&
			privateVerified && s.OwnerPersonID != "" && s.OwnerPersonID == strings.TrimSpace(audience.PersonID)
	case event.ScopeSystem:
		return audienceScope == event.ScopeSystem &&
			privateVerified &&
			(s.OwnerPersonID == "" || s.OwnerPersonID == person.OwnerID) &&
			strings.TrimSpace(audience.PersonID) == person.OwnerID
	default:
		return false
	}
}

// RuntimeSelfNote 表示已过 Sanitized Projector 的精简 24h 运行时自身感知条目。
type RuntimeSelfNote struct {
	EventID    string       `json:"event_id"`
	Domain     event.Domain `json:"domain"`
	Kind       event.Kind   `json:"kind"`
	Scope      event.Scope  `json:"scope"`
	Severity   int          `json:"severity"`
	Summary    string       `json:"summary"`
	ObservedAt time.Time    `json:"observed_at"`
}

// RuntimePerceptionQuery 描述向 Tier 2 动态上下文注入自身与时间节律时的查询上下文。
type RuntimePerceptionQuery struct {
	Now              time.Time
	Channel          event.Channel
	ThreadID         string
	ActorID          string
	Private          bool
	AllowOwnerSystem bool
}

// RuntimePerceptionView 承载最近 24h 的精简脱敏自身状态与时间节律，仅注入 PromptTier2Dynamic。
type RuntimePerceptionView struct {
	Billing                  Billing
	TimeSegmentKey           string            `json:"time_segment_key,omitempty"`
	TimeSegment              string            `json:"time_segment,omitempty"`
	LocalDate                string            `json:"local_date,omitempty"`
	LocalTime                string            `json:"local_time,omitempty"`
	TimeZone                 string            `json:"timezone,omitempty"`
	ThreadIdleNote           string            `json:"thread_idle_note,omitempty"`
	LastInteractionAt        time.Time         `json:"last_interaction_at,omitempty"`
	LastInteractionSameActor bool              `json:"last_interaction_same_actor,omitempty"`
	RecentSelf               []RuntimeSelfNote `json:"recent_self,omitempty"`
}

// RuntimePerceptionReader 是 contextproviders 依赖的只读运行时自身/时间感知端口。
type RuntimePerceptionReader interface {
	RuntimeView(ctx context.Context, q RuntimePerceptionQuery) RuntimePerceptionView
}
