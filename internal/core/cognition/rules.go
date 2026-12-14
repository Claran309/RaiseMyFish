package cognition

import (
	"slices"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func (e ExperienceEvent) Valid() bool {
	if e.ID == "" || !opaqueID(e.SourceEventID) || e.SourceSeq <= 0 || e.Body == "" || e.Status != Active || !e.Access.Valid() {
		return false
	}
	if e.Scope == event.ScopeUserPrivate && e.OwnerPersonID != e.PersonID || e.Scope == event.ScopeRoom && e.Channel != e.Original.Channel {
		return false
	}
	switch e.ClaimVeracity {
	case VerifiedFact:
		if e.SourceType == ThirdPartyHearsay || e.EventAuthenticity == ActionUnverified {
			return false
		}
	case UnverifiedClaim, DisputedClaim:
	default:
		return false
	}
	if e.EventAuthenticity == ActionVerified {
		return e.SourceType == VerifiedReceipt && strings.TrimSpace(e.ReceiptID) != ""
	}
	if e.ReceiptID != "" {
		return false
	}
	switch e.EventAuthenticity {
	case RecordedInbound:
		return e.SourceType == UserClaim || e.SourceType == ThirdPartyHearsay || e.SourceType == OwnerDirect && e.PersonID == person.OwnerID
	case SystemObserved, ActionUnverified:
		return e.SourceType == SystemObs
	}
	return false
}

// Reassign 只修正账号归属与权威，绝不重新激活已撤回或已擦除经历。
func (e ExperienceEvent) Reassign(v person.ChannelIdentity) ExperienceEvent {
	if v.Account != e.Original {
		return e
	}
	e.PersonID = v.PersonID
	e.BindingVersion = v.Version
	if e.Scope == event.ScopeUserPrivate {
		e.OwnerPersonID = v.PersonID
	}
	if e.SourceType == OwnerDirect && v.PersonID != person.OwnerID {
		e.SourceType = UserClaim
		if e.ClaimVeracity == VerifiedFact {
			e.ClaimVeracity = DisputedClaim
		}
	}
	return e
}

// 经历与墓碑共用来源标识约束，避免写入后无法为其建立墓碑。
func opaqueID(id string) bool {
	if len(id) == 0 || len(id) > 128 {
		return false
	}
	for _, r := range id {
		valid := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune(":._-", r)
		if !valid {
			return false
		}
	}
	return true
}

// OperatorSystem 是系统治理任务写入影子墓碑时使用的固定主体。
const OperatorSystem = "system:governance"

func (t RedactionTombstone) Valid() bool {
	trusted := t.OperatorID == person.OwnerID || t.OperatorID == OperatorSystem
	return opaqueID(t.SourceEventID) && trusted && !t.At.IsZero() &&
		(t.Operation == PrivacyDelete && t.Reason == PrivacyRequest || t.Operation == Retract && t.Reason == Correction)
}

// SupportingEvents 从仓储已核对版本和受众的证据中筛选正文依据。
// 明确事实可追溯到混合来源，但重建正文时只采用合法已核验命题。
func (kind UnitKind) SupportingEvents(events []ExperienceEvent) []ExperienceEvent {
	if kind != ExplicitFact {
		return events
	}
	var verified []ExperienceEvent
	for _, e := range events {
		if e.ClaimVeracity == VerifiedFact && e.Valid() {
			verified = append(verified, e)
		}
	}
	return verified
}

func (u CognitionUnit) Valid() bool {
	switch u.Kind {
	case ExplicitFact, EpisodicNote, TentativeInterest, StableCognition, SelfNarrative, OpenIntent:
		return u.ValidUntil.IsZero() || u.ValidUntil.After(u.ValidFrom)
	}
	return false
}

func (u CognitionUnit) Current(now time.Time) bool {
	return !now.Before(u.ValidFrom) && (u.ValidUntil.IsZero() || now.Before(u.ValidUntil))
}

// Supports 要求派生条目仅使用当前同受众证据。
func (e ExperienceEvent) Supports(ref Evidence, access person.Access) bool {
	return e.Status == Active && e.ID == ref.ID && e.BindingVersion == ref.BindingVersion && e.Access == access
}

// Invalidate 保留仍可追溯的证据，任何部分失效都先擦除旧正文。
func (p Projection) Invalidate(id string) Projection {
	p.EvidenceIDs = slices.DeleteFunc(slices.Clone(p.EvidenceIDs), func(r Evidence) bool { return r.ID == id })
	p.Body = ""
	p.Version++
	if len(p.EvidenceIDs) == 0 {
		p.Status = Retracted
	} else if p.Status == Active {
		p.Status = NeedsRebuild
	}
	return p
}

// Summarize 按主体去重，跨通道复读不增加独立来源。
func Summarize(events []ExperienceEvent) (people []string, sources []SourceType) {
	for _, e := range events {
		if !slices.Contains(people, e.PersonID) {
			people = append(people, e.PersonID)
		}
		if !slices.Contains(sources, e.SourceType) {
			sources = append(sources, e.SourceType)
		}
	}
	return
}

func RebuildBody(events []ExperienceEvent) string {
	var parts []string
	for _, e := range events {
		parts = append(parts, e.Body)
	}
	return strings.Join(parts, "\n")
}
