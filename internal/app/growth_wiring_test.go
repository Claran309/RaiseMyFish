package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
)

type fakeAppGrowthStore struct {
	mu         sync.Mutex
	jobs       map[string]*cognition.GrowthExtractionJob
	jobOrder   []string
	leases     map[string]*cognition.GrowthConsolidationLease
	ledger     []cognition.PersonaLedgerEntry
	triggers   []cognition.GrowthTriggerEvent
	maintCalls atomic.Int32
	pollCalls  atomic.Int32
	evidence   map[string]cognition.PersonaEvidence
}

func newFakeAppGrowthStore() *fakeAppGrowthStore {
	return &fakeAppGrowthStore{
		jobs:     make(map[string]*cognition.GrowthExtractionJob),
		leases:   make(map[string]*cognition.GrowthConsolidationLease),
		evidence: make(map[string]cognition.PersonaEvidence),
	}
}

func (f *fakeAppGrowthStore) PollGrowthTriggers(context.Context, time.Time, time.Duration, int) ([]cognition.GrowthTriggerEvent, error) {
	f.pollCalls.Add(1)
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]cognition.GrowthTriggerEvent(nil), f.triggers...), nil
}

func (f *fakeAppGrowthStore) RunDeterministicMaintenance(context.Context, string, string) error {
	f.maintCalls.Add(1)
	return nil
}

func (f *fakeAppGrowthStore) EnqueueExtractionJob(_ context.Context, job cognition.GrowthExtractionJob) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, dup := f.jobs[job.ID]; dup {
		return cognition.ErrGrowthDuplicateJob
	}
	cp := job
	if cp.Status == "" {
		cp.Status = cognition.GrowthJobPending
	}
	if cp.CreatedAt.IsZero() {
		cp.CreatedAt = time.Now().UTC()
	}
	f.jobs[cp.ID] = &cp
	f.jobOrder = append(f.jobOrder, cp.ID)
	return nil
}

func (f *fakeAppGrowthStore) ClaimPhase1Job(_ context.Context, ownerToken string, leaseTTL time.Duration) (*cognition.GrowthJobClaim, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	now := time.Now().UTC()
	for _, id := range f.jobOrder {
		j := f.jobs[id]
		if j.Status != cognition.GrowthJobPending {
			continue
		}
		j.Status = cognition.GrowthJobRunning
		j.FencingToken++
		j.OwnershipToken = ownerToken
		lu := now.Add(leaseTTL)
		j.LeaseUntil = &lu
		j.Attempts++
		cp := *j
		return &cognition.GrowthJobClaim{Job: cp, FencingToken: j.FencingToken, OwnershipToken: j.OwnershipToken, LeaseUntil: lu}, nil
	}
	return nil, nil
}

func (f *fakeAppGrowthStore) CompletePhase1Job(_ context.Context, jobID string, fencingToken int64, ownerToken string, res cognition.GrowthExtractionResult) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[jobID]
	if !ok || j.FencingToken != fencingToken || j.OwnershipToken != ownerToken {
		return cognition.ErrFencingTokenMismatch
	}
	if res.Status == "noop" {
		j.Status = cognition.GrowthJobNoop
	} else {
		j.Status = cognition.GrowthJobExtracted
	}
	raw, _ := json.Marshal(res)
	j.ExtractedJSON = raw
	old := time.Now().UTC().Add(-25 * time.Hour)
	j.ExtractedAt = &old
	j.LeaseUntil = nil
	return nil
}

func (f *fakeAppGrowthStore) FailPhase1Job(_ context.Context, jobID string, fencingToken int64, ownerToken, errMsg string, nextRetryAt *time.Time, deadLetter bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[jobID]
	if !ok || j.FencingToken != fencingToken || j.OwnershipToken != ownerToken {
		return cognition.ErrFencingTokenMismatch
	}
	if deadLetter {
		j.Status = cognition.GrowthJobDeadLetter
	} else {
		j.Status = cognition.GrowthJobFailed
	}
	j.LastError = errMsg
	j.NextRetryAt = nextRetryAt
	j.LeaseUntil = nil
	return nil
}

