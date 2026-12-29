package bilibili

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/bili"
	"RaiseMyFish/internal/collector"
	collectordm "RaiseMyFish/internal/collector/dm"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	oldevent "RaiseMyFish/internal/event"
	"go.uber.org/zap"
)

// DMOptions 是私信通道配置。
type DMOptions struct {
	SelfID          string
	CookieEnv       string
	CookieFileEnv   string
	Interval        time.Duration
	CursorPath      string
	Timeout         time.Duration
	Continuity      channel.ContinuityStore
	OnSelfOutbounds func(ctx context.Context, selfID string, outbounds []collectordm.OutboundObservation)
}

// DM 实现私信 Channel。
type DM struct {
	client    *bili.Client
	collector *collectordm.Collector
	selfID    string
	log       *zap.Logger
	mu        sync.RWMutex
	running   bool
	lastError string
	closed    atomic.Bool
}

// NewDM 构造私信通道，不联网。
func NewDM(opts DMOptions, log *zap.Logger) (*DM, error) {
	if log == nil {
		return nil, errors.New("日志器不能为 nil")
	}
	cookie, err := loadCookie(opts.CookieEnv, opts.CookieFileEnv)
	if err != nil {
		return nil, err
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	client, err := bili.New(bili.Options{Cookie: cookie, SelfMID: opts.SelfID, Timeout: timeout, Client: inboundHTTP(timeout)})
	if err != nil {
		return nil, err
	}
	fetcher := collectordm.NewBiliFetcher(client, opts.SelfID, 100)
	if opts.Continuity != nil {
		fetcher.Cursors = &DMCursorStoreAdapter{Store: opts.Continuity}
	} else if strings.TrimSpace(opts.CursorPath) != "" {
		cursors, err := collectordm.NewFileCursorStore(opts.CursorPath)
		if err != nil {
			return nil, err
		}
		fetcher.Cursors = cursors
	}
	interval := opts.Interval
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	var onBatch func(context.Context, string, []collectordm.SessionReadState, []collectordm.OutboundObservation)
	if opts.Continuity != nil || opts.OnSelfOutbounds != nil {
		cont := opts.Continuity
		onOut := opts.OnSelfOutbounds
		onBatch = func(ctx context.Context, selfID string, readStates []collectordm.SessionReadState, outbounds []collectordm.OutboundObservation) {
			if cont != nil {
				now := time.Now().UTC()
				for _, rs := range readStates {
					_ = cont.SaveReadState(ctx, channel.ReadStateRecord{
						AccountID:   selfID,
						Channel:     event.ChannelDM,
						TargetKey:   rs.PeerID,
						AckSeq:      rs.AckSeqno,
						UnreadCount: rs.UnreadCount,
						UpdatedAt:   now,
					})
				}
			}
			if onOut != nil && len(outbounds) > 0 {
				onOut(ctx, selfID, outbounds)
			}
		}
	}
	collector, err := collectordm.New(fetcher, collectordm.Options{Interval: interval, OnBatchProcessed: onBatch, Log: log})
	if err != nil {
		return nil, err
	}
	return &DM{client: client, collector: collector, selfID: opts.SelfID, log: log}, nil
}

// Name 返回通道名。
func (c *DM) Name() event.Channel { return event.ChannelDM }

// VerifyInboundReply 按原始消息身份重新检查会话中是否有后续同账号出站。
func (c *DM) VerifyInboundReply(ctx context.Context, incoming event.Event) (string, string) {
	prov, parsed := event.ParseDMProvenance(incoming)
	recv, peer, key, bound := event.DMInboundKey(incoming)
	target, err := strconv.ParseUint(prov.MsgSeqno, 10, 64)
	if !parsed || !bound || err != nil || target == 0 || incoming.Channel != event.ChannelDM ||
		incoming.Kind != event.KindMessage || incoming.ActorID != peer || recv == peer ||
		incoming.OccurredAt.IsZero() || prov.CollectSource != event.DMCollectSourceSessionMsgs ||
		prov.TimeTrust != event.DMTimeTrustPlatform || (c.selfID != "" && recv != c.selfID) {
		return "unknown", ""
	}
	self, err := c.client.Nav(ctx)
	if err != nil || self.MID != recv {
		return "unknown", ""
	}
	return verifyDMSessionReply(collectordm.WithMediaDecode(ctx), c.client.DMSessionMessagesPage, recv, peer, key, target, incoming.OccurredAt)
}

func verifyDMSessionReply(ctx context.Context, fetch func(context.Context, string, int, string) (bili.DMMessagePage, error), recv, peer, key string, target uint64, occurredAt time.Time) (string, string) {
	var before uint64
	var cursor string
	var laterOutbound string
	for range 4 {
		page, err := fetch(ctx, peer, 50, cursor)
		if err != nil || page.Count == 0 || page.Count != len(page.Messages)+len(page.Skipped) {
			return "unknown", ""
		}
		var lowest uint64
		var found bool
		for index, msg := range slices.Concat(page.Messages, page.Skipped) {
			seq, err := strconv.ParseUint(msg.Seqno, 10, 64)
			if err != nil || seq == 0 || (before != 0 && seq >= before) {
				return "unknown", ""
			}
			if lowest == 0 || seq < lowest {
				lowest = seq
			}
			if seq > target {
				if msg.MsgKey == "" || (msg.SenderUID != peer && msg.SenderUID != recv) {
					return "unknown", ""
				}
				if msg.SenderUID == recv && laterOutbound == "" {
					laterOutbound = msg.MsgKey
				}
			}
			if seq == target {
				if index >= len(page.Messages) || msg.MsgKey != key || msg.SenderUID != peer || msg.Timestamp != occurredAt.Unix() {
					return "unknown", ""
				}
				found = true
			}
		}
		if found {
			if laterOutbound != "" {
				return "true", laterOutbound
			}
			return "false", ""
		}
		if lowest <= target || !page.HasMore {
			break
		}
		before, cursor = lowest, strconv.FormatUint(lowest, 10)
	}
	return "unknown", ""
}

// Start 运行私信采集，并在新 EventLog 持久化成功后才推进平台水位。
func (c *DM) Start(ctx context.Context, sink event.Ingestor) error {
	if sink == nil {
		return errors.New("私信事件 sink 不能为空")
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan oldevent.Event, 16)
	acks := make(chan collector.DeliveryAck, 1)
	errs := make(chan error, 8)
	done := make(chan error, 1)
	go func() { done <- c.collector.StartAck(child, events, acks, errs) }()
	c.setRunning(true)
	defer c.setRunning(false)
	for {
		select {
		case <-ctx.Done():
			cancel()
			<-done //nolint:errcheck // 取消后只等待采集器退出
			return nil
		case err := <-done:
			if err != nil {
				c.setError(err)
				return err
			}
			return nil
		case err := <-errs:
			c.setError(err)
			c.log.Warn("私信采集报告异常", zap.String("action", "dm_collect_error"))
		case old := <-events:
			next, keep := mapDMEvent(old)
			if !keep || next.AddresseeID != strings.TrimSpace(c.selfID) {
				acks <- collector.DeliveryAck{EventID: old.ID}
				continue
			}
			_, err := sink.Ingest(ctx, next)
			acks <- collector.DeliveryAck{EventID: old.ID, Err: err}
			if err != nil {
				c.setError(err)
				cancel()
				<-done //nolint:errcheck // 取消后只等待采集器退出
				return err
			}
		}
	}
}

func mapDMEvent(old oldevent.Event) (event.Event, bool) {
	threadID := "dm:" + old.Session
	meta := map[string]any{}
	if len(old.Meta) > 0 {
		_ = json.Unmarshal(old.Meta, &meta)
	}
	strMeta := func(key string) string {
		if v, ok := meta[key]; ok {
			if s, ok := v.(string); ok {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	recvActor := strMeta(oldevent.MetaRecvActor)
	peerID := strMeta("peer_id")
	if sRecv, sPeer, ok := oldevent.SplitDMSession(old.Session); ok {
		if recvActor != "" && recvActor != sRecv || peerID != "" && peerID != sPeer {
			return event.Event{}, false
		}
		if recvActor == "" {
			recvActor = sRecv
		}
		if peerID == "" {
			peerID = sPeer
		}
	}
	if peerID == "" {
		peerID = strings.TrimSpace(old.FromID)
	}
	msgKey := strMeta("msg_key")
	if msgKey == "" && strings.HasPrefix(old.ID, "dm:") {
		parts := strings.Split(strings.TrimPrefix(old.ID, "dm:"), ":")
		if len(parts) == 3 {
			msgKey = strings.TrimSpace(parts[2])
		}
	}
	collectMode := strMeta("collect_mode")
	if collectMode == "" {
		collectMode = strings.TrimSpace(old.CollectMode)
	}
	collectSource := strMeta("collect_source")
	timeTrust := strMeta("time_trust")
	platformAt := strMeta("platform_at")
	if old.At.IsZero() {
		timeTrust = event.DMTimeTrustMissing
		platformAt = ""
	} else if timeTrust == "" {
		timeTrust = event.DMTimeTrustPlatform
		if platformAt == "" {
			platformAt = old.At.UTC().Format(time.RFC3339)
		}
	}
	readStatus := strMeta("read_status")
	alreadyRead := strMeta("already_read")
	postBaseline := strMeta("post_baseline")

	next := event.Event{
		ID: old.ID, DedupeKey: old.ID, Source: "bilibili-dm", Channel: event.ChannelDM,
		ThreadID: threadID, ActorID: old.FromID, ActorName: old.FromName,
		AddresseeID: recvActor, Kind: event.KindMessage, Text: old.Text,
		Scope: event.ScopeUserPrivate, Payload: append([]byte(nil), old.Meta...),
		OccurredAt: old.At, ReceivedAt: old.CollectedAt,
	}
	next = event.AttachDMProvenance(next, event.DMProvenance{
		RecvActor:         recvActor,
		PeerID:            peerID,
		MsgKey:            msgKey,
		MsgSeqno:          strMeta("msg_seqno"),
		AckSeqno:          strMeta("ack_seqno"),
		UnreadCount:       strMeta("unread_count"),
		CollectMode:       collectMode,
		CollectSource:     collectSource,
		TimeTrust:         timeTrust,
		PlatformAt:        platformAt,
		ReadStatus:        readStatus,
		AlreadyRead:       alreadyRead,
		PostBaseline:      postBaseline,
		RemoteReplied:     strMeta("remote_replied"),
		RemoteOutboundID:  strMeta("remote_outbound_id"),
		RemoteOutboundSeq: strMeta("remote_outbound_seq"),
		HasGap:            strMeta("has_gap"),
		CursorSnapshot:    strMeta("cursor_snapshot"),
		OfflineResumed:    strMeta("offline_resumed"),
	})
	return next, true
}

// Send 直接调用B站私信发送；平台 msg_key 是接受回执，不做只读伪造核验。
func (c *DM) Send(ctx context.Context, act action.Action) (action.Receipt, error) {
	if c == nil || c.closed.Load() {
		return action.Receipt{}, &deliveryError{Code: "disabled", Cause: channel.ErrDisabled}
	}
	peer := strings.TrimSpace(act.AddresseeID)
	if !digits(peer) {
		peer = dmPeerFromThread(act.ThreadID)
	}
	if !digits(peer) {
		return action.Receipt{}, &action.Error{Code: "input", Permanent: true}
	}
	text := strings.TrimSpace(act.Text)
	if text == "" || utf8.RuneCountInString(text) > 500 {
		return action.Receipt{}, &action.Error{Code: "input", Permanent: true}
	}
	msgID, err := c.client.SendMessage(ctx, peer, text)
	if err != nil {
		return action.Receipt{}, mapBiliError(err)
	}
	if strings.TrimSpace(msgID) == "" {
		return action.Receipt{}, &deliveryError{Code: "unconfirmed"}
	}
	return action.Receipt{
		ActionID: act.ID, PlatformMsgID: msgID, Verified: true,
		Evidence: "platform_ack", ReceivedAt: time.Now().UTC(),
	}, nil
}

func dmPeerFromThread(threadID string) string {
	threadID = strings.TrimPrefix(threadID, "dm:")
	parts := strings.Split(threadID, ":")
	if len(parts) != 2 {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

// Verify 私信没有安全只读回读，必须返回未验证。
func (c *DM) Verify(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{Verified: false, Evidence: "not_supported"}, nil
}

// Health 返回健康快照。
func (c *DM) Health() channel.Health {
	h := c.collector.Health()
	c.mu.RLock()
	defer c.mu.RUnlock()
	return channel.Health{
		OK: h.OK || c.running, Running: c.running, Offline: h.Offline,
		LastEventAt: h.LastEventAt, LastError: c.lastError, Reconnects: h.Reconnects,
	}
}

func (c *DM) setRunning(value bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running = value
}

func (c *DM) setError(err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastError = safeError(err)
}

// Close 标记关闭。
func (c *DM) Close() error {
	c.closed.Store(true)
	return nil
}

func mapBiliError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, bili.ErrNoCredential) || errors.Is(err, bili.ErrNotLoggedIn) {
		return &deliveryError{Code: "auth", Cause: err}
	}
	var be *bili.Error
	if errors.As(err, &be) {
		if be.Status == 429 || be.Code == -509 || be.Code == -412 {
			return &deliveryError{Code: "rate_limit", Cause: err}
		}
		return &deliveryError{Code: "platform", Cause: err}
	}
	return &deliveryError{Code: "network", Cause: err}
}

var _ channel.Channel = (*DM)(nil)
