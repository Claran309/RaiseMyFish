package cognition

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	tokens "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

const ConsolidationKind = "shadow_cognition_consolidate"

type TriggerKind string

const (
	ExperienceTrigger TriggerKind = "experience"
	StateTrigger      TriggerKind = "state"
	IntentTrigger     TriggerKind = "intent"
)

type Partition struct {
	person.Access
	Level string
}
type Request struct {
	Partition
	RunID   string      `json:"run_id"`
	Trigger TriggerKind `json:"trigger_kind"`
}

func (r Request) Valid() bool {
	return opaqueID(r.RunID) && r.Access.Valid() && (r.Level == "l2" || r.Level == "l3") && (r.Trigger == ExperienceTrigger || r.Trigger == StateTrigger || r.Trigger == IntentTrigger)
}

type Lease struct {
	Request
	JobID, Owner string
	Generation   int64
}

func (l Lease) Attempt() string { return fmt.Sprintf("%s:%d", l.JobID, l.Generation) }
func (l Lease) Matches(payload []byte) bool {
	var r Request
	return l.Valid() && l.Owner != "" && opaqueID(l.JobID) && opaqueID(l.Attempt()) && l.Generation > 0 && json.Unmarshal(payload, &r) == nil && r == l.Request
}

type Limits struct{ Count, Page, Tokens int }

func (l Limits) Size() int { return min(l.Count, l.Page, 500) }

type Cursor struct{ Seq, Version int64 }
type EvidenceClass string

const (
	Fact        EvidenceClass = "verified_fact"
	Statement   EvidenceClass = "owner_statement"
	Claim       EvidenceClass = "user_claim"
	Inference   EvidenceClass = "model_inference"
	SelfThought EvidenceClass = "self_cognition"
)

func Classify(e ExperienceEvent) EvidenceClass {
	switch {
	case !e.Valid():
		return Inference
	case e.SourceType == OwnerDirect:
		return Statement
	case e.SourceType == UserClaim || e.SourceType == ThirdPartyHearsay:
		return Claim
	case e.ClaimVeracity == VerifiedFact:
		return Fact
	case e.EventAuthenticity == SystemObserved && e.Scope == event.ScopeSystem:
		return SelfThought
	default:
		return Inference
	}
}

type Observation struct {
	ExperienceEvent
	Thread   string
	Occurred time.Time
}
type InputDependencySet struct {
	Events   []Observation
	History  []CognitionUnit
	Bindings map[person.Account]person.ChannelIdentity
	Privacy  []string
	// 私域历史引用同样以仓储重读的原始经历为准，不采信模型或摘要声明。
	Owners map[Evidence]string
}
type InputEvent struct {
	Evidence
	Seq   int64
	Body  string
	Class EvidenceClass
}
type ReasonerInput struct {
	CoveredToSeq int64
	Partition
	Trigger                TriggerKind
	Events                 []InputEvent
	History                []CognitionUnit
	People, Sessions, Days int
}
type PartitionSnapshot struct {
	Request
	Limits                                Limits
	CoveredFromSeq, CoveredToSeq, Version int64
	Truncated                             bool
	Dependencies                          InputDependencySet
}

func (s PartitionSnapshot) Input() ReasonerInput {
	d := s.Dependencies
	in := ReasonerInput{CoveredToSeq: s.CoveredToSeq, Partition: s.Partition, Trigger: s.Trigger, History: slices.Clone(d.History)}
	for i, v := range in.History {
		in.History[i].EvidenceIDs = slices.Clone(v.EvidenceIDs)
		in.History[i].SourceTypes = slices.Clone(v.SourceTypes)
	}
	people, sessions, days := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, x := range d.Events {
		in.Events = append(in.Events, InputEvent{Evidence{x.ID, x.BindingVersion}, x.SourceSeq, x.Body, Classify(x.ExperienceEvent)})
		people[x.PersonID] = true
		if x.Thread != "" {
			sessions[string(x.Original.Channel)+":"+x.Thread] = true
		}
		if !x.Occurred.IsZero() {
			days[x.Occurred.UTC().Format(time.DateOnly)] = true
		}
	}
	in.People, in.Sessions, in.Days = len(people), len(sessions), len(days)
	return in
}
func (in ReasonerInput) Tokens() int {
	raw, err := json.Marshal(in)
	if err != nil {
		return 1 << 30
	}
	return tokens.EstimateTokens(string(raw))
}

