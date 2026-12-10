// Package self 定义自我、在场、关系、称呼、边界与承诺的一等对象。
package self

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"
)

// AliasStatus 是称呼绑定的生命周期状态。
type AliasStatus string

const (
	AliasActive  AliasStatus = "active"
	AliasRevoked AliasStatus = "revoked"
	AliasExpired AliasStatus = "expired"
)

// AliasBinding 是本人对自身称呼的明确授权，不是围观者投票结果。
type AliasBinding struct {
	ID            string      `json:"id"`
	ThreadID      string      `json:"thread_id"`
	OwnerID       string      `json:"owner_id"`
	Alias         string      `json:"alias"`
	Scope         string      `json:"scope"`
	Source        string      `json:"source"`
	SourceEventID string      `json:"source_event_id"`
	Status        AliasStatus `json:"status"`
	EffectiveAt   time.Time   `json:"effective_at"`
	ExpiresAt     *time.Time  `json:"expires_at,omitempty"`
	RevokedAt     *time.Time  `json:"revoked_at,omitempty"`
	SupersededBy  string      `json:"superseded_by,omitempty"`
}

// Current 返回该 owner 在指定线程此刻有效的称呼；同线程后来的绑定覆盖旧绑定。
func Current(bindings []AliasBinding, threadID, ownerID string, at time.Time) (AliasBinding, bool) {
	var best AliasBinding
	found := false
	for _, b := range bindings {
		if (b.ThreadID != threadID && b.ThreadID != "") || b.OwnerID != ownerID || b.Status != AliasActive {
			continue
		}
		if b.EffectiveAt.After(at) {
			continue
		}
		if b.ExpiresAt != nil && !b.ExpiresAt.After(at) {
			continue
		}
		if !found || aliasBetter(b, best, threadID) {
			best = b
			found = true
		}
	}
	return best, found
}

