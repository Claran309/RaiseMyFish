package channel

import (
	"context"
	"errors"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

// ErrContinuityNotFound 表示指定的入站处理账本或水位记录不存在。
var ErrContinuityNotFound = errors.New("离线接续记录不存在")

// InboundReplyStatus 表示单条入站私信或评论的回复处理账本状态。
// 与采集水位（channel_cursor）和平台已读状态（platform_read_state）严格分离。
type InboundReplyStatus string

const (
	// InboundPendingReply 有充分证据表明仍待回复，允许进入自动回复队列。
	InboundPendingReply InboundReplyStatus = "pending_reply"
	// InboundGenerating 多端共享账本时，已被某一实例租约占用正在生成或发送。
	InboundGenerating InboundReplyStatus = "generating"
	// InboundRepliedAuto 本机已自动回复并收到平台确认回执。
	InboundRepliedAuto InboundReplyStatus = "replied_auto"
	// InboundManualReplied 手机/网页同账号人工已回，或操作者在面板明确标记人工已处理。
	InboundManualReplied InboundReplyStatus = "manual_replied"
	// InboundNeedsReview 远端状态无可靠证据、首轮建基线、游标中断、分页缺口、摘要降级、投递未知或手动关闭期间积压；禁止自动发出。
	InboundNeedsReview InboundReplyStatus = "needs_review"
	// InboundIgnored 操作者在面板明确选择忽略，不再回复。
	InboundIgnored InboundReplyStatus = "ignored"
)

// ValidInboundReplyStatus 校验回复处理状态是否合法。
func ValidInboundReplyStatus(s InboundReplyStatus) bool {
	switch s {
	case InboundPendingReply, InboundGenerating, InboundRepliedAuto,
		InboundManualReplied, InboundNeedsReview, InboundIgnored:
		return true
	default:
		return false
	}
}

// Terminal 判断该入站处理状态是否已终态收口。
func (s InboundReplyStatus) Terminal() bool {
	return s == InboundRepliedAuto || s == InboundManualReplied || s == InboundIgnored
}

// InboundResolveDecision 是操作者在面板对「待核对 / 手动关闭积压」记录的明确处理选择。
type InboundResolveDecision string

const (
	ResolveReply         InboundResolveDecision = "reply"
	ResolveManualReplied InboundResolveDecision = "manual_replied"
	ResolveIgnore        InboundResolveDecision = "ignore"
)

// ParseInboundResolveDecision 规范化解析人工处理决定。
func ParseInboundResolveDecision(raw string) (InboundResolveDecision, error) {
	switch InboundResolveDecision(strings.ToLower(strings.TrimSpace(raw))) {
	case ResolveReply:
		return ResolveReply, nil
	case ResolveManualReplied:
		return ResolveManualReplied, nil
	case ResolveIgnore:
		return ResolveIgnore, nil
	default:
		return "", errors.New("处理决定无效，仅支持 reply / manual_replied / ignore")
	}
}

// CursorRecord 是按账号与会话/评论目标隔离保存的采集水位。
// 只在入站事件持久化成功后推进，与已读状态及回复账本分离。
type CursorRecord struct {
	AccountID      string        `json:"account_id"`
	Channel        event.Channel `json:"channel"`
	TargetKey      string        `json:"target_key"`
	CursorSeq      string        `json:"cursor_seq,omitempty"`
	FrontierSeq    string        `json:"frontier_seq,omitempty"`
	PendingFromSeq string        `json:"pending_from_seq,omitempty"`
	GapReason      string        `json:"gap_reason,omitempty"`
	CursorTime     *time.Time    `json:"cursor_time,omitempty"`
	Initialized    bool          `json:"initialized"`
	UpdatedAt      time.Time     `json:"updated_at"`
}

// MergeCursorRecord 将新写入的水位与已持久化的水位做单调防回退合并，
// 保证多采集端共享同一存储时，较晚完成的旧快照不能覆盖更靠前的连续水位，
// 也不能清除自己未核对追平的已知缺口。PostgreSQL 与内存实现共用此规则。
func MergeCursorRecord(existing, incoming CursorRecord) CursorRecord {
	merged := existing
	merged.AccountID = strings.TrimSpace(incoming.AccountID)
	if merged.AccountID == "" {
		merged.AccountID = existing.AccountID
	}
	merged.Channel = incoming.Channel
	if merged.Channel == "" {
		merged.Channel = existing.Channel
	}
	merged.TargetKey = strings.TrimSpace(incoming.TargetKey)
	if merged.TargetKey == "" {
		merged.TargetKey = existing.TargetKey
	}
	merged.Initialized = existing.Initialized || incoming.Initialized
	if incoming.UpdatedAt.After(existing.UpdatedAt) {
		merged.UpdatedAt = incoming.UpdatedAt.UTC()
	} else if !existing.UpdatedAt.IsZero() {
		merged.UpdatedAt = existing.UpdatedAt.UTC()
	} else {
		merged.UpdatedAt = time.Now().UTC()
	}

	if merged.Channel == event.ChannelComment {
		if (merged.TargetKey == "assets:baseline" || merged.TargetKey == "assets:legacy-floor") &&
			existing.Initialized && existing.CursorTime != nil {
			return merged
		}
		// 评论（msgfeed）游标以 (CursorTime, CursorSeq) 单调递增；
		// PendingFromSeq 表示分页截断时的未补齐前沿，只有当 incoming 明确追平（无缺口）且不落后于现有水位/前沿时才清除。
		cmpCur := compareCursorTimeSeq(incoming.CursorTime, incoming.CursorSeq, existing.CursorTime, existing.CursorSeq)
		if cmpCur > 0 {
			merged.CursorSeq = strings.TrimSpace(incoming.CursorSeq)
			if incoming.CursorTime != nil && !incoming.CursorTime.IsZero() {
				t := incoming.CursorTime.UTC()
				merged.CursorTime = &t
			}
		}
		if compareDecimalSeq(incoming.FrontierSeq, existing.FrontierSeq) > 0 {
			merged.FrontierSeq = strings.TrimSpace(incoming.FrontierSeq)
		}
		incHasGap := hasCursorGap(incoming.PendingFromSeq)
		extHasGap := hasCursorGap(existing.PendingFromSeq)
		switch {
		case incHasGap && extHasGap:
			if compareDecimalSeq(incoming.PendingFromSeq, existing.PendingFromSeq) >= 0 {
				merged.PendingFromSeq = strings.TrimSpace(incoming.PendingFromSeq)
			}
			if strings.TrimSpace(incoming.GapReason) != "" {
				merged.GapReason = strings.TrimSpace(incoming.GapReason)
			}
		case incHasGap && !extHasGap:
			// 仅当 incoming 不落后于现有连续水位时才记录新缺口；迟到旧快照不污染已追平水位。
			if cmpCur >= 0 {
				merged.PendingFromSeq = strings.TrimSpace(incoming.PendingFromSeq)
				merged.GapReason = strings.TrimSpace(incoming.GapReason)
			}
		case !incHasGap && extHasGap:
			// 只有当 incoming 的连续水位严格推进越过旧水位（说明已完成补齐）时才允许清除缺口。
			if cmpCur > 0 {
				merged.PendingFromSeq = ""
				merged.GapReason = ""
			}
		}
		return merged
	}

	// 私信（DM）：
	// 1) __baseline__ 记录账号级首次基线时间：已建立时不丢失，取既有已落盘基线。
	if merged.TargetKey == "__baseline__" {
		if existing.CursorTime != nil && !existing.CursorTime.IsZero() {
			t := existing.CursorTime.UTC()
			merged.CursorTime = &t
		} else if incoming.CursorTime != nil && !incoming.CursorTime.IsZero() {
			t := incoming.CursorTime.UTC()
			merged.CursorTime = &t
		}
		return merged
	}

	// 2) 会话级序号水位：CursorSeq（连续水位）和 FrontierSeq（最前沿）严格单调递增。
	if compareDecimalSeq(incoming.CursorSeq, existing.CursorSeq) > 0 {
		merged.CursorSeq = strings.TrimSpace(incoming.CursorSeq)
	}
	if compareDecimalSeq(incoming.FrontierSeq, existing.FrontierSeq) > 0 {
		merged.FrontierSeq = strings.TrimSpace(incoming.FrontierSeq)
	}
	if merged.CursorTime == nil && incoming.CursorTime != nil && !incoming.CursorTime.IsZero() {
		t := incoming.CursorTime.UTC()
		merged.CursorTime = &t
	}

	incHasGap := hasCursorGap(incoming.PendingFromSeq)
	extHasGap := hasCursorGap(existing.PendingFromSeq)
	switch {
	case incHasGap && extHasGap:
		// 最新上沿没变时，历史分页确认的下沿只会向连续水位靠近。
		frontierOrder := compareDecimalSeq(incoming.FrontierSeq, existing.FrontierSeq)
		sameCoverage := frontierOrder == 0 && compareDecimalSeq(incoming.CursorSeq, existing.CursorSeq) >= 0
		closer := compareDecimalSeq(incoming.PendingFromSeq, existing.PendingFromSeq) <= 0
		if (frontierOrder > 0 || (sameCoverage && closer)) &&
			compareDecimalSeq(incoming.PendingFromSeq, merged.CursorSeq) > 0 {
			merged.PendingFromSeq = strings.TrimSpace(incoming.PendingFromSeq)
			if strings.TrimSpace(incoming.GapReason) != "" {
				merged.GapReason = strings.TrimSpace(incoming.GapReason)
			}
		}
	case incHasGap && !extHasGap:
		// 只有当缺口上沿高于现有连续水位时才记录，避免旧快照写入已被追平的历史缺口。
		if compareDecimalSeq(incoming.PendingFromSeq, merged.CursorSeq) > 0 {
			merged.PendingFromSeq = strings.TrimSpace(incoming.PendingFromSeq)
			merged.GapReason = strings.TrimSpace(incoming.GapReason)
		}
	case !incHasGap && extHasGap:
		// 只有当 incoming 的连续水位已经追平或越过已有前沿与缺口上沿时，才允许清除缺口；
		// 迟到的旧快照绝不能把已知缺口清零。
		coveredGap := compareDecimalSeq(incoming.CursorSeq, existing.PendingFromSeq) >= 0
		coveredFrontier := compareDecimalSeq(incoming.CursorSeq, existing.FrontierSeq) >= 0
		notStale := compareDecimalSeq(incoming.CursorSeq, existing.CursorSeq) >= 0
		if notStale && coveredGap && coveredFrontier {
			merged.PendingFromSeq = "0"
			merged.GapReason = ""
		}
	}
	return merged
}

func hasCursorGap(v string) bool {
	v = strings.TrimSpace(v)
	return v != "" && v != "0"
}

func compareDecimalSeq(a, b string) int {
	a = strings.TrimLeft(strings.TrimSpace(a), "0")
	b = strings.TrimLeft(strings.TrimSpace(b), "0")
	if a == "" {
		a = "0"
	}
	if b == "" {
		b = "0"
	}
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func compareCursorTimeSeq(tA *time.Time, seqA string, tB *time.Time, seqB string) int {
	var secA, secB int64
	if tA != nil && !tA.IsZero() {
		secA = tA.UTC().Unix()
	}
	if tB != nil && !tB.IsZero() {
		secB = tB.UTC().Unix()
	}
	if secA != secB {
		if secA < secB {
			return -1
		}
		return 1
	}
	return compareDecimalSeq(seqA, seqB)
}

// ReadStateRecord 是独立保存的平台已读/查看状态，仅参与同步观测与面板展示。
type ReadStateRecord struct {
	AccountID   string        `json:"account_id"`
	Channel     event.Channel `json:"channel"`
	TargetKey   string        `json:"target_key"`
	AckSeq      string        `json:"ack_seq,omitempty"`
	UnreadCount *int          `json:"unread_count,omitempty"`
	LastViewAt  *time.Time    `json:"last_view_at,omitempty"`
	UpdatedAt   time.Time     `json:"updated_at"`
}

// InboundReplyRecord 是多端共享的入站回复处理账本记录。
type InboundReplyRecord struct {
	EventID           string             `json:"event_id"`
	AccountID         string             `json:"account_id"`
	Channel           event.Channel      `json:"channel"`
	ThreadID          string             `json:"thread_id"`
	TargetKey         string             `json:"target_key"`
	PlatformMsgID     string             `json:"platform_msg_id"`
	PlatformSeq       string             `json:"platform_seq,omitempty"`
	ReadStatus        string             `json:"read_status"`
	Status            InboundReplyStatus `json:"status"`
	ReasonCode        string             `json:"reason_code,omitempty"`
	ReasonDetail      string             `json:"reason_detail,omitempty"`
	CursorSnapshot    string             `json:"cursor_snapshot,omitempty"`
	RemoteOutboundID  string             `json:"remote_outbound_id,omitempty"`
	RemoteOutboundSeq string             `json:"remote_outbound_seq,omitempty"`
	ActionID          string             `json:"action_id,omitempty"`
	ClaimedBy         string             `json:"claimed_by,omitempty"`
	ClaimExpiresAt    *time.Time         `json:"claim_expires_at,omitempty"`
	ManualOverride    bool               `json:"manual_override,omitempty"`
	OccurredAt        *time.Time         `json:"occurred_at,omitempty"`
	CreatedAt         time.Time          `json:"created_at"`
	UpdatedAt         time.Time          `json:"updated_at"`
}

// InboundClaimBusy 表示另一实例持有当前入站的生成租约。
type InboundClaimBusy struct {
	RetryAt time.Time
}

func (*InboundClaimBusy) Error() string { return "入站生成租约仍有效" }

// InboundReplyFilter 定义处理账本的查询条件。
type InboundReplyFilter struct {
	AccountID string
	Channel   event.Channel
	Status    InboundReplyStatus
	ThreadID  string
	Limit     int
}

// ContinuityStore 统一管理采集水位、平台已读状态与多端共享的回复处理账本。
type ContinuityStore interface {
	// 采集水位
	LoadCursor(ctx context.Context, accountID string, ch event.Channel, targetKey string) (CursorRecord, bool, error)
	ListCursors(ctx context.Context, accountID string, ch event.Channel) ([]CursorRecord, error)
	SaveCursor(ctx context.Context, rec CursorRecord) error

	// 平台已读状态
	SaveReadState(ctx context.Context, rec ReadStateRecord) error
	ListReadStates(ctx context.Context, accountID string, ch event.Channel) ([]ReadStateRecord, error)

	// 回复处理账本（按入站平台消息 ID 幂等）
	UpsertInboundReply(ctx context.Context, rec InboundReplyRecord) (InboundReplyRecord, bool, error)
	GetInboundReply(ctx context.Context, eventID string) (InboundReplyRecord, error)
	ListInboundReplies(ctx context.Context, filter InboundReplyFilter) ([]InboundReplyRecord, error)

	// 多端并发防重租约
	ClaimInboundReply(ctx context.Context, eventID, owner string, ttl time.Duration, now time.Time) (bool, error)
	ReleaseInboundReply(ctx context.Context, eventID, owner string, nextStatus InboundReplyStatus, reasonCode, reasonDetail string, now time.Time) error

	// 状态流转
	MarkInboundReplied(ctx context.Context, eventID, actionID string, now time.Time) error
	MarkInboundManualReplied(ctx context.Context, eventID, outboundID, outboundSeq, reasonCode, reasonDetail string, now time.Time) error
	MarkInboundManualRepliedBeforeSeq(ctx context.Context, accountID string, ch event.Channel, targetKey, outboundSeq, outboundID, reasonCode, reasonDetail string, now time.Time) (int64, error)
	MarkInboundNeedsReview(ctx context.Context, eventID, reasonCode, reasonDetail string, now time.Time) error
	ResolveInboundReply(ctx context.Context, eventID string, decision InboundResolveDecision, actor, reason string, now time.Time) (InboundReplyRecord, error)
}
