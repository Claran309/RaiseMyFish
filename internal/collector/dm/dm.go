// Package dm 轮询 B站私信会话并把新消息写成事件（channel=dm）。
//
// 边界：
//   - 只做「拉会话 → 解析 → 按完整事件身份去重 → 产出事件」，不调模型、不发回复；
//   - 鉴权类错误直接停采集（继续轮询只会白挨风控），其余错误等下一轮；
//   - 事件 ID 固定 `dm:{接收账号}:{peer}:{msg_id}`，Session 固定
//     `{接收账号}:{peer}`：同一对方发给两个账号是两条独立私密会话；
//   - 接收账号同时写进事件 Meta（recv_actor），供发送侧按原账号建计划。
package dm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"RaiseMyFish/internal/collector"
	"RaiseMyFish/internal/conversation"
	"RaiseMyFish/internal/event"
	"go.uber.org/zap"
)

const (
	defaultInterval = 2 * time.Minute
	maxTextRunes    = 4000
	maxSeen         = 8192
)

// Kind 是受控错误类别，不携带平台报文。
type Kind string

const (
	KindInput   Kind = "input"
	KindAuth    Kind = "auth"
	KindNetwork Kind = "network"
)

// Error 是可安全记录的采集错误。
type Error struct {
	Kind  Kind
	Cause error `json:"-"`
}

func (e *Error) Error() string {
	k := e.Kind
	switch k {
	case KindInput, KindAuth, KindNetwork:
	default:
		k = KindNetwork
	}
	return "私信采集异常（" + string(k) + "）"
}

func (e *Error) Unwrap() error { return e.Cause }

const (
	// ReadStatusRead 表示平台已明确标明该条消息已读。
	ReadStatusRead = "read"
	// ReadStatusUnread 表示平台提供了单条消息级的可靠未读证据（如 msg_seqno > ack_seqno）。
	ReadStatusUnread = "unread"
	// ReadStatusUnknown 表示缺少单条消息级已读水位，仅凭会话级未读计数无法绑定单条消息。
	ReadStatusUnknown = "unknown"
)

// Message 是一条规整后的私信。
type Message struct {
	// ID 是平台消息 id；进程内去重键还需拼上接收账号与对方，见 toEvent。
	ID string
	// PeerID 是对话对方的 uid；事件 Session 会再拼上接收账号。
	PeerID string
	// PeerName 是对方昵称。
	PeerName string
	// Text 是正文；纯图片消息为「[图片]」占位。
	Text    string
	MsgType string
	// Images 是图片消息的图片 URL（已通过 http(s) 校验；空表示无图）。
	Images []string
	// At 是平台原始时间；为零表示平台未提供有效时间戳，严禁使用采集时刻替代。
	At time.Time
	// CollectMode 是采集方式：poll（基线后增量）、backfill（首轮建基线/缺口回填）、session_summary（摘要降级）。
	CollectMode string
	// SourceKind 标明消息来源：session_msgs（会话消息详情）、session_summary（会话摘要降级）。
	SourceKind string
	// PostBaseline 为 true 表示该条消息已严格证实属于账号/会话基线之后的新入站。
	PostBaseline bool
	// AlreadyRead 为 true 表示平台已标明该条消息或会话为已读状态。
	AlreadyRead bool
	// ReadStatus 保留三态已读证据：read / unread / unknown；缺省按 unknown（fail-closed）处理。
	ReadStatus string
	// Seqno 是平台会话内消息序号（msg_seqno）。
	Seqno string
	// AckSeqno 是平台返回的会话已读确认序号（ack_seqno）。
	AckSeqno string
	// UnreadCount 是平台返回的会话未读数（可为 nil）。
	UnreadCount *int
	// RemoteReplied 标明经完整会话流核对后的同账号出站回复状态：true（手机/网页已回）/ false（确认未回）/ unknown（有缺口或降级）。
	RemoteReplied string
	// RemoteOutboundID / RemoteOutboundSeq 记录检测到同账号已回时的平台出站消息标识与序号。
	RemoteOutboundID  string
	RemoteOutboundSeq string
	// HasGap 为 true 表示本轮拉取存在分页缺口或中途失败，无法确认完整状态。
	HasGap bool
	// CursorSnapshot 记录本条消息采集时的会话水位快照（供面板追溯）。
	CursorSnapshot string
	// OfflineResumed 为 true 表示该条消息经可信平台游标增量恢复并完成同账号出站核对。
	OfflineResumed bool
}

