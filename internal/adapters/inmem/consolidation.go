package inmem

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/runtime/jobs"
)

type consolidationState struct {
	cognitionNow func() time.Time
	experiments  map[string]experimentRow
	phases       map[string]c.Ledger
	triggers     map[c.SignalKey]c.TriggerState
	watermark    c.WatermarkState
	cursors      map[c.Partition]c.Cursor
	privacy      map[string]map[c.Target]bool
	successes    map[string]c.Request
	audits       map[[2]string]c.RunAudit
	reservations map[string]c.Reservation
	windows      map[c.Window]c.Ledger
}

func newConsolidationState() consolidationState {
	return consolidationState{
		cognitionNow: time.Now,
		experiments:  make(map[string]experimentRow),
		phases:       make(map[string]c.Ledger),
		triggers:     make(map[c.SignalKey]c.TriggerState),
		cursors:      make(map[c.Partition]c.Cursor),
		privacy:      make(map[string]map[c.Target]bool),
		successes:    make(map[string]c.Request),
		audits:       make(map[[2]string]c.RunAudit),
		reservations: make(map[string]c.Reservation),
		windows:      make(map[c.Window]c.Ledger)}
}
func (s *ShadowStore) Snapshot(ctx context.Context, r c.Request, l c.Limits) (c.PartitionSnapshot, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return c.PartitionSnapshot{}, err
	}
	snap, err := s.snapshot(r, l, s.watermark.SafeSeq)
	if err != nil {
		return c.PartitionSnapshot{Request: r, Limits: l}, err
	}
	return snap, nil
}
func (s *ShadowStore) snapshot(r c.Request, l c.Limits, through int64) (c.PartitionSnapshot, error) {
	if through > s.watermark.SafeSeq {
		return c.PartitionSnapshot{}, c.ErrConflict
	}
	cur := s.cursors[r.Partition]
	if cur.Version == 0 {
		cur.Version = 1
	}
	var events []c.Observation
	for _, e := range s.experiences {
		if e.Access == r.Access && e.Status == c.Active && e.SourceSeq > cur.Seq && e.SourceSeq <= through {
			o := c.Observation{ExperienceEvent: e}
			if raw := s.db.eventsByID[e.SourceEventID]; raw.Seq == e.SourceSeq {
				o.Thread = raw.ThreadID
				o.Occurred = raw.OccurredAt.UTC()
			}
			events = append(events, o)
		}
	}
	slices.SortFunc(events, func(a, b c.Observation) int { return cmp.Compare(a.SourceSeq, b.SourceSeq) })
	snap, err := c.BuildSnapshot(r, l, cur, events, nil)
	if err != nil {
		return snap, err
	}
	recall := c.NewHistoryRecall(snap)
	now := s.cognitionNow().UTC()
	for key, v := range s.views {
		if v.Access != r.Access || v.Status != c.Active {
			continue
		}
		u := c.CognitionUnit{ValidFrom: v.from, ValidUntil: v.until}
		if !u.Current(now) {
			continue
		}
		var seq int64
		for _, ref := range v.EvidenceIDs {
			seq = max(seq, s.experiences[ref.ID].SourceSeq)
		}
		recall.Consider(key, v.Body, v.kind == c.OpenIntent, seq)
	}
	var history []c.CognitionUnit
	for _, key := range recall.Targets() {
		v := s.views[key]
		u := c.CognitionUnit{Projection: v.Projection, Kind: v.kind, ValidFrom: v.from, ValidUntil: v.until, SupersedesID: v.supersedes, SourceTypes: slices.Clone(v.sources), IndependentSourceCount: len(v.people)}
		u.EvidenceIDs = slices.Clone(v.EvidenceIDs)
		history = append(history, u)
	}
	snap, err = snap.WithHistory(history)
	if err != nil {
		return snap, err
	}
	d := &snap.Dependencies
	for _, h := range d.History {
		key := c.Target{ID: h.ID, IsUnit: h.Kind != ""}
		for id, keys := range s.privacy {
			if keys[key] {
				d.Privacy = append(d.Privacy, id)
			}
		}
	}
	slices.Sort(d.Privacy)
	d.Privacy = slices.Compact(d.Privacy)
	for _, id := range d.Privacy {
		e := s.experiences[id]
		if err := snap.Bind(e, s.accounts[e.Original]); err != nil {
			return c.PartitionSnapshot{}, err
		}
	}
	return snap, nil
}
func (s *ShadowStore) lease(l c.Lease) (jobs.Job, error) {
	j := s.db.jobs[l.JobID]
	if j.Kind != c.ConsolidationKind || j.Status != jobs.StatusRunning || j.LeaseOwner != l.Owner || j.Generation != l.Generation || j.LeaseUntil == nil || !j.LeaseUntil.After(time.Now().UTC()) || !l.Matches(j.Payload) {
		return j, jobs.ErrLeaseLost
	}
	return j, nil
}
func (s *ShadowStore) complete(l c.Lease) error {
	j, err := s.lease(l)
	if err != nil {
		return err
	}
	j.UpdatedAt = time.Now().UTC()
	if !j.LeaseUntil.After(j.UpdatedAt) {
		return jobs.ErrLeaseLost
	}
	j.Status = jobs.StatusDone
	j.LeaseOwner = ""
	j.LeaseUntil = nil
	s.db.jobs[j.ID] = j
	return nil
}
func (s *ShadowStore) Converge(ctx context.Context, l c.Lease) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	r, ok := s.successes[l.RunID]
	j := s.db.jobs[l.JobID]
	if ok && r == l.Request && j.Kind == c.ConsolidationKind && j.Generation == l.Generation && j.Status == jobs.StatusDone && l.Matches(j.Payload) {
		return true, nil
	}
	if _, err := s.lease(l); err != nil {
		return false, err
	}
	if !ok {
		return false, nil
	}
	if r != l.Request {
		return false, c.ErrConflict
	}
	return true, s.complete(l)
}
func cloneReverse(src map[string]map[c.Target]bool) map[string]map[c.Target]bool {
	out := maps.Clone(src)
	for k, v := range src {
		out[k] = maps.Clone(v)
	}
	return out
}

