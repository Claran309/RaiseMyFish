// Package bilibili 把现有B站协议客户端适配成新 Channel 端口。
package bilibili

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	collectorlive "RaiseMyFish/internal/collector/live"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	oldevent "RaiseMyFish/internal/event"
	"RaiseMyFish/internal/sender"
	senderlive "RaiseMyFish/internal/sender/live"
	"go.uber.org/zap"
)

// LiveOptions 是直播通道配置。
type LiveOptions struct {
	RoomID         string
	SelfID         string
	SelfName       string
	CookieEnv      string
	CookieFileEnv  string
	NodePath       string
	AwaitScript    string
	SendScript     string
	HTTPTimeout    time.Duration
	ConnectTimeout time.Duration
	Heartbeat      time.Duration
	IdleTimeout    time.Duration
	StartupTimeout time.Duration
	BackoffMin     time.Duration
	BackoffMax     time.Duration
	OfflinePoll    time.Duration
	MaxFailures    int
	SendTimeout    time.Duration
}

// Live 实现 channel.Channel。
type Live struct {
	collector *collectorlive.Collector
	transport *senderlive.NodeTransport
	roomID    string
	selfID    string
	selfName  string
	log       *zap.Logger
	mu        sync.RWMutex
	running   bool
	lastError string
	closed    atomic.Bool
}

// NewLive 构造直播通道；只做静态校验，不连接平台。
func NewLive(opts LiveOptions, log *zap.Logger) (*Live, error) {
	if log == nil {
		return nil, errors.New("日志器不能为 nil")
	}
	cookie, err := loadCookie(opts.CookieEnv, opts.CookieFileEnv)
	if err != nil {
		return nil, err
	}
	co := collectorlive.DefaultOptions()
	co.RoomID = opts.RoomID
	co.SelfID = opts.SelfID
	co.NodePath = defaultString(opts.NodePath, "node")
	co.ScriptPath = defaultString(opts.AwaitScript, "tools/bili-whale/danmaku-await.mjs")
	co.Cookie = cookie
	if opts.HTTPTimeout > 0 {
		co.HTTPTimeout = opts.HTTPTimeout
	}
	if opts.ConnectTimeout > 0 {
		co.ConnectTimeout = opts.ConnectTimeout
	}
	if opts.Heartbeat > 0 {
		co.Heartbeat = opts.Heartbeat
	}
	if opts.IdleTimeout > 0 {
		co.IdleTimeout = opts.IdleTimeout
	}
	if opts.StartupTimeout > 0 {
		co.StartupTimeout = opts.StartupTimeout
	}
	if opts.BackoffMin > 0 {
		co.BackoffMin = opts.BackoffMin
	}
	if opts.BackoffMax > 0 {
		co.BackoffMax = opts.BackoffMax
	}
	if opts.OfflinePoll > 0 {
		co.OfflinePoll = opts.OfflinePoll
	}
	if opts.MaxFailures > 0 {
		co.MaxFailures = opts.MaxFailures
	}
	collector, err := collectorlive.New(co, log)
	if err != nil {
		return nil, err
	}
	sendTimeout := opts.SendTimeout
	if sendTimeout <= 0 {
		sendTimeout = 35 * time.Second
	}
	transport, err := senderlive.NewNodeTransport(senderlive.NodeOptions{
		NodePath: co.NodePath, ScriptPath: defaultString(opts.SendScript, "tools/bili-whale/danmaku.mjs"),
		Cookie: cookie, Timeout: sendTimeout,
	})
	if err != nil {
		return nil, err
	}
	return &Live{collector: collector, transport: transport, roomID: co.RoomID,
		selfID: co.SelfID, selfName: strings.TrimSpace(opts.SelfName), log: log}, nil
}

func defaultString(value, fallback string) string {
	if strings.TrimSpace(value) == "" {
		return fallback
	}
	return strings.TrimSpace(value)
}

func (c *Live) WSConnected() bool       { return c.collector.Health().OK }
func (c *Live) LiveUpdates() <-chan int { return c.collector.LiveUpdates() }

// Name 返回通道名。
func (c *Live) Name() event.Channel { return event.ChannelLive }