// OutboundObservation 记录同账号在平台发出的出站消息观测，用于核对手机/网页人工回复。
type OutboundObservation struct {
	PeerID string
	MsgKey string
	Seqno  string
	At     time.Time
}

// SessionReadState 记录平台会话级已读状态，独立于采集水位与回复账本保存。
type SessionReadState struct {
	PeerID      string
	AckSeqno    string
	UnreadCount *int
}

// Batch 是一轮拉取结果。
//
// Commit 在本批消息全部获得持久化确认后调用，用于持久化水位；
// 仅有 channel 接收不算落库（StartAck 路径由桥逐条回执）。
// 中途取消或确认失败则不提交，下一轮会重新拉取（事件 ID 幂等兜底可能重复）。
// Close 释放账号切换准入：整批处理结束（成功/失败/取消）都必须调用一次。
// AccountID/SelfID 是本次批次绑定的账号快照，整批 list/detail 只使用它；
// 有消息时 SelfID 必须非空，否则拒绝产出归属不明的事件（宁可不采集）。
type Batch struct {
	Messages      []Message
	SelfOutbounds []OutboundObservation
	ReadStates    []SessionReadState
	Commit        func() error
	Close         func()
	AccountID     string
	SelfID        string
}

// Fetcher 拉取「未读/新」私信；真实实现走 HTTP，测试用假实现。
type Fetcher interface {
	Fetch(ctx context.Context) (Batch, error)
}

// Options 是采集参数。
type Options struct {
	// Interval 是轮询间隔；<=0 用 2 分钟。
	Interval time.Duration
	// Now 可注入时钟（测试用）。
	Now func() time.Time
	// OnBatchProcessed 在每轮批次拉取并完成事件持久化后回调（用于同步平台已读状态与同账号出站观测）。
	OnBatchProcessed func(ctx context.Context, selfID string, readStates []SessionReadState, outbounds []OutboundObservation)
	// Log 必须非 nil。
	Log *zap.Logger
}

// Collector 实现 collector.Collector。
type Collector struct {
	fetcher Fetcher
	opts    Options
	log     *zap.Logger

	mu      sync.RWMutex
	health  collector.Health
	seen    map[string]struct{}
	started atomic.Bool
}

var _ collector.Collector = (*Collector)(nil)

// New 只做静态校验，不联网。
func New(f Fetcher, o Options) (*Collector, error) {
	if f == nil {
		return nil, &Error{Kind: KindInput, Cause: errors.New("私信来源不能为 nil")}
	}
	if o.Log == nil {
		return nil, &Error{Kind: KindInput, Cause: errors.New("日志器不能为 nil")}
	}
	if o.Interval <= 0 {
		o.Interval = defaultInterval
	}
	if o.Interval < 10*time.Second || o.Interval > time.Hour {
		return nil, &Error{Kind: KindInput, Cause: errors.New("私信轮询间隔需在10秒至1小时")}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Collector{fetcher: f, opts: o, log: o.Log, seen: make(map[string]struct{})}, nil
}

// Name 与其他采集器保持一致（bus 里用于区分来源）。
func (c *Collector) Name() string { return "bili-dm" }

// Health 返回快照。
func (c *Collector) Health() collector.Health {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.health
}

// Start 实现 collector.Collector；直连（无持久化回执通道）时按旧语义提交水位。
//
// 生产路径由 RunToBus 优先调用 StartAck：只有桥确认 Publish 成功后水位才推进。
func (c *Collector) Start(ctx context.Context, events chan<- event.Event, errs chan<- error) error {
	return c.start(ctx, events, nil, errs)
}

// StartAck 实现 collector.AckCollector：每条事件等到桥的落库回执后才记已见/推进水位。
func (c *Collector) StartAck(ctx context.Context, events chan<- event.Event, acks <-chan collector.DeliveryAck, errs chan<- error) error {
	return c.start(ctx, events, acks, errs)
}

// start 轮询直到 ctx 取消或鉴权失效；只会有一个循环。
func (c *Collector) start(ctx context.Context, events chan<- event.Event, acks <-chan collector.DeliveryAck, errs chan<- error) error {
	if ctx == nil {
		return &Error{Kind: KindInput, Cause: errors.New("上下文不能为 nil")}
	}
	if !c.started.CompareAndSwap(false, true) {
		return &Error{Kind: KindInput, Cause: errors.New("私信采集已启动")}
	}
	defer c.started.Store(false)
	ticker := time.NewTicker(c.opts.Interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if err := c.poll(ctx, events, acks); err != nil {
				c.record()
				if errors.Is(err, errAuth) {
					// 鉴权失效：停采集，别继续挨风控
					if errs != nil {
						errs <- err
					}
					return err
				}
			}
		}
	}
}

