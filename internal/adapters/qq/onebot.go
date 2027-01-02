// Package qq 实现 OneBot 11 HTTP 发送与 webhook 入站的最小 QQ 通道。
package qq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

// Options 是 OneBot 通道配置。
type Options struct {
	Endpoint    string
	TokenEnv    string
	WebhookAddr string
	SelfID      string
	SelfName    string
	// AllowThread 非空时，先核验本机账号和线程，再访问引用、转发或投递。
	AllowThread func(string) bool
	Timeout     time.Duration
}

// Channel 实现 OneBot 11 通道。
type Channel struct {
	endpoint    string
	token       string
	addr        string
	selfID      string
	selfName    string
	allowThread func(string) bool
	client      *http.Client
	server      *http.Server
	mu          sync.RWMutex
	running     bool
	lastErr     string
	closed      bool
}

// New 构造 OneBot 通道。
func New(opts Options) (*Channel, error) {
	endpoint := strings.TrimRight(strings.TrimSpace(opts.Endpoint), "/")
	if endpoint == "" {
		return nil, errors.New("OneBot endpoint 不能为空")
	}
	selfID := strings.TrimSpace(opts.SelfID)
	if selfID == "" {
		return nil, errors.New("OneBot self_id 不能为空")
	}
	addr := strings.TrimSpace(opts.WebhookAddr)
	if addr == "" {
		addr = "127.0.0.1:8088"
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 10 * time.Second
	}
	token := ""
	if env := strings.TrimSpace(opts.TokenEnv); env != "" {
		token = strings.TrimSpace(os.Getenv(env))
	}
	return &Channel{
		endpoint: endpoint, token: token, addr: addr, selfID: selfID, selfName: strings.TrimSpace(opts.SelfName),
		allowThread: opts.AllowThread, client: &http.Client{Timeout: opts.Timeout},
	}, nil
}

// Name 返回通道名。
func (c *Channel) Name() event.Channel { return event.ChannelQQ }

// Start 启动 OneBot webhook 入站。
func (c *Channel) Start(ctx context.Context, sink event.Ingestor) error {
	if c.isClosed() {
		return channel.ErrDisabled
	}
	if sink == nil {
		return errors.New("QQ sink 不能为空")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/onebot/event", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !c.authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var p oneBotEvent
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
		decoder.UseNumber()
		if err := decoder.Decode(&p); err != nil || decoder.Decode(new(any)) != io.EOF {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		next, keep, err := c.mapIncoming(r.Context(), p)
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if keep {
			if err := c.resolveReply(r.Context(), sink, &next); err != nil {
				http.Error(w, "lookup failed", http.StatusServiceUnavailable)
				return
			}
			if _, err := sink.Ingest(r.Context(), next); err != nil {
				http.Error(w, "ingest failed", http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	})
	listener, err := net.Listen("tcp", c.addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	c.mu.Lock()
	if c.closed || c.server != nil {
		c.mu.Unlock()
		_ = listener.Close()
		return errors.New("QQ 通道已关闭或正在运行")
	}
	c.server, c.running = srv, true
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.server, c.running = nil, false
		c.mu.Unlock()
	}()
	errCh := make(chan error, 1)
	go func() { errCh <- srv.Serve(listener) }()
	select {
	case <-ctx.Done():
		err = shutdownWebhook(context.WithoutCancel(ctx), srv)
		if serveErr := <-errCh; !errors.Is(serveErr, http.ErrServerClosed) {
			return errors.Join(err, serveErr)
		}
	case err = <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
	}
	return err
}

func shutdownWebhook(parent context.Context, srv *http.Server) error {
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		return errors.Join(err, srv.Close())
	}
	return nil
}

func (c *Channel) authorized(r *http.Request) bool {
	if c.token == "" {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			host = r.RemoteAddr
		}
		ip := net.ParseIP(host)
		return ip != nil && ip.IsLoopback()
	}
	provided := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(provided), "bearer ") {
		provided = strings.TrimSpace(provided[7:])
	}
	if provided == "" {
		provided = strings.TrimSpace(r.URL.Query().Get("access_token"))
	}
	return provided == c.token
}