var (
	ErrInputBudget = errors.New("input_exceeds_budget")
	ErrConflict    = errors.New("conflict")
	ErrRejected    = errors.New("rejected")
)

// BuildSnapshot 的输入已按来源顺序及分区过滤，多取一行只用于判断截断。
func BuildSnapshot(r Request, l Limits, cur Cursor, events []Observation, history []CognitionUnit) (PartitionSnapshot, error) {
	s := PartitionSnapshot{Request: r, Limits: l, CoveredFromSeq: cur.Seq, CoveredToSeq: cur.Seq, Version: cur.Version}
	d := &s.Dependencies
	d.Bindings = make(map[person.Account]person.ChannelIdentity)
	if !r.Valid() || l.Size() < 1 || l.Tokens < 1 {
		return s, ErrRejected
	}
	for _, e := range events {
		if len(d.Events) >= l.Size() {
			s.Truncated = true
			break
		}
		prev := s.CoveredToSeq
		s.CoveredToSeq = e.SourceSeq
		d.Events = append(d.Events, e)
		if s.Input().Tokens() > l.Tokens {
			s.CoveredToSeq = prev
			d.Events = d.Events[:len(d.Events)-1]
			s.Truncated = true
			if len(d.Events) == 0 {
				return s, ErrInputBudget
			}
			break
		}
		if !opaqueID(e.ID) || !e.Valid() || e.Access != r.Access || e.SourceSeq <= prev {
			return s, ErrRejected
		}
		d.Privacy = append(d.Privacy, e.ID)
	}
	return s.WithHistory(history)
}

// WithHistory 将排序后的完整目标按剩余预算纳入快照，并同步登记直接证据。
func (s PartitionSnapshot) WithHistory(history []CognitionUnit) (PartitionSnapshot, error) {
	d := &s.Dependencies
	for _, v := range history {
		if len(d.History) >= historyLimit {
			break
		}
		if v.Access != s.Access || v.Status != Active {
			return s, ErrConflict
		}
		d.History = append(d.History, v)
		if s.Input().Tokens() > s.Limits.Tokens {
			d.History = d.History[:len(d.History)-1]
			break
		}
		for _, ref := range v.EvidenceIDs {
			d.Privacy = append(d.Privacy, ref.ID)
		}
	}
	return s, nil
}
func (s *PartitionSnapshot) Bind(e ExperienceEvent, v person.ChannelIdentity) error {
	if !e.Valid() || e.Access != s.Access || e.Original != v.Account || e.BindingVersion != v.Version || e.PersonID != v.PersonID ||
		(s.Scope == event.ScopeUserPrivate || s.Scope == event.ScopeSystem) && !v.AllowPrivateChannel {
		return ErrConflict
	}
	if s.Scope == event.ScopeUserPrivate {
		if s.Dependencies.Owners == nil {
			s.Dependencies.Owners = make(map[Evidence]string)
		}
		s.Dependencies.Owners[Evidence{e.ID, e.BindingVersion}] = e.PersonID
	}
	s.Dependencies.Bindings[v.Account] = v
	return nil
}

