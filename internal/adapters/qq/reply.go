package qq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
)

// 数组的 text 段不能伪造 CQ 指令，只将平台结构化字段映射成 CQ。
func (p oneBotEvent) messageText() string {
	if len(p.Message) == 0 {
		return p.RawMessage
	}
	var raw string
	if json.Unmarshal(p.Message, &raw) == nil && raw != "" {
		return raw
	}
	var parts []struct {
		Type string
		Data struct {
			Text, URL string
			Data      json.RawMessage
			ID, QQ    any
		}
	}
	decoder := json.NewDecoder(bytes.NewReader(p.Message))
	decoder.UseNumber()
	if decoder.Decode(&parts) != nil || len(parts) == 0 {
		if isArray(p.Message) {
			// 结构段损坏时不能把原文回退成可授权的 CQ 指令。
			return strings.ReplaceAll(p.RawMessage, "[", "&#91;")
		}
		return p.RawMessage
	}
	var b strings.Builder
	escape := strings.NewReplacer("&", "&amp;", "[", "&#91;", "]", "&#93;", ",", "&#44;")
	for _, part := range parts {
		switch part.Type {
		case "text":
			b.WriteString(strings.ReplaceAll(part.Data.Text, "[", "&#91;"))
		case "reply":
			b.WriteString("[CQ:reply,id=" + escape.Replace(rawReplyID(part.Data.ID)) + "]")
		case "at":
			b.WriteString("[CQ:at,qq=" + escape.Replace(idString(part.Data.QQ)) + "]")
		case "image":
			b.WriteString("[CQ:image,url=" + escape.Replace(imageURL(part.Data.URL)) + "]")
		case "forward":
			b.WriteString("[CQ:forward,id=" + escape.Replace(rawReplyID(part.Data.ID)) + "]")
		case "json":
			raw := string(part.Data.Data)
			var value string
			if json.Unmarshal(part.Data.Data, &value) == nil {
				raw = value
			}
			b.WriteString("[CQ:json,data=" + escape.Replace(raw) + "]")
		case "face":
			b.WriteString("[CQ:" + part.Type + "]")
		default:
			b.WriteString("【非文本消息】")
		}
	}
	return b.String()
}

func imageURL(raw string) string {
	u, err := url.Parse(raw)
	if err == nil && strings.EqualFold(u.Hostname(), "multimedia.nt.qq.com.cn") {
		return strings.ReplaceAll(raw, "&amp;", "&")
	}
	return raw
}

func rawReplyID(id any) string {
	if s, ok := id.(string); ok {
		return s
	}
	return idString(id)
}

func cqReferences(text, self string) (string, []string) {
	var reply string
	var images []string
	for _, code := range cqCode.FindAllString(text, -1) {
		kind, args, _ := strings.Cut(code[4:len(code)-1], ",")
		for _, part := range strings.Split(args, ",") {
			key, value, _ := strings.Cut(part, "=")
			if kind == "reply" && key == "id" && reply == "" {
				if n, err := strconv.ParseInt(value, 10, 64); err == nil && n != 0 && strconv.FormatInt(n, 10) == value {
					reply = "qq:" + self + ":" + value
				}
				break
			}
			if kind == "image" && key == "url" {
				images = append(images, cqUnescape.Replace(value))
				break
			}
		}
	}
	return reply, reasoner.FilterImageURLs(images)
}

type replyLookup interface {
	LookupQQReply(context.Context, event.Event) (event.Event, error)
}

// 探测旧键时只改副本。即使存储返回同号消息，也须证明是同一会话。
func localMessage(ctx context.Context, reader replyLookup, e event.Event, id string) (event.Event, error) {
	e.ReplyTo = id
	orig, err := reader.LookupQQReply(ctx, e)
	if err != nil {
		return event.Event{}, err
	}
	if orig.ID != id || orig.ThreadID != e.ThreadID || orig.Scope != e.Scope || orig.Channel != e.Channel || orig.Kind != event.KindMessage || e.Private() && orig.ActorID != e.ActorID {
		return event.Event{}, event.ErrNotFound
	}
	return orig, nil
}

