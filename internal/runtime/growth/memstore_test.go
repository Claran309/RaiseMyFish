package growth_test

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
)

type memGrowthStore struct {
	mu          sync.Mutex
	jobs        map[string]*c.GrowthExtractionJob
	jobOrder    []string
	leases      map[string]*c.GrowthConsolidationLease
	ledger      []c.PersonaLedgerEntry
	renewCount  int
	preemptNext bool
}

func newMemGrowthStore() *memGrowthStore {
	return &memGrowthStore{
		jobs:   make(map[string]*c.GrowthExtractionJob),
		leases: make(map[string]*c.GrowthConsolidationLease),
	}
}

func leaseKey(owner, scope string) string { return owner + "|" + scope }

func (m *memGrowthStore) EnqueueExtractionJob(_ context.Context, job c.GrowthExtractionJob) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	expectedCS, err := c.DeriveConsolidationScope(job.Scope, job.OwnerPersonID)
	if err != nil {
		return err
	}
	if cs := strings.TrimSpace(job.ConsolidationScope); cs != "" && cs != expectedCS {
		return c.ErrGrowthScopeViolation
	}
	job.ConsolidationScope = expectedCS
	if _, dup := m.jobs[job.ID]; dup {
		return c.ErrGrowthDuplicateJob
	}
	cp := job
	if cp.Status == "" {
		cp.Status = c.GrowthJobPending
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	m.jobs[cp.ID] = &cp
	m.jobOrder = append(m.jobOrder, cp.ID)
	return nil
}

func (m *memGrowthStore) ClaimPhase1Job(_ context.Context, ownerToken string, leaseTTL time.Duration) (*c.GrowthJobClaim, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	for _, id := range m.jobOrder {
		j := m.jobs[id]
		if j.Scope == event.ScopeSystem {
			continue
		}
		claimable := (j.Status == c.GrowthJobPending && (j.NextRetryAt == nil || !j.NextRetryAt.After(now))) ||
			(j.Status == c.GrowthJobFailed && (j.NextRetryAt == nil || !j.NextRetryAt.After(now))) ||
			(j.Status == c.GrowthJobRunning && j.LeaseUntil != nil && !j.LeaseUntil.After(now))
		if !claimable {
			continue
		}
		j.Status = c.GrowthJobRunning
		j.FencingToken++
		j.OwnershipToken = ownerToken
		lu := now.Add(leaseTTL)
		j.LeaseUntil = &lu
		j.Attempts++
		cp := *j
		return &c.GrowthJobClaim{
			Job:            cp,
			FencingToken:   j.FencingToken,
			OwnershipToken: j.OwnershipToken,
			LeaseUntil:     lu,
		}, nil
	}
	return nil, nil
}

func (m *memGrowthStore) CompletePhase1Job(_ context.Context, jobID string, fencingToken int64, ownerToken string, res c.GrowthExtractionResult) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	j, ok := m.jobs[jobID]
	if !ok || j.Status != c.GrowthJobRunning || j.FencingToken != fencingToken || j.OwnershipToken != ownerToken ||
		j.LeaseUntil == nil || !j.LeaseUntil.After(now) {
		return c.ErrFencingTokenMismatch
	}
	if res.Status == "noop" {
		j.Status = c.GrowthJobNoop
		j.NoopReason = res.Reason
	} else {
		j.Status = c.GrowthJobExtracted
	}
	raw, _ := json.Marshal(res)
	j.ExtractedJSON = raw
	j.ExtractedAt = &now
	j.LeaseUntil = nil
	return nil
}

