package inmem

import (
	"context"
	"sort"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
)

// ActionLedger 实现 action.Ledger。
type ActionLedger struct{ db *database }

// Propose 幂等写入动作。
func (l *ActionLedger) Propose(ctx context.Context, p action.Proposal) (action.Action, bool, error) {
	if err := ctx.Err(); err != nil {
		return action.Action{}, false, err
	}
	now := time.Now().UTC()
	l.db.mu.Lock()
	defer l.db.mu.Unlock()
	if id, ok := l.db.actionKeys[p.IdempotencyKey]; ok {
		return l.db.actions[id], false, nil
	}
	act := action.Action{
		Proposal: p, Status: action.StatusProposed, CreatedAt: now, UpdatedAt: now,
	}
	l.db.actions[p.ID] = act
	l.db.actionKeys[p.IdempotencyKey] = p.ID
	return act, true, nil
}

// Get 返回动作。
func (l *ActionLedger) Get(ctx context.Context, id string) (action.Action, error) {
	if err := ctx.Err(); err != nil {
		return action.Action{}, err
	}
	l.db.mu.RLock()
	defer l.db.mu.RUnlock()
	act, ok := l.db.actions[id]
	if !ok {
		return action.Action{}, action.ErrNotFound
	}
	return act, nil
}

// GetByKey 按幂等键返回动作。
func (l *ActionLedger) GetByKey(ctx context.Context, key string) (action.Action, error) {
	if err := ctx.Err(); err != nil {
		return action.Action{}, err
	}
	l.db.mu.RLock()
	defer l.db.mu.RUnlock()
	id, ok := l.db.actionKeys[key]
	if !ok {
		return action.Action{}, action.ErrNotFound
	}
	return l.db.actions[id], nil
}

// Authorize 原子写入策略结果。
func (l *ActionLedger) Authorize(ctx context.Context, id string, d action.Decision) (action.Action, error) {
	if err := ctx.Err(); err != nil {
		return action.Action{}, err
	}
	l.db.mu.Lock()
	defer l.db.mu.Unlock()
	act, ok := l.db.actions[id]
	if !ok {
		return action.Action{}, action.ErrNotFound
	}
	if act.Status != action.StatusProposed && act.Status != action.StatusWaitingApproval {
		return act, nil
	}
	act.Risk = d.Risk
	act.PolicyCode = d.Code
	act.PolicyReason = d.Reason
	now := time.Now().UTC()
	switch {
	case !d.Allowed && !d.RequiresApproval:
		act.Status = action.StatusRejected
	case d.RequiresApproval:
		act.Status = action.StatusWaitingApproval
	default:
		act.Status = action.StatusCommitted
		act.CommittedAt = &now
	}
	act.UpdatedAt = now
	l.db.actions[id] = act
	return act, nil
}

// ClaimSend 原子把 committed 迁移到 sending 并增加真实尝试次数。
func (l *ActionLedger) ClaimSend(ctx context.Context, id string) (action.Action, bool, error) {
	if err := ctx.Err(); err != nil {
		return action.Action{}, false, err
	}
	l.db.mu.Lock()
	defer l.db.mu.Unlock()
	act, ok := l.db.actions[id]
	if !ok {
		return action.Action{}, false, action.ErrNotFound
	}
	if act.Status != action.StatusCommitted {
		return act, false, nil
	}
	act.Status = action.StatusSending
	act.Attempts++
	act.UpdatedAt = time.Now().UTC()
	l.db.actions[id] = act
	return act, true, nil
}

// RecordAttempt 保存投递尝试。
func (l *ActionLedger) RecordAttempt(ctx context.Context, attempt action.Attempt) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	l.db.mu.Lock()
	defer l.db.mu.Unlock()
	l.db.attempts = append(l.db.attempts, attempt)
	return nil
}