type Change struct {
	Op    string
	Value CognitionUnit
}
type Proposal struct {
	Noop    bool
	ToSeq   int64
	Changes []Change
}
type ConsolidationReasoner interface {
	Propose(context.Context, ReasonerInput) (Proposal, Usage, error)
}
type ConsolidationCommit struct {
	Lease
	Snapshot   PartitionSnapshot
	Proposal   Proposal
	Usage      Usage
	DurationMS int64
}
type ConsolidationResult struct {
	Status string
	ToSeq  int64
}
type ConsolidationStats struct {
	Enabled    bool  `json:"enabled"`
	Success    int64 `json:"success"`
	Failures   int64 `json:"failures"`
	Pending    int64 `json:"pending"`
	UsedTokens int64 `json:"used_tokens"`
}
type ConsolidationStore interface {
	Snapshot(context.Context, Request, Limits) (PartitionSnapshot, error)
	CommitConsolidation(context.Context, ConsolidationCommit) (ConsolidationResult, error)
	Converge(context.Context, Lease) (bool, error)
	AuditFailure(context.Context, ConsolidationCommit, string) error
	ConsolidationStatus(context.Context) (ConsolidationStats, error)
}
type AppliedOp struct {
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id"`
	Op         string `json:"op"`
	Version    uint64 `json:"version"`
}

func (x ConsolidationCommit) Validate(s PartitionSnapshot) ([]AppliedOp, error) {
	p := x.Proposal
	// Truncated 描述前缀外是否还有输入，不属于本次推理依赖。
	original := x.Snapshot
	if x.Request != s.Request || original.Request != s.Request || original.Limits != s.Limits ||
		original.CoveredFromSeq != s.CoveredFromSeq || original.CoveredToSeq != s.CoveredToSeq ||
		original.Version != s.Version || !reflect.DeepEqual(original.Dependencies, s.Dependencies) {
		return nil, ErrConflict
	}
	if len(p.Changes) > 8 || p.ToSeq != s.CoveredToSeq || p.ToSeq < s.CoveredFromSeq || p.ToSeq == s.CoveredFromSeq && !p.Noop && (s.Level != "l2" || s.Trigger != IntentTrigger) || p.Noop != (len(p.Changes) == 0) {
		return nil, ErrRejected
	}
	ops := []AppliedOp{}
	seen := map[Target]bool{}
	for _, ch := range p.Changes {
		u := ch.Value
		key := Target{ID: u.ID, IsUnit: u.Kind != ""}
		if s.Level == "l2" && len(s.Dependencies.Events) == 0 && u.Kind != OpenIntent {
			return nil, ErrRejected
		}
		if seen[key] || !opaqueID(u.ID) || u.Access != s.Access || s.Level == "l2" && !s.allowedL2(ch) {
			return nil, ErrRejected
		}
		seen[key] = true
		kind := "episode"
		if key.IsUnit {
			kind = "unit"
		}
		if ch.Op == "expire" {
			if !key.IsUnit || u.Version == 0 || !u.Valid() {
				return nil, ErrRejected
			}
		} else {
			if ch.Op != "upsert" && ch.Op != "supersede" || key.IsUnit && !u.Valid() || !key.IsUnit && u.SupersedesID != "" {
				return nil, ErrRejected
			}
			if (ch.Op == "supersede") != (u.SupersedesID != "" && u.Version == 0) {
				return nil, ErrRejected
			}
			if ch.Op == "supersede" {
				old := Target{ID: u.SupersedesID, IsUnit: true}
				if !opaqueID(old.ID) || seen[old] || u.SupersedesVersion == 0 {
					return nil, ErrRejected
				}
				seen[old] = true
			}
			if u.Kind == TentativeInterest && !s.personalEvidence(u.EvidenceIDs) {
				return nil, ErrRejected
			}
			if !s.supports(u) {
				return nil, ErrRejected
			}
		}
		ops = append(ops, AppliedOp{kind, u.ID, ch.Op, u.Version + 1})
	}
	return ops, nil
}
func (s PartitionSnapshot) personalEvidence(refs []Evidence) bool {
	if s.Scope != event.ScopeUserPrivate || s.OwnerPersonID == "" || len(refs) == 0 {
		return false
	}
	for _, ref := range refs {
		if s.Dependencies.Owners[ref] != s.OwnerPersonID {
			return false
		}
	}
	return true
}