// errAuth 是内部哨兵：命中即停采集。
var errAuth = errors.New("私信采集鉴权失效")

// poll 拉一轮并产出事件；acks 非 nil 时每条事件都要等到桥的持久化回执。
func (c *Collector) poll(ctx context.Context, events chan<- event.Event, acks <-chan collector.DeliveryAck) error {
	batch, err := c.fetcher.Fetch(ctx)
	if err != nil {
		var kinded *Error
		if errors.As(err, &kinded) && kinded.Kind == KindAuth {
			return fmt.Errorf("%w: %v", errAuth, err)
		}
		return err
	}
	// 整批处理（含水位提交）结束前一直持有账号切换准入；
	// 中途取消也释放，避免切号被一个已放弃的批次长期挡住。
	if batch.Close != nil {
		defer batch.Close()
	}
	self := strings.TrimSpace(batch.SelfID)
	if len(batch.Messages) > 0 && !validMID(self) {
		// 没有接收账号就无法把事件绑定到具体会话/账号；直接报错好过产出无主事件。
		return &Error{Kind: KindInput, Cause: errors.New("私信批次缺少接收账号，拒绝产出归属不明的事件")}
	}
	now := c.opts.Now()
	// 稳定顺序：按时间升序，保证下游看到的是会话顺序
	sort.SliceStable(batch.Messages, func(i, j int) bool {
		if !batch.Messages[i].At.Equal(batch.Messages[j].At) {
			return batch.Messages[i].At.Before(batch.Messages[j].At)
		}
		return batch.Messages[i].ID < batch.Messages[j].ID
	})
	for _, m := range batch.Messages {
		ev, seenKey, ok := c.toEvent(m, now, self)
		if !ok {
			continue
		}
		select {
		case events <- ev:
		case <-ctx.Done():
			return nil
		}
		if acks != nil {
			// channel 接收不等于 PG 落库：必须等桥回执确认后才算这条消息成功。
			select {
			case ack := <-acks:
				if ack.EventID != ev.ID {
					return fmt.Errorf("私信采集确认错位：期望 %s，实际 %s", ev.ID, ack.EventID)
				}
				if ack.Err != nil {
					return fmt.Errorf("私信事件持久化失败：%w", ack.Err)
				}
			case <-ctx.Done():
				return nil
			}
		}
		// 确认成功后才记已见并允许推进水位；未确认的消息下一轮重拉（事件 ID 幂等）。
		c.markSeen(seenKey)
		c.recordEvent(now)
	}
	if c.opts.OnBatchProcessed != nil && (len(batch.ReadStates) > 0 || len(batch.SelfOutbounds) > 0) {
		c.opts.OnBatchProcessed(ctx, self, batch.ReadStates, batch.SelfOutbounds)
	}
	if batch.Commit != nil {
		if err := batch.Commit(); err != nil {
			return fmt.Errorf("保存私信采集水位：%w", err)
		}
	}
	return nil
}

