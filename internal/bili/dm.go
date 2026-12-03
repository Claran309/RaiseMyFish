package bili

// 本文件是私信相关接口：会话列表与发消息。
//
// 边界与 bili 包其余部分一致：只发一次请求、不重试、错误不带 cookie。

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DMSession 是一条「会话 + 最近消息」。
type DMSession struct {
	// TalkerID 是对端 uid。
	TalkerID string
	// MsgKey 是最近一条消息 id（去重键）。
	MsgKey string
	// SenderUID 是最近一条消息的发送者。
	SenderUID string
	// Content 是正文；纯图片会话为「[图片]」。
	Content string
	// Images 是最近一条消息的图片 URL（图片消息时非空）。
	Images []string
	// Timestamp 是平台秒级时间戳。
	Timestamp int64
	// MsgSeqno 是最近一条消息的序列号；平台未返回时为空。
	MsgSeqno string
	// MaxSeqno 是会话内最大序列号；平台未返回时为空。
	MaxSeqno string
	// UnreadCount 是平台返回的会话未读数；nil 表示平台未提供该字段。
	UnreadCount *int
	// AckSeqno 是平台返回的已读确认序列号；空表示平台未提供。
	AckSeqno string
}

// DMSessionPage 是一页会话列表。
type DMSessionPage struct {
	Sessions []DMSession
	HasMore  bool
}

// DMSessionsPage 拉一页会话；size<=0 用 20，最大 100。
// endTS 是微秒级结束时间游标（0 表示从最新开始），用于向更早的会话翻页。
func (c *Client) DMSessionsPage(ctx context.Context, size int, endTS int64) (DMSessionPage, error) {
	if c == nil {
		return DMSessionPage{}, ErrNoCredential
	}
	if size <= 0 || size > 100 {
		size = 20
	}
	params := url.Values{}
	params.Set("session_type", "1")
	params.Set("group_id", "0")
	params.Set("end_point", "[]")
	params.Set("size", strconv.Itoa(size))
	if endTS > 0 {
		params.Set("end_ts", strconv.FormatInt(endTS, 10))
	}
	endpoint := c.vc + "/session_svr/v1/session_svr/get_sessions?" + params.Encode()
	var data struct {
		SessionList []struct {
			TalkerID    json.RawMessage `json:"talker_id"`
			MaxSeqno    json.RawMessage `json:"max_seqno"`
			AckSeqno    json.RawMessage `json:"ack_seqno"`
			UnreadCount *int            `json:"unread_count"`
			LastMsg     struct {
				MsgKey    json.RawMessage `json:"msg_key"`
				MsgSeqno  json.RawMessage `json:"msg_seqno"`
				MsgType   json.RawMessage `json:"msg_type"`
				SenderUID json.RawMessage `json:"sender_uid"`
				Content   string          `json:"content"`
				Timestamp int64           `json:"timestamp"`
			} `json:"last_msg"`
		} `json:"session_list"`
		HasMore json.RawMessage `json:"has_more"`
	}
	if err := c.do(ctx, "dm_sessions", http.MethodGet, endpoint, nil, &data); err != nil {
		return DMSessionPage{}, err
	}
	out := make([]DMSession, 0, len(data.SessionList))
	for _, s := range data.SessionList {
		// 与详情路径共用解包逻辑，详情失败降级时正文才不会带 JSON 包装。
		lastText, lastImages := parseDMMessage(rawJSONID(s.LastMsg.MsgType), s.LastMsg.Content)
		if lastText == "" && len(lastImages) > 0 {
			lastText = "[图片]"
		}
		var unreadCopy *int
		if s.UnreadCount != nil {
			v := *s.UnreadCount
			unreadCopy = &v
		}
		item := DMSession{
			TalkerID:    rawJSONID(s.TalkerID),
			MsgKey:      rawJSONID(s.LastMsg.MsgKey),
			SenderUID:   rawJSONID(s.LastMsg.SenderUID),
			Content:     lastText,
			Images:      lastImages,
			Timestamp:   s.LastMsg.Timestamp,
			MsgSeqno:    rawJSONID(s.LastMsg.MsgSeqno),
			MaxSeqno:    rawJSONID(s.MaxSeqno),
			UnreadCount: unreadCopy,
			AckSeqno:    rawJSONID(s.AckSeqno),
		}
		if item.TalkerID == "" || item.MsgKey == "" || item.Content == "" {
			continue
		}
		out = append(out, item)
	}
	page := DMSessionPage{Sessions: out}
	if len(data.HasMore) > 0 {
		page.HasMore = looseTrue(data.HasMore)
	} else {
		// 旧版响应没有 has_more：按「取满一页」保守认为可能还有更早会话。
		page.HasMore = len(data.SessionList) >= size
	}
	return page, nil
}

