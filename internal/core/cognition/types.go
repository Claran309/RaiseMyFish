// Package cognition 定义影子经历及其派生视图，不改变现役事件日志。
package cognition

import (
	"time"

	"RaiseMyFish/internal/core/person"
)

type Authenticity string
type Veracity string
type SourceType string
type Status string
type UnitKind string

const (
	RecordedInbound  Authenticity = "recorded_inbound"
	ActionVerified   Authenticity = "action_verified"
	ActionUnverified Authenticity = "action_unverified"
	SystemObserved   Authenticity = "system_observed"

	VerifiedFact    Veracity = "verified_fact"
	UnverifiedClaim Veracity = "unverified_claim"
	DisputedClaim   Veracity = "disputed"
	RetractedClaim  Veracity = "retracted"

	OwnerDirect       SourceType = "owner_direct"
	VerifiedReceipt   SourceType = "verified_receipt"
	UserClaim         SourceType = "user_claim"
	ThirdPartyHearsay SourceType = "third_party_hearsay"
	SystemObs         SourceType = "system_obs"

	Active       Status = "active"
	Redacted     Status = "redacted"
	Retracted    Status = "retracted"
	Disputed     Status = "disputed"
	NeedsRebuild Status = "needs_rebuild"
	Superseded   Status = "superseded"
	Expired      Status = "expired"

	ExplicitFact      UnitKind = "explicit_fact"
	EpisodicNote      UnitKind = "episodic_note"
	TentativeInterest UnitKind = "tentative_interest"
	StableCognition   UnitKind = "stable_cognition"
	SelfNarrative     UnitKind = "self_narrative"
	OpenIntent        UnitKind = "open_intent"
)

type ExperienceEvent struct {
	ID, SourceEventID string
	SourceSeq         int64
	OccurredAt        time.Time
	Original          person.Account
	PersonID          string
	BindingVersion    uint64
	person.Access
	EventAuthenticity             Authenticity
	ClaimVeracity                 Veracity
	SourceType                    SourceType
	Status                        Status
	ReceiptID, SupersedesID, Body string
}

// Evidence 将经历 ID 与读取时的绑定版本配对，防止拆分后旧任务新建派生条目。
type Evidence struct {
	ID             string
	BindingVersion uint64
}
type Projection struct {
	ID, Body string
	person.Access
	Version     uint64
	Status      Status
	EvidenceIDs []Evidence
}
type ParentEpisode struct {
	Projection
	Participants []string
}

//nolint:revive // 沿用 ADR-01 领域术语 CognitionUnit，避免大范围跨包更名破坏契约引用。
type CognitionUnit struct {
	Projection
	Kind                   UnitKind
	SourceTypes            []SourceType
	IndependentSourceCount int
	SupersedesID           string
	SupersedesVersion      uint64
	ValidFrom, ValidUntil  time.Time
}

type Operation string
type ReasonCode string

const (
	PrivacyDelete  Operation  = "privacy_delete"
	Retract        Operation  = "retract"
	PrivacyRequest ReasonCode = "privacy_request"
	Correction     ReasonCode = "correction"
)

// RedactionTombstone 仅屏蔽影子层，现役 event_log 仍保留原文。
type RedactionTombstone struct {
	SourceEventID, OperatorID string
	Operation                 Operation
	At                        time.Time
	Reason                    ReasonCode
}
type WatermarkState struct{ FastSeq, SafeSeq int64 }

// Gap 仅含事件锚点，不携带正文。
type Gap struct {
	SourceEventID string
	SourceSeq     int64
}

func (w WatermarkState) CanAdvance(next WatermarkState) bool {
	return next.FastSeq >= w.FastSeq && next.SafeSeq >= w.SafeSeq && next.SafeSeq <= next.FastSeq
}
