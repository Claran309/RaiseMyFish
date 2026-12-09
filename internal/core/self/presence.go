package self

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
)

// PresenceInterval 是在线与离线区间；原因与公开解释分离。
type PresenceInterval struct {
	ID         int64      `json:"id"`
	Online     bool       `json:"online"`
	StartedAt  time.Time  `json:"started_at"`
	LastSeenAt time.Time  `json:"last_seen_at"`
	EndedAt    *time.Time `json:"ended_at,omitempty"`
	ReasonCode string     `json:"reason_code"`
	ReasonText string     `json:"reason_text"`
	PublicText string     `json:"public_text"`
	Source     string     `json:"source"`
	Confidence float64    `json:"confidence"`
	Actor      string     `json:"actor"`
	CreatedAt  time.Time  `json:"created_at"`
}

// Gap 是一次启动时检测到的离线缺口。
type Gap struct {
	From         time.Time
	To           time.Time
	Duration     time.Duration
	IntervalID   int64
	Known        bool
	PublicText   string
	InternalText string
}

// PresenceStore 是持久在场账本。
type PresenceStore interface {
	OpenPresence(context.Context, PresenceInterval) (PresenceInterval, error)
	TouchPresence(context.Context, int64, time.Time) error
	ClosePresence(context.Context, int64, time.Time, string, string, string) error
	CurrentPresence(context.Context) (PresenceInterval, error)
	LastPresence(context.Context) (PresenceInterval, error)
	RecordGap(context.Context, PresenceInterval) (PresenceInterval, error)
	InjectPresenceReason(context.Context, int64, string, string, string, string) error
	ListPresence(context.Context, time.Time, time.Time, int) ([]PresenceInterval, error)
}

// ScopedPresenceReader 在 SQL/Repository 查询层按授权边界投影 presence 记录；
// 当 includeInternalReason 为 false 时，查询层必须直接屏蔽 ReasonText。
type ScopedPresenceReader interface {
	CurrentPresenceFor(ctx context.Context, includeInternalReason bool) (PresenceInterval, error)
	ListPresenceFor(ctx context.Context, from, to time.Time, limit int, includeInternalReason bool) ([]PresenceInterval, error)
}

// CurrentPresenceFor 优先通过查询层受众投影读取当前在场记录；未实现时兜底剥离 ReasonText。
func CurrentPresenceFor(ctx context.Context, store PresenceStore, includeInternalReason bool) (PresenceInterval, error) {
	if scoped, ok := store.(ScopedPresenceReader); ok {
		return scoped.CurrentPresenceFor(ctx, includeInternalReason)
	}
	p, err := store.CurrentPresence(ctx)
	if err != nil {
		return PresenceInterval{}, err
	}
	if !includeInternalReason {
		p.ReasonText = ""
	}
	return p, nil
}

// ListPresenceFor 优先通过查询层受众投影读取在场区间列表；未实现时兜底剥离 ReasonText。
func ListPresenceFor(ctx context.Context, store PresenceStore, from, to time.Time, limit int, includeInternalReason bool) ([]PresenceInterval, error) {
	if scoped, ok := store.(ScopedPresenceReader); ok {
		return scoped.ListPresenceFor(ctx, from, to, limit, includeInternalReason)
	}
	intervals, err := store.ListPresence(ctx, from, to, limit)
	if err != nil {
		return nil, err
	}
	if !includeInternalReason {
		out := make([]PresenceInterval, len(intervals))
		for i, interval := range intervals {
			interval.ReasonText = ""
			out[i] = interval
		}
		return out, nil
	}
	return intervals, nil
}

// PresenceService 负责启动缺口检测、心跳、优雅关闭与主人原因注入。
type PresenceService struct {
	store      PresenceStore
	now        Clock
	source     string
	graceAfter time.Duration
}

// NewPresenceService 构造在场服务；graceAfter 是心跳失效阈值。
func NewPresenceService(store PresenceStore, now Clock, source string, graceAfter time.Duration) (*PresenceService, error) {
	if store == nil {
		return nil, errors.New("在场账本不能为 nil")
	}
	if now == nil {
		now = time.Now
	}
	if graceAfter <= 0 {
		graceAfter = 90 * time.Second
	}
	source = strings.TrimSpace(source)
	if source == "" {
		source = "fishd"
	}
	return &PresenceService{store: store, now: now, source: source, graceAfter: graceAfter}, nil
}