// DMSessions 拉会话列表首页；limit<=0 用 20。
func (c *Client) DMSessions(ctx context.Context, limit int) ([]DMSession, error) {
	size := limit
	if size <= 0 || size > 100 {
		size = 20
	}
	page, err := c.DMSessionsPage(ctx, size, 0)
	if err != nil {
		return nil, err
	}
	return page.Sessions, nil
}

// DMMessage 是会话详情里的一条消息。
type DMMessage struct {
	MsgKey    string
	SenderUID string
	Content   string
	// Images 是图片消息里的图片 URL（msg_type=2）；文本消息为空。
	Images    []string
	Timestamp int64
	// Seqno 是会话内消息序列号（msg_seqno）；平台未返回时为空。
	Seqno string
}

// DMMessagePage 是一页会话消息。
type DMMessagePage struct {
	Messages []DMMessage
	// Skipped 保留正文未收录的消息头，供只读复核同账号后续出站。
	Skipped  []DMMessage
	HasMore  bool
	MinSeqno string
	MaxSeqno string
	// Count 是平台返回的原始条数（含被跳过的非文本消息）。
	Count int
}

// DMSessionMessagesPage 拉一页会话消息（get_session_msgs）。
//
// endSeqno 为空时从最新开始；非空时只取比它更早的消息（游标向历史翻页）。
// size<=0 用 50，最大 200。文本取 content 字段，非文本/空正文跳过，
// 但 MinSeqno/MaxSeqno 仍按原始消息计算，避免非文本消息挡住水位。
func (c *Client) DMSessionMessagesPage(ctx context.Context, talkerID string, size int, endSeqno string) (DMMessagePage, error) {
	if c == nil {
		return DMMessagePage{}, ErrNoCredential
	}
	if !isDigits(talkerID) {
		return DMMessagePage{}, errors.New("私信会话 talker_id 必须是纯数字")
	}
	endSeqno = strings.TrimSpace(endSeqno)
	if endSeqno != "" && !isDigits(endSeqno) {
		return DMMessagePage{}, errors.New("私信消息游标必须是纯数字")
	}
	if size <= 0 || size > 200 {
		size = 50
	}
	params := url.Values{}
	params.Set("talker_id", talkerID)
	params.Set("session_type", "1")
	params.Set("size", strconv.Itoa(size))
	if endSeqno != "" {
		// 新路径依然用 end_seqno 读取该序号之前的消息。
		params.Set("end_seqno", endSeqno)
	}
	// B站 2025 私信消息接口迁移：session_svr/get_session_msgs → svr_sync/fetch_session_msgs，
	// 需要 WBI 签名（旧路径返回 HTTP 404）。
	endpoint, err := c.signWBI(ctx, "dm_msgs", c.vc+"/svr_sync/v1/svr_sync/fetch_session_msgs", params)
	if err != nil {
		return DMMessagePage{}, err
	}
	var data struct {
		Messages []struct {
			MsgKey    json.RawMessage `json:"msg_key"`
			MsgSeqno  json.RawMessage `json:"msg_seqno"`
			MsgType   json.RawMessage `json:"msg_type"`
			SenderUID json.RawMessage `json:"sender_uid"`
			Content   string          `json:"content"`
			Timestamp int64           `json:"timestamp"`
		} `json:"messages"`
		HasMore  json.RawMessage `json:"has_more"`
		MinSeqno json.RawMessage `json:"min_seqno"`
		MaxSeqno json.RawMessage `json:"max_seqno"`
	}
	if err := c.do(ctx, "dm_session_msgs", http.MethodGet, endpoint, nil, &data); err != nil {
		return DMMessagePage{}, err
	}
	page := DMMessagePage{Count: len(data.Messages)}
	for _, m := range data.Messages {
		seq := rawJSONID(m.MsgSeqno)
		if seq != "" {
			page.MinSeqno = minDecimalID(page.MinSeqno, seq)
			page.MaxSeqno = maxDecimalID(page.MaxSeqno, seq)
		}
		key, sender := rawJSONID(m.MsgKey), rawJSONID(m.SenderUID)
		text, images := parseDMMessage(rawJSONID(m.MsgType), m.Content)
		message := DMMessage{MsgKey: key, SenderUID: sender, Timestamp: m.Timestamp, Seqno: seq}
		if key == "" || sender == "" || (text == "" && len(images) == 0) {
			page.Skipped = append(page.Skipped, message)
			continue
		}
		message.Content, message.Images = text, images
		page.Messages = append(page.Messages, message)
	}
	// 极值优先按本页实际消息计算：响应里的 min/max 若被平台定义成整会话范围，
	// 直接采用会让游标过早停在新页上。仅在本页没有可用 seqno 时回退到响应字段。
	if page.MinSeqno == "" {
		page.MinSeqno = rawJSONID(data.MinSeqno)
	}
	if page.MaxSeqno == "" {
		page.MaxSeqno = rawJSONID(data.MaxSeqno)
	}
	if len(data.HasMore) > 0 {
		page.HasMore = looseTrue(data.HasMore)
	} else {
		// 旧版响应没有 has_more：按「取满一页」保守认为可能还有更早消息。
		page.HasMore = page.Count >= size
	}
	return page, nil
}