func (m *memGrowthStore) FailPhase1Job(_ context.Context, jobID string, fencingToken int64, ownerToken, errMsg string, nextRetryAt *time.Time, deadLetter bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	j, ok := m.jobs[jobID]
	if !ok || j.Status != c.GrowthJobRunning || j.FencingToken != fencingToken || j.OwnershipToken != ownerToken ||
		j.LeaseUntil == nil || !j.LeaseUntil.After(now) {
		return c.ErrFencingTokenMismatch
	}
	if deadLetter {
		j.Status = c.GrowthJobDeadLetter
	} else {
		j.Status = c.GrowthJobFailed
	}
	j.LastError = errMsg
	j.NextRetryAt = nextRetryAt
	j.LeaseUntil = nil
	return nil
}

func (m *memGrowthStore) AcquirePhase2Lease(_ context.Context, ownerPersonID, consolidationScope, ownerToken string, leaseTTL time.Duration) (*c.GrowthLeaseClaim, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	k := leaseKey(canonOwner, canonScope)
	l, ok := m.leases[k]
	if !ok {
		l = &c.GrowthConsolidationLease{
			OwnerPersonID:      canonOwner,
			ConsolidationScope: canonScope,
			Status:             c.GrowthLeaseIdle,
		}
		m.leases[k] = l
	}
	if l.Status == c.GrowthLeaseDeadLetter {
		return nil, nil
	}
	canAcquire := l.Status == c.GrowthLeaseIdle ||
		(l.Status == c.GrowthLeaseBackoff && (l.NextRetryAt == nil || !l.NextRetryAt.After(now))) ||
		(l.Status == c.GrowthLeaseRunning && l.LeaseUntil != nil && !l.LeaseUntil.After(now))
	if !canAcquire {
		return nil, nil
	}
	l.Status = c.GrowthLeaseRunning
	l.FencingToken++
	l.OwnershipToken = ownerToken
	lu := now.Add(leaseTTL)
	l.LeaseUntil = &lu
	hb := now
	l.HeartbeatAt = &hb
	cp := *l
	return &c.GrowthLeaseClaim{
		Lease:          cp,
		FencingToken:   l.FencingToken,
		OwnershipToken: l.OwnershipToken,
		LeaseUntil:     lu,
	}, nil
}