// toEvent 校验并构造事件；返回完整事件 ID 供成功确认后记已见。
//
// recvActor 是批次绑定的接收账号 MID，必须先在 poll 校验过。
func (c *Collector) toEvent(m Message, now time.Time, recvActor string) (event.Event, string, bool) {
	id := strings.TrimSpace(m.ID)
	peer := strings.TrimSpace(m.PeerID)
	text := strings.TrimSpace(m.Text)
	images := safeImages(m.Images)
	if text == "" && len(images) > 0 {
		// 纯图片消息也要成为事件：正文用占位，图片放 Meta 供视觉识别。
		text = "[图片]"
	}
	if id == "" || peer == "" || text == "" || !validMID(peer) {
		return event.Event{}, "", false
	}
	if len([]rune(text)) > maxTextRunes {
		text = string([]rune(text)[:maxTextRunes])
	}
	eventID := "dm:" + recvActor + ":" + peer + ":" + id
	if c.saw(eventID) {
		return event.Event{}, "", false
	}
	// 保留原始平台时间；平台缺时间戳时保持零值，严禁用采集时刻冒充平台时间。
	at := m.At
	timeTrust := "missing"
	platformAt := ""
	if !at.IsZero() {
		at = at.UTC()
		timeTrust = "platform"
		platformAt = at.Format(time.RFC3339)
	}
	name := strings.TrimSpace(m.PeerName)
	if name == "" {
		name = peer
	}
	mode := strings.TrimSpace(m.CollectMode)
	if mode == "" {
		mode = "unknown"
	}
	sourceKind := strings.TrimSpace(m.SourceKind)
	if sourceKind == "" {
		sourceKind = "unknown"
	}
	readStatus := strings.TrimSpace(m.ReadStatus)
	switch {
	case m.AlreadyRead || readStatus == ReadStatusRead:
		readStatus = ReadStatusRead
	case readStatus == ReadStatusUnread:
		readStatus = ReadStatusUnread
	default:
		readStatus = ReadStatusUnknown
	}
	alreadyReadVal := "unknown"
	switch readStatus {
	case ReadStatusRead:
		alreadyReadVal = "true"
	case ReadStatusUnread:
		alreadyReadVal = "false"
	}
	// 平台已读与回复处理分离：
	// 未读消息，或已有会话游标且经完整会话流核对确认同账号之后无出站的「手机只读」消息，均可保持 post_baseline=true。
	readEligible := readStatus == ReadStatusUnread || (readStatus == ReadStatusRead && m.RemoteReplied == "false")
	postBaseline := !historyMedia(m.MsgType) && m.PostBaseline && mode == "poll" && sourceKind == "session_msgs" && timeTrust == "platform" &&
		readEligible && m.RemoteReplied != "true" && !m.HasGap
	metaFields := map[string]string{
		event.MetaRecvActor: recvActor,
		"peer_id":           peer,
		"msg_key":           id,
		"collect_mode":      mode,
		"collect_source":    sourceKind,
		"time_trust":        timeTrust,
		"read_status":       readStatus,
		"already_read":      alreadyReadVal,
		"post_baseline":     boolString(postBaseline),
	}
	if m.MsgType != "" {
		metaFields["msg_type"] = m.MsgType
	}
	if seq := strings.TrimSpace(m.Seqno); seq != "" {
		metaFields["msg_seqno"] = seq
	}
	if ack := strings.TrimSpace(m.AckSeqno); ack != "" {
		metaFields["ack_seqno"] = ack
	}
	if m.UnreadCount != nil {
		metaFields["unread_count"] = fmt.Sprintf("%d", *m.UnreadCount)
	}
	if rr := strings.TrimSpace(m.RemoteReplied); rr != "" {
		metaFields["remote_replied"] = rr
	}
	if oid := strings.TrimSpace(m.RemoteOutboundID); oid != "" {
		metaFields["remote_outbound_id"] = oid
	}
	if oseq := strings.TrimSpace(m.RemoteOutboundSeq); oseq != "" {
		metaFields["remote_outbound_seq"] = oseq
	}
	if m.HasGap {
		metaFields["has_gap"] = "true"
	}
	if cs := strings.TrimSpace(m.CursorSnapshot); cs != "" {
		metaFields["cursor_snapshot"] = cs
	}
	if m.OfflineResumed && postBaseline {
		metaFields["offline_resumed"] = "true"
	}
	if platformAt != "" {
		metaFields["platform_at"] = platformAt
	}
	if len(images) > 0 {
		if encoded, err := json.Marshal(images); err == nil {
			metaFields["images"] = string(encoded)
		}
	}
	meta, _ := json.Marshal(metaFields)
	return event.Event{
		ID:             eventID,
		Channel:        event.ChDM,
		Dir:            event.DirIn,
		Private:        true,
		Session:        event.DMSession(recvActor, peer),
		FromID:         peer,
		FromName:       name,
		Text:           text,
		At:             at,
		Status:         event.StatusPending,
		Meta:           meta,
		CollectedAt:    now.UTC(),
		CollectMode:    mode,
		ConversationID: conversation.Key(event.Event{Channel: event.ChDM, Session: event.DMSession(recvActor, peer), Private: true}),
	}, eventID, true
}