// RecordReceipt 保存已验证回执并把动作置为 acked。
func (l *ActionLedger) RecordReceipt(ctx context.Context, r action.Receipt) (action.Action, error) {
	if err := ctx.Err(); err != nil {
		return action.Action{}, err
	}
	l.db.mu.Lock()
	defer l.db.mu.Unlock()
	act, ok := l.db.actions[r.ActionID]
	if !ok {
		return action.Action{}, action.ErrNotFound
	}
	if !r.Verified {
		return act, nil
	}
	if act.Status == action.StatusAcked {
		return act, nil
	}
	if act.Status != action.StatusSending && act.Status != action.StatusUnknown &&
		act.Status != action.StatusRetryWait {
		return act, action.ErrInvalidTransition
	}
	at := r.ReceivedAt
	if at.IsZero() {
		at = time.Now().UTC()
	}
	act.Status = action.StatusAcked
	act.AckedAt = &at
	act.UpdatedAt = at
	l.db.actions[act.ID] = act
	l.db.receipts[act.ID] = r
	return act, nil
}

// MarkFailure 按分类写入退避、未知或死信，绝不把未知当成可安全重投。
func (l *ActionLedger) MarkFailure(ctx context.Context, id string, failure action.Failure) (action.Action, error) {
	if err := ctx.Err(); err != nil {
		return action.Action{}, err
	}
	l.db.mu.Lock()
	defer l.db.mu.Unlock()
	act, ok := l.db.actions[id]
	if !ok {
		return action.Action{}, action.ErrNotFound
	}
	if act.Status == action.StatusAcked {
		return act, nil
	}
	now := time.Now().UTC()
	act.FailureCode = failure.Code
	act.LastError = failure.Code
	act.UpdatedAt = now
	switch {
	case failure.Unknown:
		act.Status = action.StatusUnknown
		act.NextRetryAt = nil
	case failure.Permanent:
		act.Status = action.StatusDead
		act.NextRetryAt = nil
	case failure.Retryable:
		act.Status = action.StatusRetryWait
		next := failure.RetryAt
		if next.IsZero() {
			next = now.Add(time.Second)
		}
		act.NextRetryAt = &next
	default:
		act.Status = action.StatusDead
		act.NextRetryAt = nil
	}
	l.db.actions[id] = act
	return act, nil
}

// ClaimRetry 原子领取到期或待处理的 retry_wait。
func (l *ActionLedger) ClaimRetry(ctx context.Context, id string, now time.Time) (action.Action, bool, error) {
	if err := ctx.Err(); err != nil {
		return action.Action{}, false, err
	}
	l.db.mu.Lock()
	defer l.db.mu.Unlock()
	act, ok := l.db.actions[id]
	if !ok {
		return action.Action{}, false, action.ErrNotFound
	}
	if act.Status != action.StatusRetryWait || (act.NextRetryAt != nil && act.NextRetryAt.After(now)) {
		return act, false, nil
	}
	act.Status = action.StatusCommitted
	act.UpdatedAt = now.UTC()
	l.db.actions[id] = act
	return act, true, nil
}

// Resume 在游标之后返回需要启动核验或续跑的一页动作。
func (l *ActionLedger) Resume(ctx context.Context, after action.ResumeCursor, limit int) ([]action.Action, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.db.mu.RLock()
	defer l.db.mu.RUnlock()
	out := make([]action.Action, 0)
	now := l.db.currentTime()
	for _, act := range l.db.actions {
		if after.ID != "" && (act.CreatedAt.Before(after.CreatedAt) ||
			(act.CreatedAt.Equal(after.CreatedAt) && act.ID <= after.ID)) {
			continue
		}
		if act.Status == action.StatusSending || act.Status == action.StatusUnknown ||
			(act.Status == action.StatusRetryWait && (act.NextRetryAt == nil || !act.NextRetryAt.After(now))) {
			out = append(out, act)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		left, right := out[i], out[j]
		if left.CreatedAt.Equal(right.CreatedAt) {
			return left.ID < right.ID
		}
		return left.CreatedAt.Before(right.CreatedAt)
	})
	if limit <= 0 {
		limit = 100
	}
	return out[:min(limit, len(out))], nil
}