func (m *memGrowthStore) RenewPhase2Lease(_ context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, leaseTTL time.Duration) (time.Time, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return time.Time{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	l, ok := m.leases[leaseKey(canonOwner, canonScope)]
	if !ok || l.Status != c.GrowthLeaseRunning || l.FencingToken != fencingToken || l.OwnershipToken != ownerToken ||
		l.LeaseUntil == nil || !l.LeaseUntil.After(now) {
		return time.Time{}, c.ErrFencingTokenMismatch
	}
	if m.preemptNext {
		m.preemptNext = false
		l.FencingToken++
		l.OwnershipToken = "preempting-worker"
		return time.Time{}, c.ErrFencingTokenMismatch
	}
	lu := now.Add(leaseTTL)
	l.LeaseUntil = &lu
	l.HeartbeatAt = &now
	m.renewCount++
	return lu, nil
}

func (m *memGrowthStore) ListPendingExtractions(_ context.Context, ownerPersonID, consolidationScope string, limit int) ([]c.GrowthExtractionJob, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []c.GrowthExtractionJob
	for _, id := range m.jobOrder {
		j := m.jobs[id]
		if j.Status != c.GrowthJobExtracted || j.ConsolidatedAt != nil {
			continue
		}
		if j.Scope == event.ScopeSystem || j.ConsolidationScope != canonScope {
			continue
		}
		if c.IsPrivateDMScope(canonScope) {
			if j.Scope != event.ScopeUserPrivate || j.OwnerPersonID != canonOwner {
				continue
			}
		} else {
			if j.Scope != event.ScopePublic && j.Scope != event.ScopeRoom && j.Scope != c.GrowthScopeSelf {
				continue
			}
		}
		out = append(out, *j)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *memGrowthStore) ListPendingExtractionsByIDs(_ context.Context, ownerPersonID, consolidationScope string, jobIDs []string) ([]c.GrowthExtractionJob, error) {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return nil, err
	}
	if len(jobIDs) == 0 {
		return nil, nil
	}
	want := make(map[string]struct{}, len(jobIDs))
	for _, raw := range jobIDs {
		if id := strings.TrimSpace(raw); id != "" {
			want[id] = struct{}{}
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []c.GrowthExtractionJob
	for _, id := range m.jobOrder {
		if _, ok := want[id]; !ok {
			continue
		}
		j := m.jobs[id]
		if j.Status != c.GrowthJobExtracted || j.ConsolidatedAt != nil {
			continue
		}
		if j.Scope == event.ScopeSystem || j.ConsolidationScope != canonScope {
			continue
		}
		if c.IsPrivateDMScope(canonScope) {
			if j.Scope != event.ScopeUserPrivate || j.OwnerPersonID != canonOwner {
				continue
			}
		} else if j.Scope != event.ScopePublic && j.Scope != event.ScopeRoom && j.Scope != c.GrowthScopeSelf {
			continue
		}
		out = append(out, *j)
	}
	return out, nil
}

func (m *memGrowthStore) ListReadyPhase2Scopes(_ context.Context, limit int) ([]c.GrowthScopeTarget, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	type group struct {
		target   c.GrowthScopeTarget
		jobs     []c.GrowthExtractionJob
		earliest time.Time
	}
	groups := make(map[string]*group)
	for _, id := range m.jobOrder {
		j := m.jobs[id]
		if j.Status != c.GrowthJobExtracted || j.ConsolidatedAt != nil || j.Scope == event.ScopeSystem {
			continue
		}
		owner := j.OwnerPersonID
		if j.ConsolidationScope == c.ConsolidationScopeGlobal {
			owner = c.ConsolidationGlobalOwner
		}
		canonOwner, canonScope, err := c.CanonicalizePhase2Scope(owner, j.ConsolidationScope)
		if err != nil {
			continue
		}
		k := leaseKey(canonOwner, canonScope)
		g, ok := groups[k]
		if !ok {
			g = &group{
				target: c.GrowthScopeTarget{
					OwnerPersonID:      canonOwner,
					ConsolidationScope: canonScope,
				},
			}
			groups[k] = g
		}
		g.jobs = append(g.jobs, *j)
		ts := j.CreatedAt
		if j.ExtractedAt != nil && !j.ExtractedAt.IsZero() {
			ts = *j.ExtractedAt
		}
		if g.earliest.IsZero() || (!ts.IsZero() && ts.Before(g.earliest)) {
			g.earliest = ts
		}
	}
	ready := make([]*group, 0, len(groups))
	for k, g := range groups {
		var lastCons *time.Time
		if l, ok := m.leases[k]; ok {
			if l.Status == c.GrowthLeaseDeadLetter {
				continue
			}
			leaseAvail := l.Status == c.GrowthLeaseIdle ||
				(l.Status == c.GrowthLeaseBackoff && (l.NextRetryAt == nil || !l.NextRetryAt.After(now))) ||
				(l.Status == c.GrowthLeaseRunning && l.LeaseUntil != nil && !l.LeaseUntil.After(now))
			if !leaseAvail {
				continue
			}
			lastCons = l.LastConsolidatedAt
		}
		if ok, _ := c.ShouldRunPhase2(now, lastCons, g.jobs); !ok {
			continue
		}
		ready = append(ready, g)
	}
	sort.Slice(ready, func(i, j int) bool {
		if !ready[i].earliest.Equal(ready[j].earliest) {
			return ready[i].earliest.Before(ready[j].earliest)
		}
		if ready[i].target.ConsolidationScope != ready[j].target.ConsolidationScope {
			return ready[i].target.ConsolidationScope < ready[j].target.ConsolidationScope
		}
		return ready[i].target.OwnerPersonID < ready[j].target.OwnerPersonID
	})
	if limit > 0 && len(ready) > limit {
		ready = ready[:limit]
	}
	out := make([]c.GrowthScopeTarget, 0, len(ready))
	for _, g := range ready {
		out = append(out, g.target)
	}
	return out, nil
}

func (m *memGrowthStore) CommitPhase2Consolidation(_ context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string, consumedJobIDs []string, entries []c.PersonaLedgerEntry) error {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	l, ok := m.leases[leaseKey(canonOwner, canonScope)]
	if !ok || l.Status != c.GrowthLeaseRunning || l.FencingToken != fencingToken || l.OwnershipToken != ownerToken ||
		l.LeaseUntil == nil || !l.LeaseUntil.After(now) {
		return c.ErrFencingTokenMismatch
	}
	for _, entry := range entries {
		if err := c.ValidateLedgerEntryForConsolidation(canonOwner, canonScope, entry); err != nil {
			return err
		}
	}
	seenIDs := make(map[string]struct{}, len(consumedJobIDs))
	targets := make([]*c.GrowthExtractionJob, 0, len(consumedJobIDs))
	for _, id := range consumedJobIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			return c.ErrGrowthConsumeMismatch
		}
		if _, dup := seenIDs[id]; dup {
			return c.ErrGrowthConsumeMismatch
		}
		seenIDs[id] = struct{}{}
		j, exists := m.jobs[id]
		if !exists || j.Status != c.GrowthJobExtracted || j.ConsolidatedAt != nil || j.ConsolidationScope != canonScope {
			return c.ErrGrowthConsumeMismatch
		}
		if c.IsPrivateDMScope(canonScope) {
			if j.Scope != event.ScopeUserPrivate || j.OwnerPersonID != canonOwner {
				return c.ErrGrowthConsumeMismatch
			}
		} else if j.Scope != event.ScopePublic && j.Scope != event.ScopeRoom && j.Scope != c.GrowthScopeSelf {
			return c.ErrGrowthConsumeMismatch
		}
		targets = append(targets, j)
	}

	m.ledger = append(m.ledger, entries...)
	for _, j := range targets {
		j.Status = c.GrowthJobConsolidated
		j.ConsolidatedAt = &now
	}
	l.Status = c.GrowthLeaseIdle
	l.LeaseUntil = nil
	l.LastConsolidatedAt = &now
	l.ConsecutiveFailures = 0
	l.NextRetryAt = nil
	l.LastError = ""
	l.DeadLetterPayload = nil
	return nil
}

func (m *memGrowthStore) FailPhase2Lease(_ context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken, errMsg string, nextRetryAt *time.Time, deadLetter bool, failedJobIDs []string, deadPayload json.RawMessage) error {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	l, ok := m.leases[leaseKey(canonOwner, canonScope)]
	if !ok || l.Status != c.GrowthLeaseRunning || l.FencingToken != fencingToken || l.OwnershipToken != ownerToken ||
		l.LeaseUntil == nil || !l.LeaseUntil.After(now) {
		return c.ErrFencingTokenMismatch
	}
	if deadLetter {
		seenIDs := make(map[string]struct{}, len(failedJobIDs))
		targets := make([]*c.GrowthExtractionJob, 0, len(failedJobIDs))
		for _, id := range failedJobIDs {
			id = strings.TrimSpace(id)
			if id == "" {
				return c.ErrGrowthConsumeMismatch
			}
			if _, dup := seenIDs[id]; dup {
				return c.ErrGrowthConsumeMismatch
			}
			seenIDs[id] = struct{}{}
			j, exists := m.jobs[id]
			if !exists || j.Status != c.GrowthJobExtracted || j.ConsolidatedAt != nil || j.ConsolidationScope != canonScope {
				return c.ErrGrowthConsumeMismatch
			}
			targets = append(targets, j)
		}
		for _, j := range targets {
			j.Status = c.GrowthJobDeadLetter
			j.LastError = errMsg
		}
		l.Status = c.GrowthLeaseIdle
		l.ConsecutiveFailures = 0
		l.LeaseUntil = nil
		l.NextRetryAt = nil
		l.LastError = errMsg
		l.DeadLetterPayload = deadPayload
		return nil
	}
	l.ConsecutiveFailures++
	l.LeaseUntil = nil
	l.LastError = errMsg
	l.NextRetryAt = nextRetryAt
	l.DeadLetterPayload = deadPayload
	l.Status = c.GrowthLeaseBackoff
	return nil
}

func (m *memGrowthStore) ResetPhase2LeaseFailures(_ context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string) error {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	l, ok := m.leases[leaseKey(canonOwner, canonScope)]
	if !ok || l.Status != c.GrowthLeaseRunning || l.FencingToken != fencingToken || l.OwnershipToken != ownerToken ||
		l.LeaseUntil == nil || !l.LeaseUntil.After(now) {
		return c.ErrFencingTokenMismatch
	}
	l.Status = c.GrowthLeaseIdle
	l.LeaseUntil = nil
	l.ConsecutiveFailures = 0
	l.NextRetryAt = nil
	l.LastError = ""
	l.DeadLetterPayload = nil
	return nil
}

func (m *memGrowthStore) ReleasePhase2Lease(_ context.Context, ownerPersonID, consolidationScope string, fencingToken int64, ownerToken string) error {
	canonOwner, canonScope, err := c.CanonicalizePhase2Scope(ownerPersonID, consolidationScope)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	l, ok := m.leases[leaseKey(canonOwner, canonScope)]
	if !ok || l.Status != c.GrowthLeaseRunning || l.FencingToken != fencingToken || l.OwnershipToken != ownerToken ||
		l.LeaseUntil == nil || !l.LeaseUntil.After(now) {
		return c.ErrFencingTokenMismatch
	}
	l.Status = c.GrowthLeaseIdle
	l.LeaseUntil = nil
	return nil
}

type extractorFunc func(context.Context, c.GrowthExtractRequest) (c.GrowthExtractionResult, error)

func (f extractorFunc) Extract(ctx context.Context, req c.GrowthExtractRequest) (c.GrowthExtractionResult, error) {
	return f(ctx, req)
}

type consolidatorFunc func(context.Context, c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error)

func (f consolidatorFunc) ConsolidateStep(ctx context.Context, req c.GrowthConsolidateStepRequest) (c.GrowthStepResult, error) {
	return f(ctx, req)
}

type triggerFeedFunc func(context.Context, time.Time, time.Duration, int) ([]c.GrowthTriggerEvent, error)

func (f triggerFeedFunc) PollGrowthTriggers(ctx context.Context, now time.Time, quietWindow time.Duration, limit int) ([]c.GrowthTriggerEvent, error) {
	return f(ctx, now, quietWindow, limit)
}

type staticPressure struct {
	degrade bool
	reason  string
}

func (p staticPressure) ShouldDegrade(context.Context) (bool, string) { return p.degrade, p.reason }

type recordingMaint struct {
	calls atomic.Int32
}

func (r *recordingMaint) RunDeterministicMaintenance(context.Context, string, string) error {
	r.calls.Add(1)
	return nil
}

func seedReadyPhase2Jobs(t *testing.T, store *memGrowthStore) {
	t.Helper()
	t0 := time.Now().UTC().Add(-45 * time.Minute)
	for i := 0; i < 5; i++ {
		ts := t0.Add(time.Duration(i) * time.Minute)
		if err := store.EnqueueExtractionJob(context.Background(), c.GrowthExtractionJob{
			ID:                 "ext-" + string(rune('a'+i)),
			OwnerPersonID:      "person:owner",
			Scope:              c.GrowthScopeSelf,
			ConsolidationScope: c.ConsolidationScopeGlobal,
			Status:             c.GrowthJobExtracted,
			ExtractedAt:        &ts,
			CreatedAt:          ts,
		}); err != nil {
			t.Fatal(err)
		}
	}
}