func (f *fakeAppGrowthStore) AcquirePhase2Lease(_ context.Context, owner, scope, ownerToken string, leaseTTL time.Duration) (*cognition.GrowthLeaseClaim, error) {
	canonOwner, canonScope, err := cognition.CanonicalizePhase2Scope(owner, scope)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := canonOwner + "|" + canonScope
	l, ok := f.leases[k]
	if !ok {
		l = &cognition.GrowthConsolidationLease{OwnerPersonID: canonOwner, ConsolidationScope: canonScope, Status: cognition.GrowthLeaseIdle}
		f.leases[k] = l
	}
	if l.Status != cognition.GrowthLeaseIdle {
		return nil, nil
	}
	l.Status = cognition.GrowthLeaseRunning
	l.FencingToken++
	l.OwnershipToken = ownerToken
	lu := time.Now().UTC().Add(leaseTTL)
	l.LeaseUntil = &lu
	cp := *l
	return &cognition.GrowthLeaseClaim{Lease: cp, FencingToken: l.FencingToken, OwnershipToken: l.OwnershipToken, LeaseUntil: lu}, nil
}

func (f *fakeAppGrowthStore) RenewPhase2Lease(_ context.Context, owner, scope string, fencingToken int64, ownerToken string, leaseTTL time.Duration) (time.Time, error) {
	canonOwner, canonScope, err := cognition.CanonicalizePhase2Scope(owner, scope)
	if err != nil {
		return time.Time{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.leases[canonOwner+"|"+canonScope]
	if l == nil || l.FencingToken != fencingToken || l.OwnershipToken != ownerToken {
		return time.Time{}, cognition.ErrFencingTokenMismatch
	}
	lu := time.Now().UTC().Add(leaseTTL)
	l.LeaseUntil = &lu
	return lu, nil
}

func (f *fakeAppGrowthStore) ListPendingExtractions(_ context.Context, owner, scope string, limit int) ([]cognition.GrowthExtractionJob, error) {
	_, canonScope, err := cognition.CanonicalizePhase2Scope(owner, scope)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []cognition.GrowthExtractionJob
	for _, id := range f.jobOrder {
		j := f.jobs[id]
		if j.Status == cognition.GrowthJobExtracted && j.ConsolidatedAt == nil && j.ConsolidationScope == canonScope {
			out = append(out, *j)
		}
	}
	return out, nil
}

func (f *fakeAppGrowthStore) ListPendingExtractionsByIDs(ctx context.Context, owner, scope string, _ []string) ([]cognition.GrowthExtractionJob, error) {
	return f.ListPendingExtractions(ctx, owner, scope, 50)
}

func (f *fakeAppGrowthStore) ListReadyPhase2Scopes(_ context.Context, _ int) ([]cognition.GrowthScopeTarget, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[string]bool{}
	var out []cognition.GrowthScopeTarget
	for _, id := range f.jobOrder {
		j := f.jobs[id]
		if j.Status != cognition.GrowthJobExtracted || j.ConsolidatedAt != nil {
			continue
		}
		owner := j.OwnerPersonID
		if j.ConsolidationScope == cognition.ConsolidationScopeGlobal {
			owner = cognition.ConsolidationGlobalOwner
		}
		k := owner + "|" + j.ConsolidationScope
		if !seen[k] {
			seen[k] = true
			out = append(out, cognition.GrowthScopeTarget{OwnerPersonID: owner, ConsolidationScope: j.ConsolidationScope})
		}
	}
	return out, nil
}

func (f *fakeAppGrowthStore) CommitPhase2Consolidation(_ context.Context, owner, scope string, fencingToken int64, ownerToken string, consumedJobIDs []string, entries []cognition.PersonaLedgerEntry) error {
	canonOwner, canonScope, err := cognition.CanonicalizePhase2Scope(owner, scope)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.leases[canonOwner+"|"+canonScope]
	if l == nil || l.FencingToken != fencingToken || l.OwnershipToken != ownerToken {
		return cognition.ErrFencingTokenMismatch
	}
	for _, entry := range entries {
		evMap := make(map[string]cognition.PersonaEvidence, len(entry.EvidenceEpisodeIDs))
		for _, eid := range entry.EvidenceEpisodeIDs {
			if ev, ok := f.evidence[eid]; ok {
				ev.Current = true
				evMap[eid] = ev
			}
		}
		change, err := cognition.DecidePersona(cognition.PersonaContext{
			Owner: canonOwner, ConsolidationScope: canonScope, Evidence: evMap,
		}, entry)
		if err != nil {
			return err
		}
		if change.Insert != nil {
			f.ledger = append(f.ledger, *change.Insert)
		}
	}
	now := time.Now().UTC()
	for _, jid := range consumedJobIDs {
		if j := f.jobs[jid]; j != nil {
			j.Status = cognition.GrowthJobConsolidated
			j.ConsolidatedAt = &now
		}
	}
	l.Status = cognition.GrowthLeaseIdle
	l.LastConsolidatedAt = &now
	l.LeaseUntil = nil
	return nil
}

func (f *fakeAppGrowthStore) FailPhase2Lease(_ context.Context, owner, scope string, fencingToken int64, ownerToken, errMsg string, nextRetryAt *time.Time, _ bool, _ []string, _ json.RawMessage) error {
	canonOwner, canonScope, err := cognition.CanonicalizePhase2Scope(owner, scope)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.leases[canonOwner+"|"+canonScope]
	if l == nil || l.FencingToken != fencingToken || l.OwnershipToken != ownerToken {
		return cognition.ErrFencingTokenMismatch
	}
	l.Status = cognition.GrowthLeaseBackoff
	l.LastError = errMsg
	l.NextRetryAt = nextRetryAt
	l.LeaseUntil = nil
	return nil
}

func (f *fakeAppGrowthStore) ResetPhase2LeaseFailures(_ context.Context, owner, scope string, fencingToken int64, ownerToken string) error {
	return f.ReleasePhase2Lease(context.Background(), owner, scope, fencingToken, ownerToken)
}

func (f *fakeAppGrowthStore) ReleasePhase2Lease(_ context.Context, owner, scope string, fencingToken int64, ownerToken string) error {
	canonOwner, canonScope, err := cognition.CanonicalizePhase2Scope(owner, scope)
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	l := f.leases[canonOwner+"|"+canonScope]
	if l == nil || l.FencingToken != fencingToken || l.OwnershipToken != ownerToken {
		return cognition.ErrFencingTokenMismatch
	}
	l.Status = cognition.GrowthLeaseIdle
	l.LeaseUntil = nil
	return nil
}

func newGrowthTestStores(gs *fakeAppGrowthStore) Stores {
	b := inmem.New()
	return Stores{
		Events: b.EventLog, Scenes: b.Scenes, Self: b.Self, Memory: b.Memory,
		Actions: b.Actions, Attention: b.Attention, Contexts: b.Contexts,
		Injections: b.Injections, Operator: b.Operator, Audit: b.Audit,
		Usage: b.Usage, Social: b.Social, Viewer: b.Viewer,
		Jobs: b.Jobs, ChannelModes: b.ChannelModes, Continuity: b.Continuity,
		Growth: gs,
	}
}

func TestAppGrowthWiringDefaultOffNoKeyDegradeHighLoadAndRunShutdown(t *testing.T) {
	ctx := t.Context()
	personaDir := writeM3TestPersonaDir(t)

	// 1. 默认关闭（Growth.Enabled=false）
	gsOff := newFakeAppGrowthStore()
	cfgOff := configv2.Default()
	cfgOff.Persona.Dir = personaDir
	cfgOff.Web.Enabled = false
	cfgOff.Watch.Enabled = false
	appOff, err := newWithStores(ctx, cfgOff, newGrowthTestStores(gsOff), nil, nil)
	if err != nil {
		t.Fatalf("默认配置装配失败: %v", err)
	}
	defer func() { _ = appOff.Close(context.WithoutCancel(ctx)) }()
	if appOff.Growth != nil {
		t.Fatal("默认关闭时 App.Growth 必须为 nil")
	}

	// 2. 开启但无 key -> 优雅降级（不报错、不调 HTTP、可调度确定性维护并优雅退出）
	t.Setenv("FISH_GROWTH_MISSING_KEY", "")
	var noKeyHTTPCalls atomic.Int32
	noKeySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		noKeyHTTPCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer noKeySrv.Close()

	gsNoKey := newFakeAppGrowthStore()
	gsNoKey.triggers = []cognition.GrowthTriggerEvent{{
		Source: cognition.GrowthTriggerSessionSettled, SignalKey: "nokey-sig",
		Scope: event.ScopePublic, Channel: event.ChannelQQ, ThreadID: "room-nk",
		SourceExperienceIDs: []string{"nk-ep-1"}, RawPayload: "无 key 时不得拉取入队",
	}}
	cfgNoKey := configv2.Default()
	cfgNoKey.Persona.Dir = personaDir
	cfgNoKey.Web.Enabled = false
	cfgNoKey.Watch.Enabled = false
	cfgNoKey.Growth.Enabled = true
	cfgNoKey.LLM.BaseURL = noKeySrv.URL + "/v1"
	cfgNoKey.Growth.Model = "growth-test-model"
	cfgNoKey.Growth.APIKeyEnv = "FISH_GROWTH_MISSING_KEY"
	cfgNoKey.Growth.TickSeconds = 1

	appNoKey, err := newWithStores(ctx, cfgNoKey, newGrowthTestStores(gsNoKey), nil, nil)
	if err != nil {
		t.Fatalf("无 key 时应优雅降级而非装配失败: %v", err)
	}
	defer func() { _ = appNoKey.Close(context.WithoutCancel(ctx)) }()
	appNoKey.growthTick = 20 * time.Millisecond
	if appNoKey.Growth == nil || !appNoKey.growthLLMDegraded {
		t.Fatal("无 key 时应保留 GrowthService 并标记 LLM 降级")
	}

	runCtx1, cancel1 := context.WithCancel(ctx)
	runDone1 := make(chan error, 1)
	go func() { runDone1 <- appNoKey.Run(runCtx1, 50*time.Millisecond) }()
	waitFor(t, 2*time.Second, func() bool { return gsNoKey.maintCalls.Load() >= 1 })
	cancel1()
	if err := <-runDone1; err != nil {
		t.Fatalf("无 key 降级模式退出失败: %v", err)
	}
	if noKeyHTTPCalls.Load() != 0 || gsNoKey.pollCalls.Load() != 0 || len(gsNoKey.jobs) != 0 {
		t.Fatalf("无 key 降级模式严禁发起 HTTP 或拉取入队: http=%d polls=%d jobs=%d",
			noKeyHTTPCalls.Load(), gsNoKey.pollCalls.Load(), len(gsNoKey.jobs))
	}

	// 3. 完整主链：开启 + key + mock HTTP + 触发拉取 -> Phase 1 -> Phase 2 -> 四道门控落库 + 优雅退出 + 前台高负载降级
	t.Setenv("FISH_GROWTH_TEST_KEY", "synthetic-app-growth-test-key")
	var httpStep atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := httpStep.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_, _ = w.Write([]byte(`{"id":"a1","model":"growth-indep","choices":[{"message":{"role":"assistant","content":"{\"status\":\"extracted\",\"summary\":\"三次提到爱喝龙井\",\"candidates\":[{\"layer\":\"L2_PREF\",\"canonical_key\":\"pref.longjing\",\"statement\":\"喜欢喝龙井\"}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":100,"completion_tokens":30}}`))
			return
		}
		_, _ = w.Write([]byte(`{"id":"a2","model":"growth-indep","choices":[{"message":{"role":"assistant","content":"{\"done\":true,\"proposals\":[{\"layer\":\"L2_PREF\",\"canonical_key\":\"pref.longjing\",\"statement\":\"喜欢喝龙井\",\"evidence_episode_ids\":[\"app-ep-1\",\"app-ep-2\",\"app-ep-3\"],\"delta_stance\":0.1,\"delta_confidence\":0.1}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":220,"completion_tokens":60}}`))
	}))
	defer srv.Close()

	gsLive := newFakeAppGrowthStore()
	now := time.Now().UTC()
	epIDs := []string{"app-ep-1", "app-ep-2", "app-ep-3"}
	for i, eid := range epIDs {
		at := now.Add(-time.Duration(3-i) * 24 * time.Hour)
		gsLive.evidence[eid] = cognition.PersonaEvidence{
			ID: eid, Owner: "", Person: "person:u1", Channel: "qq", Thread: "room-1",
			Scope: event.ScopePublic, Source: cognition.UserClaim, Modality: string(cognition.ModalityDialogue),
			Authenticity: cognition.RecordedInbound, At: at, Start: at.Add(-time.Minute), End: at.Add(time.Minute),
		}
	}
	gsLive.triggers = []cognition.GrowthTriggerEvent{{
		Source:              cognition.GrowthTriggerSessionSettled,
		SignalKey:           "app-sig-1",
		Scope:               event.ScopePublic,
		Channel:             event.ChannelQQ,
		ThreadID:            "room-1",
		SourceExperienceIDs: epIDs,
		RawPayload:          "这几天一直喝龙井茶",
		LastActivityAt:      now.Add(-7 * time.Hour),
	}}

	cfgLive := configv2.Default()
	cfgLive.Persona.Dir = personaDir
	cfgLive.Web.Enabled = false
	cfgLive.Watch.Enabled = false
	cfgLive.Growth.Enabled = true
	cfgLive.LLM.BaseURL = srv.URL + "/v1"
	cfgLive.Growth.Model = "growth-indep"
	cfgLive.Growth.APIKeyEnv = "FISH_GROWTH_TEST_KEY"
	cfgLive.Growth.ForegroundQueueThreshold = 5

	appLive, err := newWithStores(ctx, cfgLive, newGrowthTestStores(gsLive), nil, nil)
	if err != nil {
		t.Fatalf("装配完整 Growth App 失败: %v", err)
	}
	defer func() { _ = appLive.Close(context.WithoutCancel(ctx)) }()
	appLive.growthTick = 20 * time.Millisecond

	// 先测前台高负载降级：设置 QueueDepth >= 5 时应跳过 LLM 只跑确定性维护
	appLive.Metrics.SetQueueDepth(10)
	outHigh, err := appLive.Growth.RunCycle(ctx)
	if err != nil || !outHigh.Degraded || httpStep.Load() != 0 || gsLive.maintCalls.Load() < 1 {
		t.Fatalf("前台高负载应降级并仅跑确定性维护: out=%+v http=%d maint=%d err=%v", outHigh, httpStep.Load(), gsLive.maintCalls.Load(), err)
	}

	// 恢复正常队列深度，启动 App.Run 自动调度完整 Phase 1 + Phase 2 并优雅退出
	appLive.Metrics.SetQueueDepth(0)
	runCtx2, cancel2 := context.WithCancel(ctx)
	runDone2 := make(chan error, 1)
	go func() { runDone2 <- appLive.Run(runCtx2, 50*time.Millisecond) }()
	waitFor(t, 3*time.Second, func() bool {
		gsLive.mu.Lock()
		defer gsLive.mu.Unlock()
		return len(gsLive.ledger) == 1
	})
	cancel2()
	if err := <-runDone2; err != nil {
		t.Fatalf("App.Run 优雅退出失败: %v", err)
	}
	if got := appLive.Growth.Budget().Used(time.Now().UTC()); got != 410 {
		t.Fatalf("完整主链独立预算应准确记录 410 tokens，实际 %d", got)
	}
}