func (s PartitionSnapshot) supports(u CognitionUnit) bool {
	// 历史引用可保留，新的事实支撑必须来自本批直接输入。
	allowed := map[Evidence]bool{}
	for _, h := range s.Dependencies.History {
		if h.Status == Active && h.Access == s.Access && (s.Level == "l2" || h.ID == u.ID && h.Kind == u.Kind) {
			for _, r := range h.EvidenceIDs {
				allowed[r] = true
			}
		}
	}
	fact, owner, self := false, false, false
	for _, e := range s.Dependencies.Events {
		ref := Evidence{e.ID, e.BindingVersion}
		allowed[ref] = true
		if !slices.Contains(u.EvidenceIDs, ref) {
			continue
		}
		class := Classify(e.ExperienceEvent)
		fact = fact || class == Fact
		owner = owner || class == Statement
		self = self || class == SelfThought
	}
	for _, ref := range u.EvidenceIDs {
		if !allowed[ref] {
			return false
		}
	}
	switch u.Kind {
	case ExplicitFact:
		return fact
	case StableCognition:
		return fact || owner && len(u.EvidenceIDs) == 1 && u.Body == RebuildBody(s.direct(u))
	case SelfNarrative:
		return s.Scope == event.ScopeSystem && self
	case OpenIntent:
		return s.Level == "l2" && s.intentSupport(u) || s.Scope == event.ScopeSystem
	default:
		return true
	}
}
func (s PartitionSnapshot) direct(u CognitionUnit) []ExperienceEvent {
	var events []ExperienceEvent
	for _, e := range s.Dependencies.Events {
		if slices.Contains(u.EvidenceIDs, Evidence{e.ID, e.BindingVersion}) {
			events = append(events, e.ExperienceEvent)
		}
	}
	return events
}

// 无新增经历时只允许沿用一条活跃意图的完整证据，不能拼接或洗掉原有支撑。
func (s PartitionSnapshot) intentSupport(u CognitionUnit) bool {
	return s.Input().SupportsIntent(u.EvidenceIDs)
}

func (in ReasonerInput) SupportsIntent(refs []Evidence) bool {
	if len(in.Events) > 0 {
		return slices.ContainsFunc(in.Events, func(e InputEvent) bool { return slices.Contains(refs, e.Evidence) })
	}
	if in.Level != "l2" || in.Trigger != IntentTrigger || len(refs) == 0 {
		return false
	}
	return slices.ContainsFunc(in.History, func(h CognitionUnit) bool {
		return h.Access == in.Access && h.Kind == OpenIntent && h.Status == Active && slices.Equal(h.EvidenceIDs, refs)
	})
}

func (in ReasonerInput) CanReflect() bool {
	return len(in.Events) > 0 || in.Level == "l2" && in.Trigger == IntentTrigger && slices.ContainsFunc(in.History, func(h CognitionUnit) bool { return h.Status == Active && h.Access == in.Access && h.Kind == OpenIntent })
}

// 版本与治理标记仍由存储在写锁内做 CAS，禁止指定快照外目标。
func (s PartitionSnapshot) allowedL2(ch Change) bool {
	u := ch.Value
	if u.Kind == "" {
		return ch.Op == "upsert" && u.Version == 0
	}
	if u.Kind != EpisodicNote && u.Kind != TentativeInterest && u.Kind != OpenIntent {
		return false
	}
	if ch.Op != "upsert" {
		if len(s.Dependencies.Events) == 0 {
			return false
		}
		target := u.SupersedesID
		if ch.Op == "expire" {
			target = u.ID
		}
		if !slices.ContainsFunc(s.Dependencies.History, func(h CognitionUnit) bool {
			return h.ID == target && h.Kind == u.Kind && h.Status == Active && h.Access == s.Access
		}) {
			return false
		}
		if ch.Op == "expire" {
			return true
		}
	}
	if u.Kind == OpenIntent {
		ttl := u.ValidUntil.Sub(u.ValidFrom)
		if u.ValidFrom.IsZero() || u.ValidUntil.IsZero() || ttl < time.Second || ttl > 24*time.Hour || !s.intentSupport(u) {
			return false
		}
	}
	return u.Version == 0
}