func (c *Channel) resolveReply(parent context.Context, sink event.Ingestor, e *event.Event) error {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	reader, ok := sink.(replyLookup)
	legacy := func(id string) string { return "qq:" + c.selfID + ":" + platformID(id, c.selfID, e.Private()) }
	if ok {
		old, err := localMessage(ctx, reader, *e, legacy(e.ID))
		if err == nil {
			e.ID, e.DedupeKey = old.ID, old.ID
		} else if !errors.Is(err, event.ErrNotFound) {
			return err
		}
	}
	if e.ReplyTo == "" || e.ReplyTo == e.ID || legacy(e.ReplyTo) == e.ID {
		return nil
	}
	var orig event.Event
	err := event.ErrNotFound
	if ok {
		orig, err = localMessage(ctx, reader, *e, e.ReplyTo)
		if errors.Is(err, event.ErrNotFound) {
			orig, err = localMessage(ctx, reader, *e, legacy(e.ReplyTo))
			if err == nil {
				e.ReplyTo = orig.ID
			}
		}
	}
	var images []string
	switch {
	case err == nil:
		var m struct{ Images []string }
		if json.Unmarshal(orig.Payload, &m) == nil {
			images = reasoner.FilterImageURLs(m.Images)
		}
	case errors.Is(err, event.ErrNotFound):
		orig, images = c.getReply(ctx, *e)
	default:
		return err
	}
	if orig.ActorID == "" {
		return nil
	}
	var meta map[string]any
	if json.Unmarshal(e.Payload, &meta) != nil || meta == nil {
		return nil
	}
	meta["reply_to_id"] = orig.ActorID
	meta["reply_to_name"] = quoteSummary(orig.ActorName, 24)
	if orig.ActorID == c.selfID {
		meta["reply_to_name"] = "魔鱼自己"
		hints := event.ClassifyMessage(e.Text, c.selfID, c.selfName, true)
		e.AddresseeID, e.Salience, e.Tags = c.selfID, hints.Salience, hints.Tags
	}
	meta["reply_summary"] = quoteSummary(orig.Text, 100)
	if len(images) > 0 {
		meta["reply_images"] = images
	}
	if data, err := json.Marshal(meta); err == nil {
		e.Payload = data
	}
	return nil
}

var quotePrivate = regexp.MustCompile(`(?i)https?://\S+|[0-9]{5,}|[\w.+-]+@[\w.-]+`)

func quoteSummary(raw string, limit int) string {
	text := strings.Join(strings.Fields(cleanCQ(raw, "")), " ")
	if len(person.CandidateHashes(text)) > 0 || strings.HasPrefix(text, "/bind") || strings.HasPrefix(text, "/verify") || strings.HasPrefix(text, "/confirm") {
		return "【已隐藏】"
	}
	text = quotePrivate.ReplaceAllString(cognition.RedactGrowthSecrets(text), "【已隐藏】")
	r := []rune(text)
	return string(r[:min(limit, len(r))])
}

// get_msg 仅接受能证明同群或同一私聊的响应。网络和协议异常均保留占位符。
func (c *Channel) getReply(ctx context.Context, e event.Event) (event.Event, []string) {
	empty := event.Event{}
	id := platformID(e.ReplyTo, c.selfID, e.Private())
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil || n == 0 {
		return empty, nil
	}
	body, err := json.Marshal(map[string]int64{"message_id": n})
	if err != nil {
		return empty, nil
	}
	data := c.readAPI(ctx, "/get_msg", body)
	if data == nil {
		return empty, nil
	}
	var out struct {
		Status  string
		Retcode int
		Data    struct {
			oneBotEvent
			Sender struct {
				ID             any `json:"user_id"`
				Nickname, Card string
			} `json:"sender"`
			Target any `json:"target_id"`
		}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if dec.Decode(&out) != nil || out.Retcode != 0 || out.Status != "" && out.Status != "ok" {
		return empty, nil
	}
	d := out.Data
	if idString(d.MessageID) != id || d.SelfID != nil && idString(d.SelfID) != c.selfID {
		return empty, nil
	}
	actor := idString(d.Sender.ID)
	if actor == "" {
		actor = idString(d.UserID)
	}
	if e.Private() {
		samePeer := actor == e.ActorID || actor == c.selfID && idString(d.Target) == e.ActorID
		if d.MessageType != "private" || (d.GroupID != nil && idString(d.GroupID) != "0") || !samePeer {
			return empty, nil
		}
	} else if d.MessageType != "group" || "qq:group:"+idString(d.GroupID) != e.ThreadID {
		return empty, nil
	}
	text := d.messageText()
	if len(text) > 32<<10 || strings.ContainsRune(text, 0) {
		return empty, nil
	}
	_, images := cqReferences(text, c.selfID)
	name := strings.TrimSpace(d.Sender.Card)
	if name == "" {
		name = d.Sender.Nickname
	}
	return event.Event{ActorID: actor, ActorName: name, Text: decodeText(cleanCQ(text, c.selfID))}, images
}

// 引用和合并转发共用只读请求边界，凭据只发往配置的基址。
func (c *Channel) readAPI(ctx context.Context, path string, body []byte) []byte {
	base, err := url.Parse(c.endpoint)
	if c.client == nil || err != nil || base.Hostname() == "" || base.User != nil || base.RawQuery != "" || base.ForceQuery || strings.Contains(c.endpoint, "#") || base.Scheme != "http" && base.Scheme != "https" {
		return nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return nil
	}
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	client := *c.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	const limit = 256 << 10
	if resp.StatusCode != http.StatusOK {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(data) > limit || !json.Valid(data) {
		return nil
	}

	return data
}