func boolString(v bool) string {
	if v {
		return "true"
	}
	return "false"
}

// validMID 校验 B站 UID：纯数字且长度受限，才能安全拼进事件 ID/Session。
func validMID(value string) bool {
	if value == "" || len(value) > 32 {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (c *Collector) saw(id string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	_, ok := c.seen[id]
	return ok
}

// markSeen 记录完整事件 ID。超过上限时整体重建（简易有界集）。
func (c *Collector) markSeen(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.seen) >= maxSeen {
		// map 无序，这里直接重建：宁可重看几条，也不无限增长
		c.seen = make(map[string]struct{}, maxSeen/2)
	}
	c.seen[id] = struct{}{}
}

func (c *Collector) record() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.health.OK = false
	c.health.LastError = "私信采集失败"
	c.health.Reconnects++
}

func (c *Collector) recordEvent(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.health.OK = true
	c.health.LastEventAt = now
}

// Session 是平台会话结构（解析用）。
type Session struct {
	TalkerID json.RawMessage `json:"talker_id"`
	// LastMsg 是会话里最近一条消息。
	LastMsg struct {
		MsgKey    json.RawMessage `json:"msg_key"`
		SenderUID json.RawMessage `json:"sender_uid"`
		MsgType   json.RawMessage `json:"msg_type"`
		Content   string          `json:"content"`
		Timestamp int64           `json:"timestamp"`
	} `json:"last_msg"`
}

// ParseSessions 解析 /msg/sessions 的响应体（只取「不是我发的」消息）。
//
// 用 RawMessage 兼容平台把 uid 写成字符串或数字两种形态。
func ParseSessions(body []byte, selfID string) ([]Message, error) {
	var payload struct {
		Code int `json:"code"`
		Data struct {
			Sessions []Session `json:"session_list"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, &Error{Kind: KindNetwork, Cause: errors.New("会话响应不是合法JSON")}
	}
	if payload.Code != 0 {
		return nil, &Error{Kind: KindAuth, Cause: fmt.Errorf("会话接口返回 code %d", payload.Code)}
	}
	self := strings.TrimSpace(selfID)
	out := make([]Message, 0, len(payload.Data.Sessions))
	for _, s := range payload.Data.Sessions {
		peer := rawID(s.TalkerID)
		msgID := rawID(s.LastMsg.MsgKey)
		sender := rawID(s.LastMsg.SenderUID)
		typ := rawID(s.LastMsg.MsgType)
		text, images := describeMedia(typ, s.LastMsg.Content)
		if peer == "" || msgID == "" || text == "" {
			continue
		}
		if self != "" && sender == self {
			continue // 自己发的，不采集
		}
		at := time.Time{}
		if s.LastMsg.Timestamp > 0 {
			at = time.Unix(s.LastMsg.Timestamp, 0)
		}
		out = append(out, Message{
			ID:     msgID,
			PeerID: peer, MsgType: typ, Images: images,
			Text:         text,
			At:           at,
			CollectMode:  "session_summary",
			SourceKind:   "session_summary",
			PostBaseline: false,
		})
	}
	return out, nil
}

// rawID 兼容 "123" 与 123 两种 JSON 形态。
func rawID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err == nil {
		return n.String()
	}
	return ""
}