type oneBotEvent struct {
	NoticeType  string          `json:"notice_type"`
	SubType     string          `json:"sub_type"`
	OperatorID  any             `json:"operator_id"`
	TargetID    any             `json:"target_id"`
	Duration    json.RawMessage `json:"duration"`
	PostType    string          `json:"post_type"`
	MessageType string          `json:"message_type"`
	SelfID      any             `json:"self_id"`
	UserID      any             `json:"user_id"`
	GroupID     any             `json:"group_id"`
	MessageID   any             `json:"message_id"`
	Message     json.RawMessage `json:"message"`
	RawMessage  string          `json:"raw_message"`
	Time        int64           `json:"time"`
	Sender      struct {
		Nickname string `json:"nickname"`
		Card     string `json:"card"`
	} `json:"sender"`
}

func (c *Channel) mapEvent(p oneBotEvent) (event.Event, bool, error) {
	return c.mapIncoming(context.Background(), p)
}

func (c *Channel) mapIncoming(ctx context.Context, p oneBotEvent) (event.Event, bool, error) {
	if p.PostType == "notice" {
		return c.mapNotice(p)
	}
	if p.PostType != "message" {
		return event.Event{}, false, nil
	}
	self := idString(p.SelfID)
	if self == "" && c.allowThread == nil {
		self = c.selfID
	}
	if self != c.selfID {
		return event.Event{}, false, nil
	}
	userID := idString(p.UserID)
	if userID == self {
		return event.Event{}, false, nil
	}
	messageID := idString(p.MessageID)
	if userID == "" || messageID == "" {
		return event.Event{}, false, errors.New("QQ 事件缺少 user_id/message_id")
	}
	if messageID == "0" {
		return event.Event{}, false, nil
	}
	text := strings.TrimSpace(p.messageText())
	if text == "" || !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
		return event.Event{}, false, errors.New("QQ 消息正文无效")
	}
	scope := event.ScopeRoom
	groupID := idString(p.GroupID)
	if p.MessageType == "group" && (groupID == "" || strings.Contains(groupID, ":")) || strings.ContainsAny(self+userID, ":") {
		return event.Event{}, false, errors.New("QQ 线程标识无效")
	}
	threadID := "qq:group:" + groupID
	metadata := map[string]any{"message_type": "group", "group_id": idString(p.GroupID)}
	if p.MessageType == "private" {
		scope = event.ScopeUserPrivate
		threadID = "qq:" + self + ":private:" + userID
		metadata = map[string]any{"message_type": "private", "user_id": userID}
	}
	if p.MessageType != "private" && p.MessageType != "group" {
		return event.Event{}, false, nil
	}
	if c.allowThread != nil {
		if p.MessageType == "private" && p.GroupID != nil && groupID != "0" || !c.allowThread(threadID) {
			return event.Event{}, false, nil
		}
	}
	atTargets := event.ParseQQAtTargets(text)
	atSelf := false
	atOtherOnly := false
	for _, target := range atTargets {
		if target == self {
			atSelf = true
			break
		}
		if !strings.EqualFold(target, "all") {
			atOtherOnly = true
		}
	}
	direct := p.MessageType == "private" || atSelf
	if atSelf && p.MessageType == "group" {
		metadata["at_self"] = true
	}
	classifyName := c.selfName
	if atOtherOnly && !atSelf {
		classifyName = ""
	}
	// 群聊和私聊都用独立键，旧无类型键仅在同会话查证后复用。
	prefix := "qq:" + self + ":" + p.MessageType + ":"
	reply, urls := cqReferences(text, self)
	if reply != "" {
		reply = prefix + strings.TrimPrefix(reply, "qq:"+self+":")
	}
	// 仅由外层正文与平台点名决定指向，分享摘要不参与分类。
	hints := event.ClassifyMessage(decodeText(cleanCQ(text, self)), self, classifyName, direct)
	text, urls = c.richText(ctx, text, urls)
	if utf8.RuneCountInString(text) > 4000 {
		return event.Event{}, false, errors.New("QQ 消息正文超限")
	}
	if len(urls) > 0 {
		metadata["images"] = urls
	}

	if direct {
		hints.AddresseeID = self
	}
	at := time.Now().UTC()
	if p.Time > 0 {
		at = time.Unix(p.Time, 0).UTC()
	}
	payload, _ := json.Marshal(metadata)
	name := strings.TrimSpace(p.Sender.Card)
	if name == "" {
		name = strings.TrimSpace(p.Sender.Nickname)
	}
	return event.Event{
		ID: prefix + messageID, DedupeKey: prefix + messageID,
		Source: "onebot", Channel: event.ChannelQQ, ThreadID: threadID,
		ReplyTo: reply, ActorID: userID, ActorName: name, Kind: event.KindMessage, Text: text,
		AddresseeID: hints.AddresseeID, Scope: scope, Salience: hints.Salience, Tags: hints.Tags,
		Payload: payload, OccurredAt: at, ReceivedAt: time.Now().UTC(),
	}, true, nil
}