// Start 运行直播采集并逐条等待业务层持久化。
func (c *Live) Start(ctx context.Context, sink event.Ingestor) error {
	if sink == nil {
		return errors.New("直播事件 sink 不能为空")
	}
	child, cancel := context.WithCancel(ctx)
	defer cancel()
	events := make(chan oldevent.Event, 64)
	errs := make(chan error, 8)
	done := make(chan error, 1)
	go func() { done <- c.collector.Start(child, events, errs) }()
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
			c.log.Warn("直播采集报告异常", zap.String("action", "live_collect_error"))
		case old := <-events:
			next := mapLiveEvent(old, c.selfID, c.selfName)
			if _, err := sink.Ingest(ctx, next); err != nil {
				c.setError(err)
				cancel()
				<-done //nolint:errcheck // 取消后只等待采集器退出
				return fmt.Errorf("直播事件落库失败：%w", err)
			}
		}
	}
}

func mapLiveEvent(old oldevent.Event, selfID, selfName string) event.Event {
	threadID := "live:" + old.Session
	var meta struct {
		ReplyToID   string `json:"reply_to_id"`
		ReplyToName string `json:"reply_to_name"`
		Kind        string `json:"kind"`
	}
	_ = json.Unmarshal(old.Meta, &meta)
	replyToName := strings.TrimSpace(meta.ReplyToName)
	replyToSelf := selfName != "" && replyToName == selfName
	classifyName := selfName
	if target := strings.TrimSpace(meta.ReplyToID); target != "" {
		replyToSelf = target == selfID
		// 平台提供了明确的回复对象时，正文或同名不能改写目标。
		classifyName = ""
	} else if replyToName != "" && !replyToSelf {
		// 平台提供了明确的他人回复昵称时，禁止正文里顺带提及昵称触发误判。
		classifyName = ""
	}
	hints := event.ClassifyMessage(old.Text, selfID, classifyName, replyToSelf)
	kind := strings.ToLower(strings.TrimSpace(meta.Kind))
	if strings.Contains(kind, "gift") || strings.Contains(kind, "super_chat") ||
		strings.Contains(kind, "guard") || strings.Contains(kind, "paid") {
		hints.Tags = append(hints.Tags, "gift")
		if kind != "gift" {
			hints.Tags = append(hints.Tags, kind)
		}
		if hints.Salience < 0.85 {
			hints.Salience = 0.85
		}
	}
	return event.Event{
		ID: old.ID, DedupeKey: old.ID, Source: "bilibili-live", Channel: event.ChannelLive,
		ThreadID: threadID, ActorID: old.FromID, ActorName: old.FromName, ReplyTo: old.ReplyTo,
		AddresseeID: hints.AddresseeID,
		Kind:        event.KindMessage, Text: old.Text, Scope: event.ScopePublic,
		Salience: hints.Salience, Tags: hints.Tags,
		Payload: append([]byte(nil), old.Meta...), OccurredAt: old.At, ReceivedAt: old.CollectedAt,
	}
}

// Send 通过 NodeTransport 完成 prepare → commit → result。
func (c *Live) Send(ctx context.Context, act action.Action) (action.Receipt, error) {
	if c == nil || c.closed.Load() {
		return action.Receipt{}, &deliveryError{Code: "disabled", Cause: channel.ErrDisabled}
	}
	attempt, permit, err := c.attempt(act)
	if err != nil {
		return action.Receipt{}, err
	}
	session, err := c.transport.Open(ctx, attempt)
	if err != nil {
		return action.Receipt{}, mapNodeError(err)
	}
	defer session.Close()
	verdict, err := session.Post(ctx, permit)
	if err != nil {
		return action.Receipt{}, mapNodeError(err)
	}
	if !verdict.Verified {
		verdict, err = c.transport.Verify(ctx, attempt)
		if err != nil {
			return action.Receipt{}, mapNodeError(err)
		}
	}
	if !verdict.Verified || verdict.Outcome != sender.OutcomeAccepted || verdict.MsgID == "" {
		return action.Receipt{}, &deliveryError{Code: "unconfirmed"}
	}
	return action.Receipt{
		ActionID: act.ID, PlatformMsgID: verdict.MsgID, Verified: true,
		Evidence: verdict.Evidence, ReceivedAt: time.Now().UTC(),
	}, nil
}

