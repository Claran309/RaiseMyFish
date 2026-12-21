package operator

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/obs"
)

// ErrNotFound 表示控制面记录不存在。
var ErrNotFound = errors.New("控制面记录不存在")

// Mode 是进程降级模式。
type Mode string

const (
	ModeNormal   Mode = "normal"
	ModeBusy     Mode = "busy"
	ModeTextOnly Mode = "text_only"
	ModeReadOnly Mode = "read_only"
	ModeOffline  Mode = "offline"
)

// Message 是主人问答/注入/解释的审计记录。
type Message struct {
	ID           string    `json:"id"`
	Kind         string    `json:"kind"`
	Question     string    `json:"question"`
	Answer       string    `json:"answer"`
	InternalFact string    `json:"internal_fact"`
	PublicText   string    `json:"public_text"`
	Sensitivity  string    `json:"sensitivity"`
	Status       string    `json:"status"`
	Actor        string    `json:"actor"`
	CreatedAt    time.Time `json:"created_at"`
}

// Approval 是动作审批记录。
type Approval struct {
	ID          string     `json:"id"`
	ActionID    string     `json:"action_id"`
	Status      string     `json:"status"`
	RequestedAt time.Time  `json:"requested_at"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
	DecidedBy   string     `json:"decided_by"`
	Reason      string     `json:"reason"`
}

// Store 保存主人消息与审批记录。
type Store interface {
	SaveMessage(context.Context, Message) error
	ListMessages(context.Context, int) ([]Message, error)
	SaveApproval(context.Context, Approval) error
	GetApproval(context.Context, string) (Approval, error)
	ListApprovals(context.Context, string, int) ([]Approval, error)
}

// Presence 是主人注入原因所需的最小端口。
type Presence interface {
	Start(context.Context) (self.Gap, error)
	Heartbeat(context.Context) error
	Stop(context.Context, string, string) error
	InjectReason(context.Context, int64, string, string, string) error
}

// Deps 是控制面依赖。
type Deps struct {
	SelfID     string
	Token      string
	Store      Store
	Presence   Presence
	Self       self.Repository
	Growth     self.GrowthDecisionStore
	Actions    action.Ledger
	Attention  attention.Store
	Dispatcher *action.Dispatcher
	Contexts   corecontext.Store
	Injections corecontext.InjectionStore
	FactGuard  self.FactGuard
	Audit      obs.AuditStore
	Metrics    *obs.Metrics
	Now        func() time.Time
	OnAcked    func(context.Context, action.Action) error

	// OnDeliveryFailure 让入站账本在人工拒绝或批准后投递失败时收口。
	OnDeliveryFailure func(context.Context, action.Action) error
}

// Service 是主人控制面。
type Service struct {
	deps   Deps
	paused atomic.Bool
	mode   atomic.Value
}

// New 构造控制面。
func New(deps Deps) (*Service, error) {
	if deps.Store == nil || deps.Self == nil || deps.Actions == nil || deps.Dispatcher == nil || deps.Contexts == nil {
		return nil, errors.New("控制面依赖不完整")
	}
	if deps.Now == nil {
		deps.Now = time.Now
	}
	s := &Service{deps: deps}
	s.mode.Store(string(ModeNormal))
	return s, nil
}

// Authenticate 用常量时间比较 token。
func (s *Service) Authenticate(token string) bool {
	expected := strings.TrimSpace(s.deps.Token)
	provided := strings.TrimSpace(token)
	if expected == "" || provided == "" {
		return false
	}
	if len(expected) != len(provided) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}

// Pause 暂停自动回复。
func (s *Service) Pause(ctx context.Context, actor, reason string) error {
	s.paused.Store(true)
	s.mode.Store(string(ModeReadOnly))
	return s.audit(ctx, actor, "pause", "self", reason)
}

// Resume 恢复自动回复。
func (s *Service) Resume(ctx context.Context, actor, reason string) error {
	s.paused.Store(false)
	s.mode.Store(string(ModeNormal))
	return s.audit(ctx, actor, "resume", "self", reason)
}

// Paused 返回暂停状态。
func (s *Service) Paused() bool { return s.paused.Load() }

// SetMode 设置降级模式。
func (s *Service) SetMode(ctx context.Context, actor string, mode Mode) error {
	switch mode {
	case ModeNormal, ModeBusy, ModeTextOnly, ModeReadOnly, ModeOffline:
	default:
		return fmt.Errorf("未知降级模式 %q", mode)
	}
	s.mode.Store(string(mode))
	s.paused.Store(mode == ModeOffline || mode == ModeReadOnly)
	return s.audit(ctx, actor, "set_mode", "self", string(mode))
}

// Mode 返回当前模式。
func (s *Service) Mode() Mode {
	value, _ := s.mode.Load().(string)
	return Mode(value)
}

// AllowReply 是 worker 的发送闸门；离线/只读时不允许生成外发。
func (s *Service) AllowReply() bool {
	if s.paused.Load() {
		return false
	}
	mode := s.Mode()
	return mode == ModeNormal || mode == ModeBusy || mode == ModeTextOnly
}

// InjectPresenceReason 记录主人对离线缺口的解释。
func (s *Service) InjectPresenceReason(ctx context.Context, intervalID int64, internal, public, actor string) (Message, error) {
	if s.deps.Presence == nil {
		return Message{}, errors.New("在场服务未装配")
	}
	if err := s.deps.Presence.InjectReason(ctx, intervalID, internal, public, actor); err != nil {
		return Message{}, err
	}
	msg := Message{
		ID: fmt.Sprintf("opmsg-%d", s.deps.Now().UTC().UnixNano()), Kind: "presence_reason",
		InternalFact: internal, PublicText: public, Sensitivity: "operator_private",
		Status: "accepted", Actor: actor, CreatedAt: s.deps.Now().UTC(),
	}
	if err := s.deps.Store.SaveMessage(ctx, msg); err != nil {
		return Message{}, err
	}
	_ = s.audit(ctx, actor, "inject_presence_reason", fmt.Sprint(intervalID), "accepted")
	return msg, nil
}

// RecordGapQuery 把启动离线缺口写成待主人补充原因的审计消息。
func (s *Service) RecordGapQuery(ctx context.Context, gap self.Gap) (Message, error) {
	if gap.Duration < time.Minute {
		return Message{}, nil
	}
	question := fmt.Sprintf("检测到约%d小时离线缺口，原因未知；请注入内部原因与公开解释。",
		int(gap.Duration.Hours()))
	msg := Message{
		ID: fmt.Sprintf("opmsg-%d", s.deps.Now().UTC().UnixNano()), Kind: "gap_query",
		Question: question, Status: "pending", Sensitivity: "operator_private",
		Actor: "system", CreatedAt: s.deps.Now().UTC(),
	}
	if err := s.deps.Store.SaveMessage(ctx, msg); err != nil {
		return Message{}, err
	}
	_ = s.audit(ctx, "system", "presence_gap_detected", fmt.Sprint(gap.IntervalID), "pending")
	return msg, nil
}

// Ask 回答主人问题；涉及自我事实时查账本。
func (s *Service) Ask(ctx context.Context, question, actor string) (Message, error) {
	question = strings.TrimSpace(question)
	if question == "" {
		return Message{}, errors.New("问题不能为空")
	}
	var answer string
	switch {
	case needsFactCheck(question) && s.deps.FactGuard != nil:
		result, err := s.deps.FactGuard.Check(ctx, self.FactClaim{Kind: claimKind(question), Subject: "self", Raw: question})
		if err != nil {
			return Message{}, err
		}
		answer = fmt.Sprintf("账本结论：%s。%s", result.Verdict, result.Summary)
	case strings.Contains(question, "状态") || strings.Contains(question, "在做什么"):
		status, err := s.Status(ctx)
		if err != nil {
			return Message{}, err
		}
		answer = fmt.Sprintf("当前模式 %s，暂停=%v，在线=%v，待审批=%d。", status.Mode, status.Paused, status.Presence.Online, status.PendingApprovals)
	default:
		answer = "这个问题没有命中结构化账本入口；我不会编造答案。可以问在线、直播、说过/做过或审批状态。"
	}
	msg := Message{
		ID: fmt.Sprintf("opmsg-%d", s.deps.Now().UTC().UnixNano()), Kind: "question",
		Question: question, Answer: answer, Status: "answered", Actor: actor, CreatedAt: s.deps.Now().UTC(),
	}
	if err := s.deps.Store.SaveMessage(ctx, msg); err != nil {
		return Message{}, err
	}
	_ = s.audit(ctx, actor, "ask", "self", "answered")
	return msg, nil
}

func needsFactCheck(question string) bool {
	for _, marker := range []string{"上线", "在线", "直播", "说过", "做过", "为什么没", "你说"} {
		if strings.Contains(question, marker) {
			return true
		}
	}
	return false
}

func claimKind(question string) self.FactKind {
	if strings.Contains(question, "直播") {
		return self.FactStream
	}
	if strings.Contains(question, "上线") || strings.Contains(question, "在线") {
		return self.FactOnline
	}
	if strings.Contains(question, "做过") {
		return self.FactDid
	}
	return self.FactSaid
}

// Approve 批准等待中的动作。
func (s *Service) Approve(ctx context.Context, actionID, actor, reason string) (action.Action, Approval, error) {
	act, dispatchErr := s.deps.Dispatcher.Approve(ctx, actionID)
	var recordErr *action.RecordError
	if dispatchErr != nil && !errors.As(dispatchErr, &recordErr) {
		return action.Action{}, Approval{}, dispatchErr
	}
	now := s.deps.Now().UTC()
	approval := Approval{
		ID: fmt.Sprintf("approval-%d", now.UnixNano()), ActionID: actionID, Status: "approved",
		RequestedAt: act.CreatedAt, DecidedAt: &now, DecidedBy: actor, Reason: reason,
	}
	if err := s.deps.Store.SaveApproval(ctx, approval); err != nil {
		return act, Approval{}, errors.Join(dispatchErr, &action.RecordError{ActionID: act.ID, Step: "approval", Err: err})
	}
	_ = s.audit(ctx, actor, "approve_action", actionID, "approved")
	if act.Said() && s.deps.OnAcked != nil {
		if err := s.deps.OnAcked(ctx, act); err != nil {
			return act, approval, errors.Join(dispatchErr, err)
		}
	}
	if s.deps.OnDeliveryFailure != nil && (act.Status == action.StatusDead || act.Status == action.StatusRejected || act.Status == action.StatusUnknown) {
		dispatchErr = errors.Join(dispatchErr, s.deps.OnDeliveryFailure(ctx, act))
	}
	return act, approval, errors.Join(dispatchErr, s.syncOpportunity(ctx, act, ""))
}

// Reject 拒绝等待中的动作。
func (s *Service) Reject(ctx context.Context, actionID, actor, reason string) (action.Action, Approval, error) {
	act, err := s.deps.Dispatcher.Reject(ctx, actionID, reason)
	if err != nil {
		return action.Action{}, Approval{}, err
	}
	now := s.deps.Now().UTC()
	approval := Approval{
		ID: fmt.Sprintf("approval-%d", now.UnixNano()), ActionID: actionID, Status: "rejected",
		RequestedAt: act.CreatedAt, DecidedAt: &now, DecidedBy: actor, Reason: reason,
	}
	if err := s.deps.Store.SaveApproval(ctx, approval); err != nil {
		return action.Action{}, Approval{}, err
	}
	_ = s.audit(ctx, actor, "reject_action", actionID, "rejected")
	if s.deps.OnDeliveryFailure != nil {
		err = s.deps.OnDeliveryFailure(ctx, act)
	}
	return act, approval, errors.Join(err, s.syncOpportunity(ctx, act, attention.StatusRejected, reason))
}

func (s *Service) syncOpportunity(ctx context.Context, act action.Action, fallback attention.Status, reason ...string) error {
	if s.deps.Attention == nil || strings.TrimSpace(act.OpportunityID) == "" {
		return nil
	}
	status := fallback
	if status == "" {
		switch act.Status {
		case action.StatusAcked:
			status = attention.StatusCompleted
		case action.StatusRejected:
			status = attention.StatusRejected
		case action.StatusDead, action.StatusUnknown:
			status = attention.StatusDead
		case action.StatusRetryWait:
			status = attention.StatusRetryWait
		case action.StatusWaitingApproval, action.StatusCommitted, action.StatusSending:
			status = attention.StatusClaimed
		}
	}
	if status != "" {
		if err := s.deps.Attention.MarkOpportunity(ctx, act.OpportunityID, status, reason...); err != nil {
			return &action.RecordError{ActionID: act.ID, Step: "reply_opportunity", Err: err}
		}
	}
	return nil
}

// Explanation 是“为什么这样回复”的可解释结果。
type Explanation struct {
	Snapshot          corecontext.Snapshot       `json:"snapshot"`
	Action            *action.Action             `json:"action,omitempty"`
	Receipt           *action.Receipt            `json:"receipt,omitempty"`
	Attempts          []action.Attempt           `json:"attempts,omitempty"`
	Opportunity       *attention.Opportunity     `json:"opportunity,omitempty"`
	InjectionApplied  bool                       `json:"injection_applied"`
	AppliedInjections []corecontext.InjectionRef `json:"applied_injections,omitempty"`
}

// Explain 返回上下文 manifest 与可选动作，动作必须和快照精确关联。
func (s *Service) Explain(ctx context.Context, snapshotID, actionID string) (Explanation, error) {
	snapshotID = strings.TrimSpace(snapshotID)
	actionID = strings.TrimSpace(actionID)
	var loadedAction *action.Action
	if actionID != "" {
		act, err := s.deps.Actions.Get(ctx, actionID)
		if err != nil {
			return Explanation{}, err
		}
		loadedAction = &act
		actionSnapshotID := strings.TrimSpace(act.ContextSnapshotID)
		if snapshotID != "" && snapshotID != actionSnapshotID {
			return Explanation{}, corecontext.ErrNotFound
		}
		snapshotID = actionSnapshotID
	}
	if snapshotID == "" {
		return Explanation{}, corecontext.ErrNotFound
	}
	snapshot, err := s.deps.Contexts.GetSnapshot(ctx, snapshotID)
	if err != nil {
		return Explanation{}, err
	}
	out := Explanation{Snapshot: snapshot}
	if len(snapshot.Manifest.AppliedInjections) > 0 {
		out.InjectionApplied = true
		out.AppliedInjections = append([]corecontext.InjectionRef(nil), snapshot.Manifest.AppliedInjections...)
	} else if len(snapshot.AppliedInjections) > 0 {
		out.InjectionApplied = true
		for _, inj := range snapshot.AppliedInjections {
			out.AppliedInjections = append(out.AppliedInjections, corecontext.InjectionRef{
				ID: inj.ID, ThreadID: inj.ThreadID, Kind: inj.Kind,
				Content: inj.Content, ExpiresAt: inj.ExpiresAt,
			})
		}
	}
	if s.deps.Attention != nil && snapshot.Manifest.Opportunity != "" {
		if opportunity, err := s.deps.Attention.GetOpportunity(ctx, snapshot.Manifest.Opportunity); err == nil {
			out.Opportunity = &opportunity
		}
	}
	if loadedAction == nil {
		if lister, ok := s.deps.Actions.(action.Lister); ok {
			if actions, err := lister.ListActions(ctx, "", 200); err == nil {
				for _, candidate := range actions {
					if candidate.ContextSnapshotID == snapshot.ID {
						cp := candidate
						loadedAction = &cp
						break
					}
				}
			}
		}
	}
	if loadedAction != nil {
		out.Action = loadedAction
		if inspector, ok := s.deps.Actions.(action.Inspector); ok {
			if receipt, ok, err := inspector.GetReceipt(ctx, loadedAction.ID); err == nil && ok {
				out.Receipt = &receipt
			}
			if attempts, err := inspector.ListAttempts(ctx, loadedAction.ID); err == nil && len(attempts) > 0 {
				out.Attempts = attempts
			}
		}
	}
	return out, nil
}

// Status 是控制面状态快照。
type Status struct {
	Mode             Mode                  `json:"mode"`
	Paused           bool                  `json:"paused"`
	Presence         self.PresenceInterval `json:"presence"`
	State            self.State            `json:"state"`
	Metrics          obs.Snapshot          `json:"metrics"`
	PendingApprovals int                   `json:"pending_approvals"`
	OpportunityRetry int                   `json:"opportunity_retry"`
	OpportunityDead  int                   `json:"opportunity_dead"`
	ActionRetry      int                   `json:"action_retry"`
	ActionUnknown    int                   `json:"action_unknown"`
	ActionDead       int                   `json:"action_dead"`
}

// Status 返回当前状态。
func (s *Service) Status(ctx context.Context) (Status, error) {
	presence, err := s.deps.Self.CurrentPresence(ctx)
	if err != nil && !errors.Is(err, self.ErrNotFound) {
		return Status{}, err
	}
	state, err := self.ReadStateAt(ctx, s.deps.Self, s.deps.Now().UTC())
	if err != nil {
		return Status{}, err
	}
	var snapshot obs.Snapshot
	if s.deps.Metrics != nil {
		snapshot = s.deps.Metrics.Snapshot()
	}
	approvals, _ := s.deps.Store.ListApprovals(ctx, "pending", 100)
	status := Status{
		Mode: s.Mode(), Paused: s.Paused(), Presence: presence, State: state,
		Metrics: snapshot, PendingApprovals: len(approvals),
	}
	if s.deps.Attention != nil {
		status.OpportunityRetry = s.countOpportunities(ctx, attention.StatusRetryWait)
		status.OpportunityDead = s.countOpportunities(ctx, attention.StatusDead)
	}
	if lister, ok := s.deps.Actions.(action.Lister); ok {
		status.ActionRetry = s.countActions(ctx, lister, action.StatusRetryWait)
		status.ActionUnknown = s.countActions(ctx, lister, action.StatusUnknown)
		status.ActionDead = s.countActions(ctx, lister, action.StatusDead)
	}
	return status, nil
}

func (s *Service) countOpportunities(ctx context.Context, status attention.Status) int {
	values, err := s.deps.Attention.ListOpportunities(ctx, status, 1000)
	if err != nil {
		return 0
	}
	return len(values)
}

func (s *Service) countActions(ctx context.Context, lister action.Lister, status action.Status) int {
	values, err := lister.ListActions(ctx, status, 1000)
	if err != nil {
		return 0
	}
	return len(values)
}

// PendingGrowth 返回待主人审批的成长候选。
func (s *Service) PendingGrowth(ctx context.Context, limit int) ([]self.GrowthLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	logs, err := s.deps.Self.ListGrowth(ctx, 200)
	if err != nil {
		return nil, err
	}
	return self.PendingGrowth(logs, limit), nil
}

// ApproveGrowth 批准一个待决成长候选并写审计。
func (s *Service) ApproveGrowth(ctx context.Context, id, actor, reason string) (self.GrowthLog, error) {
	return s.decideGrowth(ctx, id, "approved", actor, reason)
}

// RejectGrowth 拒绝一个待决成长候选并写审计。
func (s *Service) RejectGrowth(ctx context.Context, id, actor, reason string) (self.GrowthLog, error) {
	return s.decideGrowth(ctx, id, "rejected", actor, reason)
}

func (s *Service) decideGrowth(ctx context.Context, id, status, actor, reason string) (self.GrowthLog, error) {
	id = strings.TrimSpace(id)
	actor = strings.TrimSpace(actor)
	reason = strings.TrimSpace(reason)
	if id == "" || actor == "" {
		return self.GrowthLog{}, errors.New("成长审批缺少候选 ID 或操作者")
	}
	if s.deps.Growth == nil {
		return self.GrowthLog{}, errors.New("成长审批存储未装配")
	}
	now := s.deps.Now().UTC()
	if err := s.deps.Growth.UpdateGrowthDecision(ctx, id, status, actor, reason, now); err != nil {
		return self.GrowthLog{}, err
	}
	entry, err := s.deps.Growth.GetGrowth(ctx, id)
	if err != nil {
		return self.GrowthLog{}, err
	}
	action := "growth_approved"
	if status == "rejected" {
		action = "growth_rejected"
	}
	_ = s.audit(ctx, actor, action, id, reason)
	return entry, nil
}

func (s *Service) audit(ctx context.Context, actor, action, subject, decision string) error {
	if s.deps.Audit == nil {
		return nil
	}
	return s.deps.Audit.AppendAudit(ctx, obs.AuditEntry{
		ID: fmt.Sprintf("audit-%d", s.deps.Now().UTC().UnixNano()), Actor: actor,
		Action: action, Subject: subject, Decision: decision, At: s.deps.Now().UTC(),
	})
}