var cqCode = regexp.MustCompile(`\[CQ:([a-zA-Z0-9_-]+)(?:,[^\]]*)?\]`)

func cleanCQ(text, self string) string {
	return cqCode.ReplaceAllStringFunc(text, func(code string) string {
		kind, _, _ := strings.Cut(code[4:len(code)-1], ",")
		switch kind {
		case "at":
			for _, id := range event.ParseQQAtTargets(code) {
				if id == self {
					return "【@我】"
				}
				if id == "all" {
					return "【@全体成员】"
				}
			}
			return "【@他人】"
		case "image":
			return "【图片】"
		case "forward":
			return "【合并转发】"
		case "reply":
			return "【引用回复】"
		case "face":
			return "【表情】"
		default:
			return "【非文本消息】"
		}
	})
}

func idString(value any) string {
	switch v := value.(type) {
	case string:
		return strings.TrimSpace(v)
	case json.Number:
		return v.String()
	case int, int64, uint64:
		return fmt.Sprint(v)
	case float64:
		return strconv.FormatInt(int64(v), 10)
	default:
		return ""
	}
}

// Send 通过 OneBot HTTP API 发送消息。
func (c *Channel) Send(ctx context.Context, act action.Action) (action.Receipt, error) {
	if c == nil || c.isClosed() {
		return action.Receipt{}, &deliveryError{Code: "disabled", Cause: channel.ErrDisabled}
	}
	if c.allowThread != nil && !c.allowThread(act.ThreadID) {
		return action.Receipt{}, &deliveryError{Code: "input"}
	}
	kind, target := qqTarget(act)
	if target == "" {
		return action.Receipt{}, &deliveryError{Code: "input"}
	}
	text := stripFences(sanitizeCQ(act.Text))
	if strings.TrimSpace(text) == "" {
		return action.Receipt{}, &deliveryError{Code: "input"}
	}
	body := map[string]any{"message": text, "auto_escape": true}
	if ref := act.ReplyToEventID; ref != "" && !localPoke(ref, c.selfID, act.ThreadID) {
		// 兼容旧键和平台消息号，拒绝跨账号或跨类型引用。
		id := platformID(ref, c.selfID, kind == "private")
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n == 0 || strconv.FormatInt(n, 10) != id {
			return action.Receipt{}, &deliveryError{Code: "input"}
		}
		body["message"] = []map[string]any{
			{"type": "reply", "data": map[string]string{"id": id}},
			{"type": "text", "data": map[string]string{"text": text}},
		}
		delete(body, "auto_escape")
	}
	endpoint := c.endpoint + "/send_private_msg"
	if kind == "group" {
		endpoint = c.endpoint + "/send_group_msg"
		body["group_id"] = target
	} else {
		body["user_id"] = target
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(string(raw)))
	if err != nil {
		return action.Receipt{}, &deliveryError{Code: "input", Cause: err}
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return action.Receipt{}, &deliveryError{Code: "network", Cause: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == http.StatusTooManyRequests {
			return action.Receipt{}, &deliveryError{Code: "rate_limit"}
		}
		return action.Receipt{}, &deliveryError{Code: "platform"}
	}
	var out struct {
		Status  string `json:"status"`
		Retcode int    `json:"retcode"`
		Data    struct {
			MessageID json.Number `json:"message_id"`
		} `json:"data"`
	}
	const maxAckBytes = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAckBytes+1))
	if err != nil || len(data) > maxAckBytes || json.Unmarshal(data, &out) != nil ||
		out.Retcode != 0 || (out.Status != "" && out.Status != "ok") {
		return action.Receipt{}, &deliveryError{Code: "unconfirmed"}
	}
	msgID := out.Data.MessageID.String()
	id, err := out.Data.MessageID.Int64()
	if err != nil || id == 0 {
		return action.Receipt{}, &deliveryError{Code: "unconfirmed"}
	}
	return action.Receipt{
		ActionID: act.ID, PlatformMsgID: msgID, Verified: true,
		Evidence: "platform_ack", ReceivedAt: time.Now().UTC(),
	}, nil
}

