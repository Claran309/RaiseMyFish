package shadowcog

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/runtime/jobs"
)

type ConsolidationBackend interface {
	c.ConsolidationStore
	c.BudgetStore
	ConsolidationQueue() jobs.Store
}
type ConsolidationRunner struct {
	L2Only        bool
	MaxAttempts   int
	Store         ConsolidationBackend
	Reasoner      c.ConsolidationReasoner
	Limits        c.Limits
	Hourly, Daily c.Amount
}

func NewConsolidationRunner(s ConsolidationBackend, r c.ConsolidationReasoner) *ConsolidationRunner {
	return &ConsolidationRunner{MaxAttempts: 3, Store: s, Reasoner: r, Limits: c.Limits{Count: 50, Page: 50, Tokens: 8192}, Hourly: c.Amount{Tokens: 100000, Cost: 100000}, Daily: c.Amount{Tokens: 500000, Cost: 500000}}
}

type MockReasoner struct{}

func (MockReasoner) Propose(ctx context.Context, in c.ReasonerInput) (c.Proposal, c.Usage, error) {
	if err := ctx.Err(); err != nil {
		return c.Proposal{}, c.Usage{}, err
	}
	if len(in.Events) == 0 {
		return c.Proposal{Noop: true, ToSeq: in.CoveredToSeq}, c.Usage{Prompt: int64(in.Tokens()), Completion: 1}, nil
	}
	first := in.Events[0]
	v := c.CognitionUnit{Projection: c.Projection{ID: id.New("mock"), Access: in.Access, Status: c.Active, Body: first.Body, EvidenceIDs: []c.Evidence{first.Evidence}}}
	if in.Level == "l3" {
		v.Kind = c.EpisodicNote
		v.ValidFrom = time.Now().UTC()
	}
	return c.Proposal{ToSeq: in.Events[len(in.Events)-1].Seq, Changes: []c.Change{{Op: "upsert", Value: v}}}, c.Usage{Prompt: int64(in.Tokens()), Completion: 1}, nil
}

func (r *ConsolidationRunner) Step(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	q := r.Store.ConsolidationQueue()
	batch, err := q.Claim(ctx, "consolidation", 1, time.Now().UTC())
	if err != nil || len(batch) == 0 {
		return err
	}
	j := batch[0]
	l := c.Lease{JobID: j.ID, Owner: j.LeaseOwner, Generation: j.Generation}
	if json.Unmarshal(j.Payload, &l.Request) != nil || !l.Matches(j.Payload) {
		return q.Dead(ctx, j, "invalid_request")
	}
	if r.L2Only && l.Level != "l2" {
		return q.Dead(ctx, j, "level_disabled")
	}
	done, err := r.Store.Converge(ctx, l)
	if err != nil || done {
		return err
	}
	start := time.Now()
	x := c.ConsolidationCommit{Lease: l}
	code, err := r.execute(ctx, &x, start)
	if err == nil {
		return nil
	}
	// 提交回包丢失时先查询成功记录。已完成任务的下一次领取也走同一入口。
	clean, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if code == "commit_unknown" {
		ok, probe := r.Store.Converge(clean, l)
		if probe != nil || ok {
			return probe
		}
		code = "failed"
	}
	x.DurationMS = time.Since(start).Milliseconds()
	if audit := r.Store.AuditFailure(clean, x, code); audit != nil {
		return errors.Join(err, audit)
	}
	if code == "input_exceeds_budget" || j.Attempts >= max(1, r.MaxAttempts) {
		return errors.Join(err, q.Dead(clean, j, code))
	}
	return errors.Join(err, q.Retry(clean, j.ID, j.Generation, code, time.Now().UTC().Add(time.Second*time.Duration(min(j.Attempts, 60)))))
}
func (r *ConsolidationRunner) execute(ctx context.Context, x *c.ConsolidationCommit, start time.Time) (string, error) {
	s := r.Store
	limits := r.Limits
	priced, ok := r.Reasoner.(c.PromptBudget)
	if ok {
		limits.Tokens = priced.InputLimit(limits.Tokens)
	}
	if limits.Tokens <= 0 {
		x.Snapshot = c.PartitionSnapshot{Request: x.Request}
		return "input_exceeds_budget", c.ErrInputBudget
	}
	snap, err := s.Snapshot(ctx, x.Request, limits)
	x.Snapshot = snap
	if errors.Is(err, c.ErrInputBudget) {
		return "input_exceeds_budget", err
	}
	if err != nil {
		return "failed", err
	}
	input := snap.Input()
	// 无新经历时，只有 L2 意图触发能沿用活跃意图的证据继续思考。
	canContinueIntent := input.Level == "l2" && input.Trigger == c.IntentTrigger && slices.ContainsFunc(input.History, func(h c.CognitionUnit) bool {
		return h.Kind == c.OpenIntent && h.Status == c.Active
	})
	if len(input.Events) == 0 && !canContinueIntent {
		x.Proposal = c.Proposal{Noop: true, ToSeq: snap.CoveredFromSeq}
		_, err = s.CommitConsolidation(ctx, *x)
		return "commit_unknown", err
	}
	req := c.BudgetRequest{ReservationID: x.Attempt(), RunID: x.RunID, AttemptID: x.Attempt(), Hourly: r.Hourly, Daily: r.Daily, Estimate: c.Amount{Tokens: int64(input.Tokens()) + 1, Cost: 1}, ExpiresAt: time.Now().UTC().Add(time.Minute)}
	if ok {
		req.Estimate = priced.Estimate(input)
	}
	res, err := s.ReserveBudget(ctx, req)
	if err != nil {
		return "budget_blocked", err
	}
	if err := s.MarkInFlight(ctx, res.ReservationID); err != nil {
		return "budget_blocked", err
	}
	proposal, usage, callErr := r.Reasoner.Propose(ctx, input)
	if !usage.Valid() || usage.Prompt+usage.Completion == 0 {
		usage = c.Usage{Unknown: true}
	}
	if callErr != nil {
		usage.Failed = true
		if errors.Is(callErr, context.DeadlineExceeded) || errors.Is(callErr, context.Canceled) || usage.Prompt+usage.Completion == 0 {
			usage.Unknown = true
		}
	}
	x.Usage = usage
	settle, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	if err := s.SettleBudget(settle, res.ReservationID, usage); err != nil {
		return "failed", err
	}
	if callErr != nil || usage.Unknown || usage.Failed {
		return "failed", errors.New("推理未完成")
	}
	x.Proposal = proposal
	x.DurationMS = time.Since(start).Milliseconds()
	if _, err := x.Validate(snap); err != nil {
		return "rejected", err
	}
	_, err = s.CommitConsolidation(ctx, *x)
	if errors.Is(err, c.ErrConflict) {
		return "conflict", err
	}
	if errors.Is(err, c.ErrRejected) {
		return "rejected", err
	}
	return "commit_unknown", err
}