// ListUnsettledAcks 查找已确认但缺少经历事件或尚有机会未完成的动作。
func (l *ActionLedger) ListUnsettledAcks(ctx context.Context, limit int) ([]action.Action, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.db.mu.RLock()
	defer l.db.mu.RUnlock()
	var pending []action.Action
	for _, act := range l.db.actions {
		if !act.Said() || !l.db.receipts[act.ID].Verified {
			continue
		}
		_, eventExists := l.db.eventsByDedupe[action.AckedEventKey(act.ID)]
		op, hasOpportunity := l.db.opportunities[act.OpportunityID]
		if !eventExists || (hasOpportunity && op.Status != attention.StatusCompleted) {
			pending = append(pending, act)
		}
	}
	sort.Slice(pending, func(i, j int) bool {
		left, right := pending[i], pending[j]
		if left.CreatedAt.Equal(right.CreatedAt) {
			return left.ID < right.ID
		}
		return left.CreatedAt.Before(right.CreatedAt)
	})
	if limit <= 0 {
		limit = 100
	}
	return pending[:min(limit, len(pending))], nil
}

// Attempts 是测试辅助：返回动作尝试。
func (l *ActionLedger) Attempts(actionID string) []action.Attempt {
	l.db.mu.RLock()
	defer l.db.mu.RUnlock()
	out := make([]action.Attempt, 0)
	for _, a := range l.db.attempts {
		if a.ActionID == actionID {
			out = append(out, a)
		}
	}
	return out
}

// Receipt 是测试辅助：返回动作回执。
func (l *ActionLedger) Receipt(actionID string) (action.Receipt, bool) {
	l.db.mu.RLock()
	defer l.db.mu.RUnlock()
	r, ok := l.db.receipts[actionID]
	return r, ok
}

// ListActions 按状态列出动作。
func (l *ActionLedger) ListActions(ctx context.Context, status action.Status, limit int) ([]action.Action, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.db.mu.RLock()
	defer l.db.mu.RUnlock()
	out := make([]action.Action, 0)
	for _, act := range l.db.actions {
		if status == "" || act.Status == status {
			out = append(out, act)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// GetReceipt 实现 action.Inspector：返回动作回执。
func (l *ActionLedger) GetReceipt(ctx context.Context, actionID string) (action.Receipt, bool, error) {
	if err := ctx.Err(); err != nil {
		return action.Receipt{}, false, err
	}
	r, ok := l.Receipt(actionID)
	return r, ok, nil
}

// ListAttempts 实现 action.Inspector：返回动作投递尝试。
func (l *ActionLedger) ListAttempts(ctx context.Context, actionID string) ([]action.Attempt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := l.Attempts(actionID)
	sort.Slice(out, func(i, j int) bool { return out[i].Number < out[j].Number })
	return out, nil
}

// ListDMRepliesByTarget 实现 action.DMReplyLookup。
func (l *ActionLedger) ListDMRepliesByTarget(ctx context.Context, replyToEventID, canonicalKey string) ([]action.Action, error) {
	return l.ListRepliesByTarget(ctx, event.ChannelDM, replyToEventID, canonicalKey)
}

// ListRepliesByTarget 实现 action.ReplyTargetLookup。
func (l *ActionLedger) ListRepliesByTarget(ctx context.Context, ch event.Channel, replyToEventID, canonicalKey string) ([]action.Action, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	replyToEventID = strings.TrimSpace(replyToEventID)
	canonicalKey = strings.TrimSpace(canonicalKey)
	l.db.mu.RLock()
	defer l.db.mu.RUnlock()
	out := make([]action.Action, 0, 2)
	for _, act := range l.db.actions {
		if act.Channel != ch {
			continue
		}
		if (replyToEventID != "" && act.ReplyToEventID == replyToEventID) ||
			(canonicalKey != "" && act.IdempotencyKey == canonicalKey) {
			out = append(out, act)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, nil
}

var _ action.Lister = (*ActionLedger)(nil)
var _ action.Inspector = (*ActionLedger)(nil)
var _ action.DMReplyLookup = (*ActionLedger)(nil)