// ActiveFor 返回某线程所有当前有效的称呼，按 owner 与时间排序。
func ActiveFor(bindings []AliasBinding, threadID string, at time.Time) []AliasBinding {
	byOwner := map[string]AliasBinding{}
	for _, b := range bindings {
		if (b.ThreadID != threadID && b.ThreadID != "") || b.Status != AliasActive || b.EffectiveAt.After(at) {
			continue
		}
		if b.ExpiresAt != nil && !b.ExpiresAt.After(at) {
			continue
		}
		old, ok := byOwner[b.OwnerID]
		if !ok || aliasBetter(b, old, threadID) {
			byOwner[b.OwnerID] = b
		}
	}
	out := make([]AliasBinding, 0, len(byOwner))
	for _, b := range byOwner {
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OwnerID != out[j].OwnerID {
			return out[i].OwnerID < out[j].OwnerID
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func aliasBetter(candidate, current AliasBinding, threadID string) bool {
	candidateExact := candidate.ThreadID == threadID
	currentExact := current.ThreadID == threadID
	if candidateExact != currentExact {
		return candidateExact
	}
	if candidate.EffectiveAt.After(current.EffectiveAt) {
		return true
	}
	if candidate.EffectiveAt.Before(current.EffectiveAt) {
		return false
	}
	return candidate.ID > current.ID
}

// BoundaryStatus 是边界生命周期。
type BoundaryStatus string

const (
	BoundaryActive  BoundaryStatus = "active"
	BoundaryRevoked BoundaryStatus = "revoked"
)

// Boundary 是本人明确表达的交互边界；公开解释与内部原因分离。
type Boundary struct {
	ID            string         `json:"id"`
	ThreadID      string         `json:"thread_id"`
	OwnerID       string         `json:"owner_id"`
	Kind          string         `json:"kind"`
	Text          string         `json:"text"`
	SourceEventID string         `json:"source_event_id"`
	Status        BoundaryStatus `json:"status"`
	EffectiveAt   time.Time      `json:"effective_at"`
	RevokedAt     *time.Time     `json:"revoked_at,omitempty"`
}

// ActiveBoundaries 返回某线程仍有效的边界。
func ActiveBoundaries(all []Boundary, threadID string) []Boundary {
	out := make([]Boundary, 0, len(all))
	for _, b := range all {
		if b.ThreadID == threadID && b.Status == BoundaryActive {
			out = append(out, b)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].OwnerID != out[j].OwnerID {
			return out[i].OwnerID < out[j].OwnerID
		}
		return out[i].EffectiveAt.Before(out[j].EffectiveAt)
	})
	return out
}

// CommitmentStatus 是承诺生命周期。
type CommitmentStatus string

const (
	CommitmentOpen      CommitmentStatus = "open"
	CommitmentFulfilled CommitmentStatus = "fulfilled"
	CommitmentAbandoned CommitmentStatus = "abandoned"
	CommitmentExpired   CommitmentStatus = "expired"
)

// Commitment 是主体对某人做出的可追溯承诺。
type Commitment struct {
	ID                string           `json:"id"`
	ThreadID          string           `json:"thread_id"`
	OwnerID           string           `json:"owner_id"`
	RecipientID       string           `json:"recipient_id"`
	Text              string           `json:"text"`
	DueAt             *time.Time       `json:"due_at,omitempty"`
	Status            CommitmentStatus `json:"status"`
	SourceEventID     string           `json:"source_event_id"`
	FulfilledByAction string           `json:"fulfilled_by_action,omitempty"`
	CreatedAt         time.Time        `json:"created_at"`
	UpdatedAt         time.Time        `json:"updated_at"`
}

// OpenCommitments 返回某线程中仍未结清的承诺。
func OpenCommitments(all []Commitment, threadID string) []Commitment {
	out := make([]Commitment, 0, len(all))
	for _, c := range all {
		if c.ThreadID == threadID && c.Status == CommitmentOpen {
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].DueAt == nil && out[j].DueAt == nil {
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		}
		if out[i].DueAt == nil {
			return false
		}
		if out[j].DueAt == nil {
			return true
		}
		return out[i].DueAt.Before(*out[j].DueAt)
	})
	return out
}

// Relationship 是主体对某个人的关系状态，不是围观者投票结果。
type Relationship struct {
	ThreadID         string    `json:"thread_id"`
	ActorID          string    `json:"actor_id"`
	DisplayName      string    `json:"display_name"`
	Familiarity      float64   `json:"familiarity"`
	Trust            float64   `json:"trust"`
	Affinity         float64   `json:"affinity"`
	Tension          float64   `json:"tension"`
	InteractionCount int64     `json:"interaction_count"`
	LastInteraction  time.Time `json:"last_interaction"`
	Summary          string    `json:"summary"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// NormalizeRelationship 把关系值限制在有界区间。
func NormalizeRelationship(r Relationship) Relationship {
	r.Familiarity = clamp01(r.Familiarity)
	r.Trust = clamp01(r.Trust)
	r.Affinity = clamp01(r.Affinity)
	r.Tension = clamp01(r.Tension)
	r.ActorID = strings.TrimSpace(r.ActorID)
	r.DisplayName = strings.TrimSpace(r.DisplayName)
	r.Summary = strings.TrimSpace(r.Summary)
	return r
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// ErrNotFound 表示自我对象不存在。
var ErrNotFound = errors.New("自我对象不存在")

// Clock 是领域服务的可注入时钟。
type Clock func() time.Time

// Repository 汇总自我层持久化端口；实现由 adapters 提供。
type Repository interface {
	AliasStore
	BoundaryStore
	CommitmentStore
	RelationshipStore
	PresenceStore
	StateStore
	NarrativeStore
	GrowthStore
}

// AliasStore 保存称呼绑定。
type AliasStore interface {
	ActiveAliases(context.Context, string, time.Time) ([]AliasBinding, error)
	SaveAliases(context.Context, []AliasBinding) error
}

// BoundaryStore 保存边界。
type BoundaryStore interface {
	ActiveBoundaries(context.Context, string) ([]Boundary, error)
	SaveBoundaries(context.Context, []Boundary) error
}

// CommitmentStore 保存承诺。
type CommitmentStore interface {
	OpenCommitments(context.Context, string) ([]Commitment, error)
	SaveCommitments(context.Context, []Commitment) error
}

// RelationshipStore 保存关系卡。
type RelationshipStore interface {
	// GetRelationship 为展示读取指定线程的关系，可回退到同一人物的全局行。
	GetRelationship(context.Context, string, string) (Relationship, error)
	// UpdateRelationshipSummary 只写指定线程和人物的摘要，名称用于新行初始化。
	UpdateRelationshipSummary(ctx context.Context, threadID, actorID, displayName, summary string, at time.Time) error
}