func qqTarget(act action.Action) (string, string) {
	parts := strings.Split(act.ThreadID, ":")
	if len(parts) == 3 && parts[0] == "qq" && parts[1] == "group" {
		return "group", parts[2]
	}
	if len(parts) == 4 && parts[0] == "qq" && (parts[2] == "group" || parts[2] == "private") {
		return parts[2], parts[3]
	}
	if strings.Contains(act.ThreadID, ":group:") {
		return "", ""
	}
	var metadata struct {
		MessageType string `json:"message_type"`
		GroupID     string `json:"group_id"`
		UserID      string `json:"user_id"`
	}
	_ = json.Unmarshal(act.Metadata, &metadata)
	if metadata.MessageType == "group" && metadata.GroupID != "" {
		return "group", metadata.GroupID
	}
	if metadata.MessageType == "private" && metadata.UserID != "" {
		return "private", metadata.UserID
	}
	if act.AddresseeID != "" {
		return "private", act.AddresseeID
	}
	return "", ""
}

// Verify OneBot HTTP 无安全只读回读。
func (c *Channel) Verify(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{Verified: false, Evidence: "not_supported"}, nil
}

// Health 返回健康。
func (c *Channel) Health() channel.Health {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return channel.Health{OK: c.running, Running: c.running, LastError: c.lastErr}
}

func (c *Channel) isClosed() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.closed
}

// Close 永久关闭通道。等待 HTTP 请求结束时不能持有状态锁。
func (c *Channel) Close() error {
	c.mu.Lock()
	c.closed = true
	srv := c.server
	c.mu.Unlock()
	if srv != nil {
		return shutdownWebhook(context.Background(), srv)
	}
	return nil
}

type deliveryError struct {
	Code  string
	Cause error
}

func (e *deliveryError) ErrKind() string {
	switch e.Code {
	case "disabled":
		return "dead"
	case "429":
		return "rate_limit"
	default:
		return e.Code
	}
}

func (e *deliveryError) Error() string     { return fmt.Sprintf("QQ 投递失败（%s）", e.Code) }
func (e *deliveryError) Unwrap() error     { return e.Cause }
func (e *deliveryError) ErrorCode() string { return e.Code }

var _ channel.Channel = (*Channel)(nil)