// DMSessionMessages 拉某个会话的最近消息；limit<=0 用 50。
func (c *Client) DMSessionMessages(ctx context.Context, talkerID string, limit int) ([]DMMessage, error) {
	size := limit
	if size <= 0 || size > 200 {
		size = 50
	}
	page, err := c.DMSessionMessagesPage(ctx, talkerID, size, "")
	if err != nil {
		return nil, err
	}
	return page.Messages, nil
}

// parseDMContent 取文本消息正文；平台把正文包在 JSON 字符串里（{"content":"..."}）。
// parseDMMessage 解析一条私信：返回正文与图片 URL。
//
// B站私信 msg_type：1=文本，2=图片（content 是 JSON，含 url/width/height）。
// 其他类型（撤回/卡片/系统）尽量取 content 文本，取不到就跳过。
func parseDMMessage(msgType, raw string) (string, []string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if msgType == "2" {
		return "", parseDMImageURLs(raw)
	}
	return parseDMContent(raw), nil
}

// parseDMImageURLs 从图片消息 content 里取 URL；兼容 url 为字符串或数组两种形态。
func parseDMImageURLs(raw string) []string {
	var obj struct {
		URL   json.RawMessage `json:"url"`
		URLs  json.RawMessage `json:"urls"`
		Image json.RawMessage `json:"image"`
	}
	if err := json.Unmarshal([]byte(raw), &obj); err != nil {
		return nil
	}
	out := make([]string, 0, 2)
	collect := func(value json.RawMessage) {
		if len(value) == 0 {
			return
		}
		var one string
		if err := json.Unmarshal(value, &one); err == nil {
			if u := strings.TrimSpace(one); u != "" {
				out = append(out, u)
			}
			return
		}
		var many []string
		if err := json.Unmarshal(value, &many); err == nil {
			for _, u := range many {
				if u = strings.TrimSpace(u); u != "" {
					out = append(out, u)
				}
			}
		}
	}
	collect(obj.URL)
	collect(obj.URLs)
	collect(obj.Image)
	return out
}

func parseDMContent(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "{") {
		var obj struct {
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(raw), &obj); err == nil {
			return strings.TrimSpace(obj.Content)
		}
	}
	return raw
}

// dmDeviceID 是本进程固定的私信设备号。
//
// 平台要求 msg[dev_id] 且会按设备号做风控；每次请求换一个设备号容易触发
// 校验失败，进程内复用同一值即可（重启换新不影响已发出的消息）。
var dmDeviceID = sync.OnceValue(func() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		// 随机源不可用时用时间戳兜底：这里只要求格式稳定，不承担鉴权。
		return fmt.Sprintf("%032X", time.Now().UnixNano())
	}
	buf[6] = (buf[6] & 0x0f) | 0x40
	buf[8] = (buf[8] & 0x3f) | 0x80
	return strings.ToUpper(fmt.Sprintf("%x-%x-%x-%x-%x", buf[0:4], buf[4:6], buf[6:8], buf[8:10], buf[10:16]))
})

