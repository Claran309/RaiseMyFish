package inmem

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/self"
)

// ShadowStore 令身份、影子经历和派生数据共用同一个提交边界。
type ShadowStore struct {
	hybridState
	mu *sync.RWMutex
	db *database
	consolidationState
	challenges    map[string]person.Challenge
	edges         map[string]c.StateEdge
	promises      map[string]c.Commitment
	lessons       map[string]c.ProceduralLesson
	lessonOpts    c.LessonGovernanceOptions
	selfSnapshots map[string]self.StateSnapshot
	outbox        *outboxState
	wake          chan struct{}
	accounts      map[person.Account]person.ChannelIdentity
	history       map[person.Account][]person.MergeLogEntry
	relations     map[string]person.Relationship
	experiences   map[string]c.ExperienceEvent
	bySource      map[string]string
	bySeq         map[int64]string
	tombstones    map[string]c.RedactionTombstone
	views         map[c.Target]view
	reverse       map[string]map[c.Target]bool
}

var _ person.Store = (*ShadowStore)(nil)
var _ c.Store = (*ShadowStore)(nil)

func NewShadowStore() *ShadowStore {
	return New().Shadow()
}
func newShadowStoreWithDB(db *database) *ShadowStore {
	return &ShadowStore{mu: &db.mu, db: db, consolidationState: newConsolidationState(), hybridState: newHybridState(),
		challenges: make(map[string]person.Challenge), edges: make(map[string]c.StateEdge), promises: make(map[string]c.Commitment), lessons: make(map[string]c.ProceduralLesson), selfSnapshots: make(map[string]self.StateSnapshot), outbox: newOutboxState(), wake: make(chan struct{}, 1),
		accounts:    make(map[person.Account]person.ChannelIdentity),
		history:     make(map[person.Account][]person.MergeLogEntry),
		relations:   map[string]person.Relationship{person.OwnerID: {PersonID: person.OwnerID, Role: "owner"}},
		experiences: make(map[string]c.ExperienceEvent),
		bySource:    make(map[string]string),
		bySeq:       make(map[int64]string),
		tombstones:  make(map[string]c.RedactionTombstone),
		views:       make(map[c.Target]view),
		reverse:     make(map[string]map[c.Target]bool),
	}
}

func (b *Backend) Shadow() *ShadowStore {
	b.DB.mu.Lock()
	defer b.DB.mu.Unlock()
	if b.DB.shadow != nil {
		return b.DB.shadow
	}
	b.DB.shadow = newShadowStoreWithDB(b.DB)
	return b.DB.shadow
}

func (s *ShadowStore) newPerson() string {
	p := "person:" + id.New("p")
	s.relations[p] = person.Relationship{PersonID: p, Role: "stranger"}
	return p
}