// Verify 只读核验崩溃时停留在 sending 的动作。
func (c *Live) Verify(ctx context.Context, act action.Action) (action.Receipt, error) {
	attempt, _, err := c.attempt(act)
	if err != nil {
		return action.Receipt{}, err
	}
	verdict, err := c.transport.Verify(ctx, attempt)
	if err != nil {
		return action.Receipt{}, mapNodeError(err)
	}
	if !verdict.Verified || verdict.MsgID == "" {
		return action.Receipt{ActionID: act.ID, Verified: false, Evidence: "not_found"}, nil
	}
	return action.Receipt{
		ActionID: act.ID, PlatformMsgID: verdict.MsgID, Verified: true,
		Evidence: verdict.Evidence, ReceivedAt: time.Now().UTC(),
	}, nil
}

func (c *Live) attempt(act action.Action) (sender.Attempt, sender.Permit, error) {
	room := strings.TrimPrefix(act.ThreadID, "live:")
	if !digits(room) {
		return sender.Attempt{}, sender.Permit{}, &action.Error{Code: "input", Permanent: true}
	}
	text := strings.TrimSpace(act.Text)
	if text == "" || len([]rune(text)) > 40 {
		return sender.Attempt{}, sender.Permit{}, &action.Error{Code: "input", Permanent: true}
	}
	id := actionAttemptID(act.ID)
	nonce := actionNonce(act.ID)
	attempt := sender.Attempt{
		ID: id, EventID: act.ReplyToEventID, ActorID: c.selfID, RoomID: room,
		Text: text, ReplyMID: digitsOrEmpty(act.AddresseeID), Nonce: nonce,
	}
	if attempt.EventID == "" {
		attempt.EventID = act.ID
	}
	permit := sender.Permit{
		AttemptID: id, RequestID: id, Nonce: nonce,
		ExpiresAt: time.Now().Add(5 * time.Second),
	}
	return attempt, permit, nil
}

func actionAttemptID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) <= 128 && id != "" {
		valid := true
		for _, r := range id {
			if !validActionIDRune(r) {
				valid = false
				break
			}
		}
		if valid {
			return id
		}
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:16])
}

func validActionIDRune(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-'
}

func actionNonce(id string) string {
	sum := sha256.Sum256([]byte("nonce:" + id))
	value := new(big.Int).SetBytes(sum[:18])
	if value.Sign() == 0 {
		return "1"
	}
	return value.String()
}

func digits(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 32 || value[0] == '0' {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func digitsOrEmpty(value string) string {
	if digits(value) {
		return value
	}
	return ""
}

// Health 返回通道健康。
func (c *Live) Health() channel.Health {
	h := c.collector.Health()
	c.mu.RLock()
	defer c.mu.RUnlock()
	return channel.Health{
		OK: h.OK || c.running, Running: c.running, Offline: h.Offline,
		LastEventAt: h.LastEventAt, LastError: c.lastError, Reconnects: h.Reconnects,
	}
}

func (c *Live) setRunning(value bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.running = value
}

func (c *Live) setError(err error) {
	if err == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastError = safeError(err)
}

func safeError(err error) string {
	if err == nil {
		return ""
	}
	var de *deliveryError
	if errors.As(err, &de) {
		return de.Code
	}
	return "channel_error"
}

// Close 标记通道关闭。
func (c *Live) Close() error {
	c.closed.Store(true)
	return nil
}

type deliveryError struct {
	Code  string
	Cause error
}

func (e *deliveryError) Error() string {
	if e.Code == "" {
		return "投递失败"
	}
	return "投递失败（" + e.Code + "）"
}

func (e *deliveryError) Unwrap() error     { return e.Cause }
func (e *deliveryError) ErrorCode() string { return e.Code }

func mapNodeError(err error) error {
	if err == nil {
		return nil
	}
	var se *sender.Error
	if errors.As(err, &se) {
		code := string(se.Kind)
		if code == "" {
			code = "delivery"
		}
		return &deliveryError{Code: code, Cause: err}
	}
	return &deliveryError{Code: "delivery", Cause: err}
}

var _ channel.Channel = (*Live)(nil)
