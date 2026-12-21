// Package action 定义动作提案、全局账本、投递尝试与回执。
package action

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
)

// Status 是动作状态机的持久状态。
type Status string

const (
	StatusProposed        Status = "proposed"
	StatusValidated       Status = "validated"
	StatusWaitingApproval Status = "waiting_approval"
	StatusCommitted       Status = "committed"
	StatusSending         Status = "sending"
	StatusRetryWait       Status = "retry_wait"
	StatusUnknown         Status = "unknown"
	StatusDead            Status = "dead"
	StatusAcked           Status = "acked"
	StatusRejected        Status = "rejected"
)

// Terminal 判断状态是否不再推进。
func (s Status) Terminal() bool {
	return s == StatusAcked || s == StatusDead || s == StatusRejected
}

// Mode 是快慢车道。
type Mode string

const (
	ModeFast Mode = "fast"
	ModeDeep Mode = "deep"
)

// Proposal 是尚未提交的动作候选。Text 可能含隐私内容，禁止直接写日志。
type Proposal struct {
	ID                string          `json:"id"`
	IdempotencyKey    string          `json:"idempotency_key"`
	ThreadID          string          `json:"thread_id"`
	Channel           event.Channel   `json:"channel"`
	OpportunityID     string          `json:"opportunity_id"`
	ActorID           string          `json:"actor_id"`
	AddresseeID       string          `json:"addressee_id"`
	ReplyToEventID    string          `json:"reply_to_event_id"`
	Text              string          `json:"text"`
	Mode              Mode            `json:"mode"`
	ContextSnapshotID string          `json:"context_snapshot_id"`
	EvidenceEventIDs  []string        `json:"evidence_event_ids"`
	Metadata          json.RawMessage `json:"metadata,omitempty"`
}

// LiveRoomReplyMetadata 保留主动接话机会的创建时间，供跨队列和跨重试的发送检查使用。
type LiveRoomReplyMetadata struct {
	OpportunityCreatedAt time.Time `json:"live_room_opportunity_created_at"`
}

// MaxEvidenceEvents 是单条动作可引用的最多证据数。
const MaxEvidenceEvents = 32

// Normalize 补齐 ID 并校验幂等键、正文与通道。
func (p Proposal) Normalize() (Proposal, error) {
	p.ID = strings.TrimSpace(p.ID)
	if p.ID == "" {
		p.ID = id.New("act")
	}
	p.IdempotencyKey = strings.TrimSpace(p.IdempotencyKey)
	p.ThreadID = strings.TrimSpace(p.ThreadID)
	p.ActorID = strings.TrimSpace(p.ActorID)
	p.AddresseeID = strings.TrimSpace(p.AddresseeID)
	p.ReplyToEventID = strings.TrimSpace(p.ReplyToEventID)
	p.Text = strings.TrimSpace(p.Text)
	p.Mode = Mode(strings.TrimSpace(string(p.Mode)))
	if p.Mode == "" {
		p.Mode = ModeFast
	}
	if p.IdempotencyKey == "" {
		return Proposal{}, errors.New("动作幂等键不能为空")
	}
	if p.ThreadID == "" || !p.Channel.Valid() {
		return Proposal{}, errors.New("动作线程或通道无效")
	}
	if p.ActorID == "" {
		return Proposal{}, errors.New("动作主体不能为空")
	}
	if p.Text == "" || !utf8.ValidString(p.Text) || utf8.RuneCountInString(p.Text) > 2000 {
		return Proposal{}, errors.New("动作正文为空、非法或过长")
	}
	if len(p.EvidenceEventIDs) > MaxEvidenceEvents {
		return Proposal{}, errors.New("动作证据事件过多")
	}
	p.EvidenceEventIDs = dedupe(p.EvidenceEventIDs)
	return p, nil
}