func (s *ShadowStore) ResolveOrCreate(ctx context.Context, a person.Account) (person.ChannelIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return person.ChannelIdentity{}, err
	}
	if !a.Channel.Valid() || a.ExternalUserID == "" {
		return person.ChannelIdentity{}, errors.New("账号无效")
	}
	return s.ensureIdentity(a), nil
}
func (s *ShadowStore) EnsureOwnerPrivateTrust(ctx context.Context, ch event.Channel, owners []string) error {
	if ch != event.ChannelQQ && ch != event.ChannelDM {
		return errors.New("非私聊通道")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, owner := range owners {
		owner = strings.TrimSpace(owner)
		if owner == "" {
			continue
		}
		v := s.ensureIdentity(person.Account{Channel: ch, ExternalUserID: owner})
		v.AllowPrivateChannel = true
		s.accounts[v.Account] = v
	}
	return nil
}
func (s *ShadowStore) ensureIdentity(a person.Account) person.ChannelIdentity {
	if v, ok := s.accounts[a]; ok {
		return v
	}
	// 内存回放的首次建档须可复现，解绑仍由 newPerson 创建全新主体。
	sum := sha256.Sum256([]byte(string(a.Channel) + "\x00" + a.ExternalUserID))
	key := fmt.Sprintf("person:initial-%x", sum[:16])
	s.relations[key] = person.Relationship{PersonID: key, Role: "stranger"}
	v := person.ChannelIdentity{Account: a, PersonID: key, Version: 1}
	s.accounts[a] = v
	return v
}

func (s *ShadowStore) Bind(ctx context.Context, x person.Change, to string, trust bool) (person.ChannelIdentity, error) {
	return s.change(ctx, x, person.Bind, to, trust)
}
func (s *ShadowStore) Unbind(ctx context.Context, x person.Change) (person.ChannelIdentity, error) {
	return s.change(ctx, x, person.Unbind, "", false)
}
func (s *ShadowStore) SplitMerged(ctx context.Context, x person.Change) (person.ChannelIdentity, error) {
	return s.change(ctx, x, person.Split, "", false)
}

func (s *ShadowStore) change(ctx context.Context, x person.Change, op person.Operation, to string, trust bool) (person.ChannelIdentity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.changeLocked(ctx, x, op, to, trust)
}
func (s *ShadowStore) changeLocked(ctx context.Context, x person.Change, op person.Operation, to string, trust bool) (person.ChannelIdentity, error) {
	var zero person.ChannelIdentity
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	a := x.Account
	v, ok := s.accounts[a]
	if !ok || v.Version != x.Version || x.Operator == "" || x.At.IsZero() || x.Reason == "" {
		return zero, errors.New("身份变更无效或版本过期")
	}
	log := s.history[a]
	switch op {
	case person.Unbind:
		to = s.newPerson()
	case person.Split:
		to = person.SplitTarget(log)
		if to == "" {
			return zero, errors.New("无可拆分的绑定")
		}
	case person.Bind:
		if _, exists := s.relations[to]; !exists || to == v.PersonID && trust == v.AllowPrivateChannel {
			return zero, errors.New("绑定目标无效")
		}
	}
	s.history[a] = append(log, person.MergeLogEntry{Change: x, Operation: op, FromPersonID: v.PersonID, ToPersonID: to, AllowPrivateChannel: trust})
	for _, p := range slices.Compact([]string{v.PersonID, to}) {
		r := s.relations[p]
		r.Disputed = true
		r.Version++
		r.SharedTopics = nil
		r.LastSeenByChannel = nil
		r.InteractionStyle = ""
		r.TrustBoundary = ""
		s.relations[p] = r
	}
	moved := v.PersonID != to
	if moved || v.AllowPrivateChannel && !trust {
		now := s.cognitionNow()
		for i := range s.core {
			row := &s.core[i]
			if row.original == a && row.Scope == event.ScopeUserPrivate && row.Status == "active" {
				row.Status, row.ValidUntil, row.UpdatedAt = "superseded", &now, now
			}
		}
	}
	v.PersonID = to
	v.Version++
	v.AllowPrivateChannel = trust
	s.accounts[a] = v
	// 即使经历已撤回也只改变归属，绝不重置正文与状态。
	for key, e := range s.experiences {
		if e.Original != a {
			continue
		}
		delete(s.vectors, key)
		s.experiences[key] = e.Reassign(v)
		s.invalidate(key)
	}
	s.reassignTemporal(v, moved)
	return v, nil
}

func (s *ShadowStore) MergeLog(ctx context.Context, a person.Account) ([]person.MergeLogEntry, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return slices.Clone(s.history[a]), nil
}

func cloneRelation(r person.Relationship) person.Relationship {
	r.SharedTopics = slices.Clone(r.SharedTopics)
	r.LastSeenByChannel = maps.Clone(r.LastSeenByChannel)
	return r
}

func (s *ShadowStore) Relationship(ctx context.Context, p string) (person.Relationship, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return person.Relationship{}, err
	}
	r, ok := s.relations[p]
	if !ok {
		return person.Relationship{}, errors.New("未知主体")
	}
	return cloneRelation(r), nil
}

func (s *ShadowStore) SaveRelationship(ctx context.Context, r person.Relationship) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	old, ok := s.relations[r.PersonID]
	if !ok || r.Version != old.Version || (r.Role == "owner") != (r.PersonID == person.OwnerID) {
		return errors.New("关系版本或角色无效")
	}
	r.Version++
	s.relations[r.PersonID] = cloneRelation(r)
	return nil
}

func (s *ShadowStore) visible(access person.Access, u person.Audience, participant ...string) bool {
	v, ok := s.accounts[u.Account]
	u.AllowPrivateChannel = u.AllowPrivateChannel && ok && v.PersonID == u.PersonID && v.AllowPrivateChannel
	return person.Visible(access, u, participant...)
}

// BindOwnerIdentities 新账号直接绑定，旧账号复用有审计、版本检查和经历重归属的绑定流程。
func (s *ShadowStore) BindOwnerIdentities(ctx context.Context, ch event.Channel, owners []string) error {
	trust, valid := person.OwnerBinding(ch)
	if !valid {
		return errors.New("无效主人通道")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	for _, uid := range owners {
		uid = strings.TrimSpace(uid)
		if uid == "" {
			continue
		}
		a := person.Account{Channel: ch, ExternalUserID: uid}
		v, ok := s.accounts[a]
		if !ok {
			s.accounts[a] = person.ChannelIdentity{Account: a, PersonID: person.OwnerID, Version: 1, AllowPrivateChannel: trust}
			continue
		}
		if v.PersonID == person.OwnerID && v.AllowPrivateChannel == trust {
			continue
		}
		x := person.Change{Account: a, Version: v.Version, Operator: "system:config", Reason: "配置主人账号", At: time.Now().UTC()}
		if _, err := s.changeLocked(ctx, x, person.Bind, person.OwnerID, trust); err != nil {
			return err
		}
	}
	return nil
}