// SendMessage 发一条私信，返回平台 msg_key。
func (c *Client) SendMessage(ctx context.Context, mid, text string) (string, error) {
	if !isDigits(mid) {
		return "", errors.New("mid 必须是纯数字")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", errors.New("私信内容不能为空")
	}
	cred, err := c.resolve(ctx)
	if err != nil {
		return "", wrapResolveError("dm_send", err)
	}
	if err := requireCSRF("dm_send", cred.csrf); err != nil {
		return "", err
	}
	if cred.selfMID == "" || !isDigits(cred.selfMID) {
		return "", errors.New("缺少本账号UID，无法发私信")
	}
	content, err := json.Marshal(map[string]string{"content": text})
	if err != nil {
		return "", errors.New("私信内容编码失败")
	}
	devID := dmDeviceID()
	form := url.Values{}
	form.Set("msg[sender_uid]", cred.selfMID)
	form.Set("msg[receiver_id]", mid)
	form.Set("msg[receiver_type]", strconv.Itoa(receiverTypeUser))
	form.Set("msg[msg_type]", strconv.Itoa(msgTypeText))
	form.Set("msg[msg_status]", "0")
	form.Set("msg[dev_id]", devID)
	form.Set("msg[timestamp]", strconv.FormatInt(time.Now().Unix(), 10))
	form.Set("msg[content]", string(content))
	form.Set("csrf", cred.csrf)
	form.Set("csrf_token", cred.csrf)

	// 2026 web 端 send_msg 走 WBI 签名：查询串里的 w_sender_uid/w_receiver_id/w_dev_id
	// 与 body 的 msg[...] 必须一致；缺签名或设备号会被平台直接拒绝（历史上全量 unknown）。
	params := url.Values{}
	params.Set("w_sender_uid", cred.selfMID)
	params.Set("w_receiver_id", mid)
	params.Set("w_dev_id", devID)
	endpoint, err := c.signWBI(ctx, "dm_send", c.vc+"/web_im/v1/web_im/send_msg", params)
	if err != nil {
		return "", err
	}
	var data struct {
		MsgKey json.RawMessage `json:"msg_key"`
	}
	if err := c.send(ctx, cred, "dm_send", http.MethodPost, endpoint, form, &data); err != nil {
		return "", err
	}
	// code=0 只说明平台明确接受；缺/零/非法 msg_key 是「接受但未验证」，
	// 交给上层按缺稳定回执处理，不能在这里伪造一个回执。
	return stableMsgID(data.MsgKey), nil
}

// stableMsgID 提取可核验的 msg_key：必须是纯数字且非零。
// 缺失、对象、空串、全零都不算稳定回执。
func stableMsgID(raw json.RawMessage) string {
	id := rawJSONID(raw)
	if !isDigits(id) || strings.Trim(id, "0") == "" {
		return ""
	}
	return id
}

// RelationAttribute 查关注关系：6=互关，2=已关注，0=未关注。
func (c *Client) RelationAttribute(ctx context.Context, mid string) (int, error) {
	if c == nil {
		return 0, ErrNoCredential
	}
	if !isDigits(mid) {
		return 0, errors.New("mid 必须是纯数字")
	}
	endpoint := c.api + "/x/relation?fid=" + url.QueryEscape(mid)
	var data struct {
		Attribute int `json:"attribute"`
	}
	if err := c.do(ctx, "relation_query", http.MethodGet, endpoint, nil, &data); err != nil {
		return 0, err
	}
	return data.Attribute, nil
}

// rawJSONID 兼容 "123"/123 两种形态。
func rawJSONID(raw json.RawMessage) string {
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

// looseTrue 兼容 has_more 的 0/1、true/false 与字符串形态。
func looseTrue(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s == "1" || s == "true" || s == `"1"` || s == `"true"`
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// compareDecimalID 比较两个非负十进制串；空串按 0 处理。
func compareDecimalID(a, b string) int {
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

func minDecimalID(a, b string) string {
	if a == "" || b == "" {
		return firstNonEmpty(a, b)
	}
	if compareDecimalID(a, b) <= 0 {
		return a
	}
	return b
}

func maxDecimalID(a, b string) string {
	if a == "" || b == "" {
		return firstNonEmpty(a, b)
	}
	if compareDecimalID(a, b) >= 0 {
		return a
	}
	return b
}