// Action 是账本中的持久动作。
type Action struct {
	Proposal
	Status       Status     `json:"status"`
	Risk         string     `json:"risk"`
	PolicyCode   string     `json:"policy_code"`
	PolicyReason string     `json:"policy_reason"`
	FailureCode  string     `json:"failure_code"`
	Attempts     int        `json:"attempts"`
	NextRetryAt  *time.Time `json:"next_retry_at,omitempty"`
	LastError    string     `json:"last_error"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	CommittedAt  *time.Time `json:"committed_at,omitempty"`
	SentAt       *time.Time `json:"sent_at,omitempty"`
	AckedAt      *time.Time `json:"acked_at,omitempty"`
}

// Said 只在存在已验证回执时为 true。
func (a Action) Said() bool { return a.Status == StatusAcked && a.AckedAt != nil }

// EventScope 按通道决定动作事件的可见范围，避免 DM/QQ 私密正文写成公开 scope。
func (a Action) EventScope() event.Scope {
	if a.Channel == event.ChannelQQ && strings.Contains(strings.ToLower(a.ThreadID), ":group:") {
		return event.ScopeRoom
	}
	switch a.Channel {
	case event.ChannelDM, event.ChannelQQ:
		return event.ScopeUserPrivate
	default:
		return event.ScopeRoom
	}
}

// Decision 是策略/审批结果。
type Decision struct {
	Allowed          bool
	RequiresApproval bool
	Risk             string
	Code             string
	Reason           string
}

// Attempt 是一次投递尝试；不保存原始响应正文。
type Attempt struct {
	ID            string        `json:"id"`
	ActionID      string        `json:"action_id"`
	Number        int           `json:"number"`
	Status        string        `json:"status"`
	Channel       event.Channel `json:"channel"`
	RequestHash   string        `json:"request_hash"`
	PlatformMsgID string        `json:"platform_msg_id"`
	ErrorCode     string        `json:"error_code"`
	StartedAt     time.Time     `json:"started_at"`
	FinishedAt    *time.Time    `json:"finished_at,omitempty"`
}

// Receipt 是平台确认；只有 Verified 的回执才允许把动作记为 acked。
type Receipt struct {
	ActionID      string `json:"action_id"`
	PlatformMsgID string `json:"platform_msg_id"`
	Verified      bool   `json:"verified"`
	Evidence      string `json:"evidence"`
	// ConfirmedNotSent 表示平台/账本已确认消息没有发出，才允许自动重试。
	ConfirmedNotSent bool      `json:"confirmed_not_sent"`
	ReceivedAt       time.Time `json:"received_at"`
}

// IsDryRun 判断回执是否来自影子/模拟发送器。
func (r Receipt) IsDryRun() bool {
	return strings.EqualFold(strings.TrimSpace(r.Evidence), "dryrun") ||
		strings.HasPrefix(strings.TrimSpace(r.PlatformMsgID), "dry-")
}

// Failure 是可审计的动作失败分类。
type Failure struct {
	Code       string
	Retryable  bool
	Unknown    bool
	Permanent  bool
	RetryAt    time.Time
	ManualOnly bool
}

// Error 是可注入的发送/核验失败，携带明确的安全重试语义。
type Error struct {
	Code      string
	Retryable bool
	Unknown   bool
	Permanent bool
	Cause     error
}

func (e *Error) Error() string { return "动作失败（" + e.Code + "）" }
func (e *Error) Unwrap() error { return e.Cause }
func (e *Error) ErrorCode() string {
	if e == nil {
		return ""
	}
	return e.Code
}

// RecordError 定位内部写点并保留原错误供调用方判断。消息仅包含账本标识和写点。
type RecordError struct {
	ActionID string
	Step     string
	Err      error
}

func (e *RecordError) Error() string {
	return fmt.Sprintf("动作 %s 写入 %s 失败", e.ActionID, e.Step)
}
func (e *RecordError) Unwrap() error { return e.Err }

// ErrNotFound 表示动作不存在。
var ErrNotFound = errors.New("动作不存在")

// ErrInvalidTransition 表示原子状态迁移的前置状态不匹配。
var ErrInvalidTransition = errors.New("动作状态迁移无效")

// ResumeCursor 是恢复扫描的排他下界，空 ID 表示从最早的动作开始。
type ResumeCursor struct {
	CreatedAt time.Time
	ID        string
}

// Ledger 是动作账本端口；实现必须保证幂等键唯一与发送状态原子迁移。
type Ledger interface {
	Propose(context.Context, Proposal) (Action, bool, error)
	Get(context.Context, string) (Action, error)
	GetByKey(context.Context, string) (Action, error)
	Authorize(context.Context, string, Decision) (Action, error)
	ClaimSend(context.Context, string) (Action, bool, error)
	RecordAttempt(context.Context, Attempt) error
	RecordReceipt(context.Context, Receipt) (Action, error)
	MarkFailure(context.Context, string, Failure) (Action, error)
	ClaimRetry(context.Context, string, time.Time) (Action, bool, error)
	Resume(context.Context, ResumeCursor, int) ([]Action, error)
	ListUnsettledAcks(context.Context, int) ([]Action, error)
}

// Lister 是运维面板需要的只读动作查询端口。
type Lister interface {
	ListActions(context.Context, Status, int) ([]Action, error)
}

// Inspector 是运维面板查询回执与投递尝试的可选只读端口。
type Inspector interface {
	GetReceipt(context.Context, string) (Receipt, bool, error)
	ListAttempts(context.Context, string) ([]Attempt, error)
}

// DMReplyLookup 按绑定的入站事件或规范私信回复幂等键精确查询既有私信动作，
// 保证同一条（接收账号、对端、平台消息标识）入站私信最多成功回复一次。
type DMReplyLookup interface {
	ListDMRepliesByTarget(ctx context.Context, replyToEventID, canonicalKey string) ([]Action, error)
}

// ReplyTargetLookup 按通道与绑定的入站事件或规范幂等键查询既有回复动作（支持私信与评论）。
type ReplyTargetLookup interface {
	ListRepliesByTarget(ctx context.Context, ch event.Channel, replyToEventID, canonicalKey string) ([]Action, error)
}

// Sender 是一个通道的发送/核验端口；适配器不得在 core 中出现。
type Sender interface {
	Send(context.Context, Action) (Receipt, error)
	Verify(context.Context, Action) (Receipt, error)
}

// Authorizer 是动作策略端口。
type Authorizer interface {
	Authorize(context.Context, Action) (Decision, error)
}

// Clock 是可注入时钟。
type Clock func() time.Time

// Dispatcher 串行动作提交与发送；生成可以并行，账本提交不并行。
type Dispatcher struct {
	ledger      Ledger
	sender      Sender
	authorizer  Authorizer
	now         Clock
	maxAttempts int
}

// NewDispatcher 构造动作调度器。
func NewDispatcher(ledger Ledger, sender Sender, authorizer Authorizer, now Clock) (*Dispatcher, error) {
	if ledger == nil || sender == nil || authorizer == nil {
		return nil, errors.New("动作调度器依赖不能为 nil")
	}
	if now == nil {
		now = time.Now
	}
	return &Dispatcher{ledger: ledger, sender: sender, authorizer: authorizer, now: now, maxAttempts: 6}, nil
}

// Submit 把提案写入账本、执行策略，并在允许时投递。
func (d *Dispatcher) Submit(ctx context.Context, proposal Proposal) (Action, error) {
	proposal, err := proposal.Normalize()
	if err != nil {
		return Action{}, err
	}
	act, inserted, err := d.ledger.Propose(ctx, proposal)
	if err != nil {
		return Action{}, fmt.Errorf("写入动作账本：%w", err)
	}
	if !inserted && act.Status.Terminal() {
		return act, nil
	}
	if act.Status == StatusProposed {
		decision, err := d.authorizer.Authorize(ctx, act)
		if err != nil {
			return Action{}, fmt.Errorf("动作策略检查：%w", err)
		}
		act, err = d.ledger.Authorize(ctx, act.ID, decision)
		if err != nil {
			return Action{}, err
		}
	}
	switch act.Status {
	case StatusAcked, StatusRejected, StatusWaitingApproval, StatusDead:
		return act, nil
	case StatusCommitted:
		return d.dispatch(ctx, act)
	case StatusSending:
		return d.resumeOne(ctx, act)
	case StatusUnknown:
		return d.resumeOne(ctx, act)
	case StatusRetryWait:
		if act.NextRetryAt != nil && act.NextRetryAt.After(d.now().UTC()) {
			return act, nil
		}
		claimed, ok, err := d.ledger.ClaimRetry(ctx, act.ID, d.now().UTC())
		if err != nil {
			return Action{}, err
		}
		if !ok {
			return act, nil
		}
		return d.dispatch(ctx, claimed)
	default:
		return act, nil
	}
}

func (d *Dispatcher) dispatch(ctx context.Context, act Action) (Action, error) {
	claimed, ok, err := d.ledger.ClaimSend(ctx, act.ID)
	if err != nil {
		return Action{}, err
	}
	if !ok {
		return d.resumeOne(ctx, claimed)
	}
	started := d.now().UTC()
	receipt, sendErr := d.sender.Send(ctx, claimed)
	finished := d.now().UTC()
	attempt := Attempt{
		ID: id.New("attempt"), ActionID: claimed.ID, Number: claimed.Attempts, Status: "sent",
		Channel: claimed.Channel, PlatformMsgID: receipt.PlatformMsgID, StartedAt: started,
		FinishedAt: &finished,
	}
	if sendErr != nil {
		attempt.Status, attempt.ErrorCode = "failed", safeCode(sendErr)
	}
	// 保全平台已经返回的结果。每个账本写点独立计时，尝试日志超时也保留回执写入窗口。
	const writeTimeout = 5 * time.Second
	bookkeeping := context.WithoutCancel(ctx)
	attemptCtx, cancelAttempt := context.WithTimeout(bookkeeping, writeTimeout)
	attemptErr := recordError(claimed, "delivery_attempt", d.ledger.RecordAttempt(attemptCtx, attempt))
	cancelAttempt()
	resultCtx, cancelResult := context.WithTimeout(bookkeeping, writeTimeout)
	defer cancelResult()
	next, resultErr := d.settleDelivery(resultCtx, claimed, receipt, sendErr, finished)
	return next, errors.Join(attemptErr, resultErr)
}

func (d *Dispatcher) settleDelivery(ctx context.Context, claimed Action, receipt Receipt, sendErr error, finished time.Time) (Action, error) {
	if sendErr != nil {
		failure := classifyFailure(sendErr, claimed.Attempts, finished)
		return d.markFailure(ctx, claimed, d.exhausted(claimed, failure))
	}
	if !receipt.Verified {
		failure := Failure{Code: "unverified", Unknown: !receipt.ConfirmedNotSent, Retryable: receipt.ConfirmedNotSent}
		if receipt.ConfirmedNotSent {
			failure.RetryAt = finished.Add(backoff(claimed.Attempts))
		}
		return d.markFailure(ctx, claimed, d.exhausted(claimed, failure))
	}
	return d.recordReceipt(ctx, claimed, receipt, finished)
}

func (d *Dispatcher) recordReceipt(ctx context.Context, claimed Action, receipt Receipt, finished time.Time) (Action, error) {
	receipt.ActionID = claimed.ID
	if receipt.ReceivedAt.IsZero() {
		receipt.ReceivedAt = finished
	}
	next, err := d.ledger.RecordReceipt(ctx, receipt)
	if err != nil {
		return claimed, recordError(claimed, "verified_receipt", err)
	}
	return next, nil
}

func (d *Dispatcher) markFailure(ctx context.Context, act Action, failure Failure) (Action, error) {
	next, err := d.ledger.MarkFailure(ctx, act.ID, failure)
	if err != nil {
		return act, recordError(act, "delivery_status", err)
	}
	return next, nil
}

func recordError(act Action, step string, err error) error {
	if err == nil {
		return nil
	}
	return &RecordError{ActionID: act.ID, Step: step, Err: err}
}

func (d *Dispatcher) exhausted(act Action, failure Failure) Failure {
	if failure.Retryable && d.maxAttempts > 0 && act.Attempts >= d.maxAttempts {
		failure.Retryable = false
		failure.Permanent = true
	}
	return failure
}

func (d *Dispatcher) resumeOne(ctx context.Context, act Action) (Action, error) {
	if act.Status != StatusSending && act.Status != StatusUnknown {
		return act, nil
	}
	receipt, err := d.sender.Verify(ctx, act)
	if err != nil {
		return d.markFailure(ctx, act, Failure{
			Code: "verify_failed", Unknown: true, ManualOnly: true,
		})
	}
	if !receipt.Verified {
		if receipt.ConfirmedNotSent {
			return d.markFailure(ctx, act, Failure{
				Code: "confirmed_not_sent", Retryable: true,
				RetryAt: d.now().UTC().Add(backoff(act.Attempts)),
			})
		}
		return act, nil
	}
	return d.recordReceipt(ctx, act, receipt, d.now().UTC())
}

// Resume 分页核验未决动作并执行已到期的安全重试。
func (d *Dispatcher) Resume(ctx context.Context) ([]Action, error) {
	const batch = 100
	var out []Action
	var after ResumeCursor
	for {
		actions, err := d.ledger.Resume(ctx, after, batch)
		if err != nil {
			return out, err
		}
		for _, act := range actions {
			next, err := d.resumePending(ctx, act)
			if next.ID != "" {
				out = append(out, next)
			}
			if err != nil {
				return out, err
			}
		}
		if len(actions) < batch {
			return out, nil
		}
		last := actions[len(actions)-1]
		after = ResumeCursor{CreatedAt: last.CreatedAt, ID: last.ID}
	}
}

func (d *Dispatcher) resumePending(ctx context.Context, act Action) (Action, error) {
	if act.Status != StatusRetryWait {
		return d.resumeOne(ctx, act)
	}
	claimed, ok, err := d.ledger.ClaimRetry(ctx, act.ID, d.now().UTC())
	if err != nil {
		return Action{}, recordError(act, "retry_claim", err)
	}
	if !ok {
		return Action{}, nil
	}
	return d.dispatch(ctx, claimed)
}

// Approve 放行等待审批的动作并立即投递。
func (d *Dispatcher) Approve(ctx context.Context, id string) (Action, error) {
	act, err := d.ledger.Get(ctx, id)
	if err != nil {
		return Action{}, err
	}
	if act.Status != StatusWaitingApproval {
		return act, fmt.Errorf("动作不在等待审批状态：%w", ErrInvalidTransition)
	}
	act, err = d.ledger.Authorize(ctx, id, Decision{
		Allowed: true, Risk: act.Risk, Code: "operator_approved", Reason: "主人批准",
	})
	if err != nil {
		return Action{}, err
	}
	return d.dispatch(ctx, act)
}

// Reject 拒绝等待审批的动作。
func (d *Dispatcher) Reject(ctx context.Context, id, reason string) (Action, error) {
	act, err := d.ledger.Get(ctx, id)
	if err != nil {
		return Action{}, err
	}
	if act.Status != StatusWaitingApproval && act.Status != StatusProposed {
		return act, fmt.Errorf("动作不可拒绝：%w", ErrInvalidTransition)
	}
	return d.ledger.Authorize(ctx, id, Decision{Code: "operator_rejected", Reason: reason})
}

func safeCode(err error) string {
	if err == nil {
		return ""
	}
	type coded interface{ ErrorCode() string }
	var c coded
	if errors.As(err, &c) {
		code := strings.TrimSpace(c.ErrorCode())
		if code != "" {
			return code
		}
	}
	return "unknown"
}

// DefinitelyNotSent 复用调度器的判定。仅明确未送达才允许撤销签发。
func DefinitelyNotSent(receipt Receipt, err error) bool {
	if receipt.Verified {
		return false
	}
	if err == nil {
		return receipt.ConfirmedNotSent
	}
	f := classifyFailure(err, 1, time.Time{})
	return !f.Unknown && (f.Retryable || f.Permanent)
}

func classifyFailure(err error, attempts int, now time.Time) Failure {
	code := safeCode(err)
	if actionErr := (*Error)(nil); errors.As(err, &actionErr) {
		retryAt := time.Time{}
		if actionErr.Retryable {
			retryAt = now.Add(backoff(attempts))
		}
		return Failure{
			Code: code, Retryable: actionErr.Retryable, Unknown: actionErr.Unknown,
			Permanent: actionErr.Permanent, RetryAt: retryAt,
		}
	}
	type kinder interface{ ErrKind() string }
	var kind kinder
	if errors.As(err, &kind) {
		switch kind.ErrKind() {
		case "retry", "rate_limit", "unavailable":
			return Failure{Code: code, Retryable: true, RetryAt: now.Add(backoff(attempts))}
		case "uncertain", "timeout", "network", "eof", "unconfirmed":
			return Failure{Code: code, Unknown: true}
		case "input", "dead", "auth", "credentials":
			return Failure{Code: code, Permanent: true}
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return Failure{Code: code, Unknown: true}
	}
	// 未分类的发送错误无法证明平台没收到，默认按未知处理，禁止盲目重投。
	return Failure{Code: code, Unknown: true}
}

func backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	delay := time.Second * time.Duration(1<<min(attempt-1, 7))
	if delay > 5*time.Minute {
		delay = 5 * time.Minute
	}
	return delay
}

func dedupe(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]struct{}{}
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
