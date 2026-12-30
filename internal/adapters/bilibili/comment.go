package bilibili

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/bili"
	"RaiseMyFish/internal/collector"
	collectorcomment "RaiseMyFish/internal/collector/comment"
	collectormsgfeed "RaiseMyFish/internal/collector/msgfeed"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	oldevent "RaiseMyFish/internal/event"
	"go.uber.org/zap"
)

// CommentOptions 是评论通道配置。
type CommentOptions struct {
	SelfID        string
	SelfName      string
	CookieEnv     string
	CookieFileEnv string
	Interval      time.Duration
	CursorPath    string
	APIRoot       string
	Timeout       time.Duration
	Continuity    channel.ContinuityStore
	OwnedAssets   bool
	IdentityID    string
}

// Comment 实现评论 Channel。
type Comment struct {
	client      *bili.Client
	collector   *collectormsgfeed.Collector
	owned       *collectorcomment.OwnedSource
	interval    time.Duration
	identityID  string
	cookie      string
	csrf        string
	selfID      string
	selfName    string
	apiRoot     string
	http        *http.Client
	log         *zap.Logger
	mu          sync.RWMutex
	running     bool
	ownedReady  bool
	lastError   string
	lastOwnedAt time.Time
	closed      atomic.Bool
}

// NewComment 构造评论通道，不联网。
func NewComment(opts CommentOptions, log *zap.Logger) (*Comment, error) {
	if log == nil {
		return nil, errors.New("日志器不能为 nil")
	}
	cookie, err := loadCookie(opts.CookieEnv, opts.CookieFileEnv)
	if err != nil {
		return nil, err
	}
	csrf := bili.CSRFToken(cookie)
	if csrf == "" {
		return nil, errors.New("凭据缺少 bili_jct")
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	client, err := bili.New(bili.Options{APIRoot: opts.APIRoot, Cookie: cookie, SelfMID: opts.SelfID, Timeout: timeout, Client: inboundHTTP(timeout)})
	if err != nil {
		return nil, err
	}
	source := &collectormsgfeed.BiliSource{Client: client, SelfID: opts.SelfID, Log: log}
	if opts.Continuity != nil {
		source.Cursors = &MsgfeedCursorStoreAdapter{Store: opts.Continuity}
		source.VerifyReply = (*bili.Client).CheckCommentReply
	} else if strings.TrimSpace(opts.CursorPath) != "" {
		cursors, err := collectormsgfeed.NewFileCursorStore(opts.CursorPath)
		if err != nil {
			return nil, err
		}
		source.Cursors = cursors
	}
	interval := opts.Interval
	if interval <= 0 {
		interval = time.Minute
	}
	var onBatch func(context.Context, string, int64)
	if opts.Continuity != nil {
		cont := opts.Continuity
		onBatch = func(ctx context.Context, selfID string, lastViewAt int64) {
			if lastViewAt <= 0 {
				return
			}
			lv := time.Unix(lastViewAt, 0).UTC()
			_ = cont.SaveReadState(ctx, channel.ReadStateRecord{
				AccountID:  selfID,
				Channel:    event.ChannelComment,
				TargetKey:  "msgfeed",
				LastViewAt: &lv,
				UpdatedAt:  time.Now().UTC(),
			})
		}
	}
	collector, err := collectormsgfeed.New(source, collectormsgfeed.Options{Interval: interval, OnBatchProcessed: onBatch, Log: log})
	if err != nil {
		return nil, err
	}
	apiRoot := strings.TrimRight(strings.TrimSpace(opts.APIRoot), "/")
	if apiRoot == "" {
		apiRoot = "https://api.bilibili.com"
	}
	var owned *collectorcomment.OwnedSource
	if opts.OwnedAssets {
		if opts.Continuity == nil {
			return nil, errors.New("自有作品评论需要共享游标与回复账本")
		}
		owned = collectorcomment.NewOwnedSource(client, cookie, opts.SelfID, apiRoot, timeout, opts.Continuity, log)
	}
	return &Comment{
		client: client, collector: collector, cookie: cookie, csrf: csrf,
		owned: owned, interval: interval, identityID: opts.IdentityID,
		selfID: strings.TrimSpace(opts.SelfID), selfName: strings.TrimSpace(opts.SelfName),
		apiRoot: apiRoot, http: &http.Client{Timeout: timeout}, log: log,
	}, nil
}

// Name 返回通道名。
func (c *Comment) Name() event.Channel { return event.ChannelComment }

// VerifyInboundReply 在真实投递前重新核对原评论所属楼层。
func (c *Comment) VerifyInboundReply(ctx context.Context, incoming event.Event) (string, string) {
	p, ok := event.ParseCommentProvenance(incoming)
	if !ok || p.RecvActor != c.selfID {
		return "unknown", ""
	}
	return c.client.CheckCommentReply(ctx, c.selfID, bili.MsgfeedItem{
		BusinessID: p.CommentType, SubjectID: p.OID, SourceID: p.Parent,
		RootID: p.Root, UserMID: incoming.ActorID,
	})
}

// Start 运行消息中心采集，并在 EventLog 持久化后才提交游标。
func (c *Comment) Start(ctx context.Context, sink event.Ingestor) error {
	if sink == nil {
		return errors.New("评论事件 sink 不能为空")
	}
	if c.owned != nil {
		return c.startOwned(ctx, sink)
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
			c.log.Warn("评论采集报告异常", zap.String("action", "comment_collect_error"))
		case old := <-events:
			next := mapCommentEvent(old, c.selfID, c.selfName)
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

func (c *Comment) startOwned(ctx context.Context, sink event.Ingestor) error {
	c.setRunning(true)
	defer c.setRunning(false)
	seen := make(map[string]bool)
	for {
		if ctx.Err() != nil {
			return nil
		}
		err := c.pollComments(ctx, sink, seen)
		c.mu.Lock()
		c.ownedReady = err == nil
		c.lastError = ownedCommentHealthError(err)
		c.mu.Unlock()
		timer := time.NewTimer(c.interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
	}
}

func ownedCommentHealthError(err error) string {
	var pageErr *collectorcomment.Error
	if errors.As(err, &pageErr) {
		return pageErr.Error()
	}
	var platformErr *bili.Error
	if errors.As(err, &platformErr) {
		switch {
		case platformErr.Status > 0:
			return fmt.Sprintf("评论采集接口返回 HTTP %d", platformErr.Status)
		case platformErr.Code != 0:
			return fmt.Sprintf("评论采集接口返回平台错误码 %d", platformErr.Code)
		default:
			return "评论采集接口请求失败"
		}
	}
	return safeError(err)
}

func mapCommentEvent(old oldevent.Event, selfID, selfName string) event.Event {
	replyToSelf := false
	if strings.TrimSpace(selfID) != "" && len(old.Meta) > 0 {
		if p, ok := event.ParseCommentProvenance(event.Event{Payload: old.Meta}); ok &&
			p.RecvActor == strings.TrimSpace(selfID) && (p.Feed == "reply" || p.Feed == "at") {
			replyToSelf = true
		}
	}
	hints := event.ClassifyMessage(old.Text, selfID, selfName, replyToSelf)
	if hints.Salience < 0.35 {
		hints.Salience = 0.35
		hints.Tags = append(hints.Tags, "comment")
	}
	return event.Event{
		ID: old.ID, DedupeKey: old.ID, Source: "bilibili-comment", Channel: event.ChannelComment,
		ThreadID: "comment:" + old.Session, ActorID: old.FromID, ActorName: old.FromName,
		AddresseeID: hints.AddresseeID,
		ReplyTo:     old.ReplyTo, Kind: event.KindMessage, Text: commentText(old), Scope: event.ScopePublic,
		Salience: hints.Salience, Tags: hints.Tags,
		Payload: append([]byte(nil), old.Meta...), OccurredAt: old.At, ReceivedAt: old.CollectedAt,
	}
}

type commentTarget struct {
	CommentType int    `json:"comment_type"`
	Root        string `json:"root"`
	Parent      string `json:"parent"`
}

// Send 直接 POST 评论回复；code=0 且 rpid 是平台接受回执。
func (c *Comment) Send(ctx context.Context, act action.Action) (action.Receipt, error) {
	if c == nil || c.closed.Load() {
		return action.Receipt{}, &deliveryError{Code: "disabled", Cause: channel.ErrDisabled}
	}
	oid := strings.TrimPrefix(act.ThreadID, "comment:")
	if !digits(oid) {
		return action.Receipt{}, &action.Error{Code: "input", Permanent: true}
	}
	var target commentTarget
	if len(act.Metadata) > 0 {
		_ = json.Unmarshal(act.Metadata, &target)
	}
	if target.Parent == "" {
		target.Parent = commentRPID(act.ReplyToEventID)
	}
	if !digits(target.Parent) {
		return action.Receipt{}, &action.Error{Code: "input", Permanent: true}
	}
	if target.CommentType == 0 {
		target.CommentType = 1
	}
	if target.Root == "" {
		target.Root = target.Parent
	}
	text := strings.TrimSpace(act.Text)
	if text == "" || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return action.Receipt{}, &action.Error{Code: "input", Permanent: true}
	}
	if runes := []rune(text); len(runes) > 200 {
		text = string(runes[:200])
	}
	form := url.Values{}
	form.Set("oid", oid)
	form.Set("type", strconv.Itoa(target.CommentType))
	form.Set("message", text)
	form.Set("root", target.Root)
	form.Set("parent", target.Parent)
	form.Set("csrf", c.csrf)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.apiRoot+"/x/v2/reply/add", strings.NewReader(form.Encode()))
	if err != nil {
		return action.Receipt{}, &action.Error{Code: "input", Permanent: true, Cause: err}
	}
	req.Header.Set("Cookie", c.cookie)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Referer", "https://www.bilibili.com/")
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) fishd/comment")
	resp, err := c.http.Do(req)
	if err != nil {
		return action.Receipt{}, &deliveryError{Code: "network", Cause: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if resp.StatusCode == http.StatusTooManyRequests {
			return action.Receipt{}, &deliveryError{Code: "rate_limit"}
		}
		return action.Receipt{}, &deliveryError{Code: "platform"}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return action.Receipt{}, &deliveryError{Code: "unknown", Cause: err}
	}
	var env struct {
		Code json.RawMessage `json:"code"`
		Data struct {
			RPID    json.RawMessage `json:"rpid"`
			RPIDStr json.RawMessage `json:"rpid_str"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return action.Receipt{}, &deliveryError{Code: "unknown"}
	}
	code, ok := bili.ParseEnvelopeCode(env.Code)
	if !ok {
		return action.Receipt{}, &deliveryError{Code: "unknown"}
	}
	if code != 0 {
		if code == -509 || code == -412 {
			return action.Receipt{}, &deliveryError{Code: "rate_limit"}
		}
		return action.Receipt{}, &deliveryError{Code: fmt.Sprintf("platform_%d", code)}
	}
	rpid := rawID(env.Data.RPID)
	if rpid == "" {
		rpid = rawID(env.Data.RPIDStr)
	}
	if !digits(rpid) {
		return action.Receipt{}, &deliveryError{Code: "unconfirmed"}
	}
	return action.Receipt{
		ActionID: act.ID, PlatformMsgID: rpid, Verified: true,
		Evidence: "platform_ack", ReceivedAt: time.Now().UTC(),
	}, nil
}

func rawID(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	value := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	if value == "null" {
		return ""
	}
	return value
}

func commentRPID(eventID string) string {
	parts := strings.Split(eventID, ":")
	if len(parts) != 3 {
		return ""
	}
	return strings.TrimSpace(parts[2])
}

// Verify 评论没有安全只读回读，必须返回未验证。
func (c *Comment) Verify(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{Verified: false, Evidence: "not_supported"}, nil
}

// Health 返回健康。
func (c *Comment) Health() channel.Health {
	h := c.collector.Health()
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.owned != nil {
		return channel.Health{
			OK: c.running && c.ownedReady && c.lastError == "", Running: c.running,
			LastEventAt: c.lastOwnedAt, LastError: c.lastError,
		}
	}
	return channel.Health{
		OK: h.OK && c.running, Running: c.running, Offline: h.Offline,
		LastEventAt: h.LastEventAt, LastError: h.LastError, Reconnects: h.Reconnects,
	}
}

func (c *Comment) setRunning(value bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running = value
	c.ownedReady = false
}

func (c *Comment) setError(err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastError = safeError(err)
}

// Close 标记关闭。
func (c *Comment) Close() error {
	c.closed.Store(true)
	return nil
}

var _ channel.Channel = (*Comment)(nil)

func commentText(old oldevent.Event) string {
	var fields struct {
		Title  string `json:"topic_title"`
		Root   string `json:"root_text"`
		Parent string `json:"parent_text"`
	}
	if json.Unmarshal(old.Meta, &fields) != nil {
		return old.Text
	}
	text := old.Text
	if fields.Title != "" {
		text += "\n【主题】" + fields.Title
	}
	if fields.Root != "" {
		text += "\n【根评论】" + fields.Root
	}
	if fields.Parent != "" && fields.Parent != fields.Root {
		text += "\n【被回复内容】" + fields.Parent
	}
	return text
}

func (c *Comment) pollComments(ctx context.Context, sink event.Ingestor, seen map[string]bool) error {
	// 单轮去重独立于跨轮缓存，避免缓存达到容量清空时重复写入。
	batch := make(map[string]bool)
	ingest := func(ctx context.Context, old oldevent.Event) error {
		if batch[old.ID] || seen[old.ID] {
			return nil
		}
		next := mapCommentEvent(old, c.selfID, c.selfName)
		// 自有作品上的入站评论即使没有点名，也有确定的回复对象。
		next.AddresseeID = c.identityID
		if next.AddresseeID == "" {
			next.AddresseeID = c.selfID
		}
		_, ingestErr := sink.Ingest(ctx, next)
		if ingestErr == nil {
			c.mu.Lock()
			if len(seen) >= 8192 {
				clear(seen)
			}
			batch[old.ID] = true
			seen[old.ID] = true
			c.lastOwnedAt = time.Now().UTC()
			c.mu.Unlock()
		}
		return ingestErr
	}
	return c.owned.PollWithFeed(ctx, ingest, c.collector.Poll)
}