// Start 关闭崩溃遗留的在线区间、记录离线 gap，并开启新的在线区间。
func (s *PresenceService) Start(ctx context.Context) (Gap, error) {
	now := s.now().UTC()
	var gap Gap
	current, err := s.store.CurrentPresence(ctx)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return Gap{}, fmt.Errorf("读取当前在场状态：%w", err)
	}
	switch {
	case err == nil && current.Online:
		lastSeen := current.LastSeenAt
		if lastSeen.IsZero() {
			lastSeen = current.StartedAt
		}
		if lastSeen.After(now) {
			lastSeen = now
		}
		if now.Sub(lastSeen) >= s.graceAfter {
			if err := s.store.ClosePresence(ctx, current.ID, lastSeen, "process_interrupted", "进程中断，具体原因未知", s.source); err != nil {
				return Gap{}, fmt.Errorf("关闭中断的在线区间：%w", err)
			}
			recorded, err := s.store.RecordGap(ctx, PresenceInterval{
				Online: false, StartedAt: lastSeen, LastSeenAt: now, EndedAt: &now,
				ReasonCode: "unknown", ReasonText: "进程中断，具体原因未知",
				Source: s.source, Confidence: 0.5, CreatedAt: now,
			})
			if err != nil {
				return Gap{}, fmt.Errorf("记录离线缺口：%w", err)
			}
			gap = Gap{From: lastSeen, To: now, Duration: now.Sub(lastSeen), IntervalID: recorded.ID}
		}
	case err != nil && errors.Is(err, ErrNotFound):
		if last, lastErr := s.store.LastPresence(ctx); lastErr == nil {
			from := last.LastSeenAt
			if from.IsZero() {
				from = last.StartedAt
			}
			if now.After(from) {
				recorded, recordErr := s.store.RecordGap(ctx, PresenceInterval{
					Online: false, StartedAt: from, LastSeenAt: now, EndedAt: &now,
					ReasonCode: "unknown", ReasonText: "启动前无在场记录",
					Source: s.source, Confidence: 0.4, CreatedAt: now,
				})
				if recordErr != nil {
					return Gap{}, fmt.Errorf("记录启动前缺口：%w", recordErr)
				}
				gap = Gap{From: from, To: now, Duration: now.Sub(from), IntervalID: recorded.ID}
			}
		}
	case err == nil && !current.Online:
		from := current.LastSeenAt
		if from.IsZero() {
			from = current.StartedAt
		}
		gap = Gap{
			From: from, To: now, Duration: nonNegative(now.Sub(from)), IntervalID: current.ID,
			Known: current.PublicText != "", PublicText: current.PublicText,
		}
	}
	opened, err := s.store.OpenPresence(ctx, PresenceInterval{
		Online: true, StartedAt: now, LastSeenAt: now, Source: s.source,
		Confidence: 1, CreatedAt: now,
	})
	if err != nil {
		return Gap{}, fmt.Errorf("开启在线区间：%w", err)
	}
	if gap.IntervalID == 0 {
		gap.IntervalID = opened.ID
	}
	return gap, nil
}

func nonNegative(d time.Duration) time.Duration {
	if d < 0 {
		return 0
	}
	return d
}

// Heartbeat 刷新当前在线区间。
func (s *PresenceService) Heartbeat(ctx context.Context) error {
	current, err := s.store.CurrentPresence(ctx)
	if err != nil {
		return fmt.Errorf("读取当前在线区间：%w", err)
	}
	return s.store.TouchPresence(ctx, current.ID, s.now().UTC())
}

// Stop 以明确原因关闭在线区间。
func (s *PresenceService) Stop(ctx context.Context, reasonCode, publicText string) error {
	current, err := s.store.CurrentPresence(ctx)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil
		}
		return err
	}
	now := s.now().UTC()
	return s.store.ClosePresence(ctx, current.ID, now, reasonCode, publicText, s.source)
}

// InjectReason 把主人给出的内部原因与公开解释写入指定 gap。
func (s *PresenceService) InjectReason(ctx context.Context, intervalID int64, internalFact, publicText, actor string) error {
	internalFact = strings.TrimSpace(internalFact)
	publicText = strings.TrimSpace(publicText)
	actor = strings.TrimSpace(actor)
	if intervalID <= 0 || internalFact == "" || publicText == "" || actor == "" {
		return errors.New("注入在场原因需要有效区间、内部原因、公开解释与操作者")
	}
	return s.store.InjectPresenceReason(ctx, intervalID, internalFact, publicText, actor, s.now().UTC().Format(time.RFC3339))
}