// 暂存区单独加锁复用原有 Upsert。只读的经历与身份索引由外层数据库锁保护。
func (s *ShadowStore) stage() *ShadowStore {
	tmp := *s
	tmp.mu = &sync.RWMutex{}
	tmp.views = maps.Clone(s.views)
	for k, v := range tmp.views {
		v.EvidenceIDs = slices.Clone(v.EvidenceIDs)
		v.people = slices.Clone(v.people)
		v.sources = slices.Clone(v.sources)
		tmp.views[k] = v
	}
	tmp.reverse = cloneReverse(s.reverse)
	tmp.privacy = cloneReverse(s.privacy)
	return &tmp
}
func (s *ShadowStore) apply(ctx context.Context, ch c.Change, ids []string) error {
	u := ch.Value
	key := c.Target{ID: u.ID, IsUnit: u.Kind != ""}
	if s.views[key].governed {
		return c.ErrConflict
	}
	if ch.Op == "expire" {
		v := s.views[key]
		if v.Status != c.Active || v.governed || v.Version != u.Version || v.Access != u.Access || v.kind != u.Kind {
			return c.ErrConflict
		}
		v.Body = ""
		v.Status = c.Expired
		v.Version++
		s.views[key] = v
		return nil
	}
	if key.IsUnit {
		if err := s.UpsertUnit(ctx, u); err != nil {
			return err
		}
	} else if err := s.UpsertEpisode(ctx, c.ParentEpisode{Projection: u.Projection}); err != nil {
		return err
	}
	for _, id := range ids {
		if s.privacy[id] == nil {
			s.privacy[id] = map[c.Target]bool{}
		}
		s.privacy[id][key] = true
	}
	return nil
}
func (s *ShadowStore) CommitConsolidation(ctx context.Context, x c.ConsolidationCommit) (c.ConsolidationResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var zero c.ConsolidationResult
	if _, err := s.lease(x.Lease); err != nil {
		return zero, err
	}
	key := [2]string{x.RunID, x.Attempt()}
	if _, ok := s.audits[key]; ok || s.successes[x.RunID].RunID != "" {
		return zero, c.ErrConflict
	}
	snap, err := s.snapshot(x.Request, x.Snapshot.Limits, x.Snapshot.CoveredToSeq)
	if err != nil {
		return zero, err
	}
	ops, err := x.Validate(snap)
	if err != nil {
		return zero, err
	}
	tmp := s.stage()
	for _, ch := range x.Proposal.Changes {
		if err := tmp.apply(ctx, ch, snap.Dependencies.Privacy); err != nil {
			return zero, err
		}
	}
	a, err := x.Audit("", ops)
	if err != nil {
		return zero, err
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	if err := s.complete(x.Lease); err != nil {
		return zero, err
	}
	s.views, s.reverse, s.privacy = tmp.views, tmp.reverse, tmp.privacy
	s.cursors[x.Partition] = c.Cursor{Seq: snap.CoveredToSeq, Version: snap.Version + 1}
	s.finishSignal(x)
	s.successes[x.RunID] = x.Request
	s.audits[key] = a
	return c.ConsolidationResult{Status: a.Status, ToSeq: a.To}, nil
}
func (s *ShadowStore) AuditFailure(ctx context.Context, x c.ConsolidationCommit, code string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := s.lease(x.Lease); err != nil {
		return err
	}
	a, err := x.Audit(code, nil)
	if err != nil {
		return err
	}
	key := [2]string{x.RunID, x.Attempt()}
	if _, ok := s.audits[key]; ok {
		return c.ErrConflict
	}
	s.audits[key] = a
	return nil
}
func (s *ShadowStore) ConsolidationStatus(ctx context.Context) (c.ConsolidationStats, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var stats c.ConsolidationStats
	stats.Success = int64(len(s.successes))
	stats.Failures = int64(len(s.audits) - len(s.successes))
	for _, r := range s.reservations {
		if r.State == "reserved" || r.State == "in_flight" {
			stats.Pending++
		}
	}
	for w, l := range s.windows {
		if w.Kind == "daily" {
			stats.UsedTokens += l.Used.Tokens
		}
	}
	return stats, ctx.Err()
}
