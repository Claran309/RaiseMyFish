package context

import (
	"context"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

// RuntimeKey 用规范 person ID 作所有者，公开和房间资料可不指定个人。
type RuntimeKey struct {
	Scope             event.Scope
	Channel           event.Channel
	ThreadID, OwnerID string
}

func (k RuntimeKey) Allows(a person.Audience) bool {
	if !k.Channel.Valid() || k.Channel != a.Channel || k.ThreadID == "" || k.ThreadID != a.ThreadID || strings.TrimSpace(k.ThreadID) != k.ThreadID {
		return false
	}
	if strings.TrimSpace(k.OwnerID) != k.OwnerID || k.OwnerID != "" && k.OwnerID != a.PersonID {
		return false
	}
	switch k.Scope {
	case event.ScopePublic, event.ScopeRoom:
		return !a.IsPrivate
	case event.ScopeUserPrivate, event.ScopeSystem:
		return k.OwnerID != "" && (k.Scope != event.ScopeSystem || k.OwnerID == person.OwnerID) && a.PrivateSession() && a.AllowPrivateChannel && strings.TrimSpace(a.ExternalUserID) != ""
	}
	return false
}

type ToolArtifact struct {
	RuntimeKey
	ID, ToolName, Content string
	ByteSize, TokenEst    int
	CreatedAt             time.Time
}

type ArtifactStore interface {
	SaveArtifact(context.Context, person.Audience, ToolArtifact) error
	ReadArtifact(ctx context.Context, a person.Audience, key RuntimeKey, id string, offsetRunes, limitRunes int) (ToolArtifact, bool, error)
}

type SideConstraint struct {
	Kind      string    `json:"kind"`
	Content   string    `json:"content"`
	SourceSeq int64     `json:"source_seq"`
	UpdatedAt time.Time `json:"updated_at"`
}

type CompactionSnapshot struct {
	RuntimeKey
	ID                                    string
	StartSeq, EndSeq                      int64
	SummaryText                           string
	SideConstraints                       []SideConstraint
	SourceTokenCount, CompactedTokenCount int
	TailKeepTurns, ThrashCount            int
	CreatedAt                             time.Time
}

func (s *CompactionSnapshot) Normalize() bool {
	if s.TailKeepTurns == 0 {
		s.TailKeepTurns = 14
	}
	if s.SideConstraints == nil {
		s.SideConstraints = []SideConstraint{}
	}
	return s.ID != "" && s.StartSeq > 0 && s.EndSeq >= s.StartSeq && s.SourceTokenCount >= 0 && s.CompactedTokenCount >= 0 && s.ThrashCount >= 0 && s.TailKeepTurns >= 12 && s.TailKeepTurns <= 16
}

type CompactionStore interface {
	SaveCompaction(context.Context, person.Audience, CompactionSnapshot) error
	LatestCompaction(context.Context, person.Audience, RuntimeKey) (CompactionSnapshot, bool, error)
	ListCompactions(context.Context, person.Audience, RuntimeKey, int) ([]CompactionSnapshot, error)
}
