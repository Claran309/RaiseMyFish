package qq

import (
	"bytes"
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"RaiseMyFish/internal/core/reasoner"
)

var (
	shareURL     = regexp.MustCompile(`(?i)https?://\S+`)
	malformedCQ  = regexp.MustCompile(`(?i)\[\s*(?:CQ\s*:\s*[\w-]+\s*(?:,[^\]\r\n]*)?|face\s*:\s*\d+\s*)\]`)
	qqHost       = regexp.MustCompile(`(?i)https?://multimedia\.nt\.qq\.com\.cn(?::\d+)?[/?][^\s<>"\[\]]*`)
	forwardID    = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)
	cqUnescape   = strings.NewReplacer("&#91;", "[", "&#93;", "]", "&#44;", ",", "&amp;", "&")
	textUnescape = strings.NewReplacer("&#91;", "[", "&#93;", "]", "&#44;", ",", "&amp;#", "&#")
)

func sanitizeCQ(s string) string {
	return malformedCQ.ReplaceAllStringFunc(s, func(code string) string {
		if cqCode.MatchString(code) && !strings.ContainsAny(code, " \t") {
			return code
		}
		return ""
	})
}

func platformID(ref, self string, private bool) string {
	id := strings.TrimPrefix(ref, "qq:"+self+":")
	if id == ref {
		return id
	}
	if private {
		return strings.TrimPrefix(id, "private:")
	}
	return strings.TrimPrefix(id, "group:")
}

func isArray(raw json.RawMessage) bool { return bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) }

func decodeText(s string) string {
	s = textUnescape.Replace(s)
	return qqHost.ReplaceAllStringFunc(s, func(u string) string { return strings.ReplaceAll(u, "&amp;", "&") })
}

func brief(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, s)
	r := []rune(strings.TrimSpace(s))
	return string(r[:min(len(r), n)])
}

// 只读取白名单字段，固定遍历顺序，卡片中的链接不触发请求。
func cardSummary(raw string) string {
	var obj map[string]any
	if len(raw) > 128<<10 || json.Unmarshal([]byte(raw), &obj) != nil {
		return "【分享卡片】"
	}
	var parts []string
	var visit func(any, int)
	visit = func(v any, depth int) {
		if depth > 6 || len(parts) >= 10 {
			return
		}
		switch x := v.(type) {
		case map[string]any:
			var keys []string
			for k, val := range x {
				switch strings.ToLower(k) {
				case "prompt", "title", "desc", "description", "qqdocurl", "jumpurl", "url", "summary":
					if s, ok := val.(string); ok && s != "" {
						keys = append(keys, k)
					}
				default:
					switch val.(type) {
					case map[string]any, []any:
						keys = append(keys, k)
					}
				}
			}
			slices.Sort(keys)
			for _, k := range keys {
				if s, ok := x[k].(string); ok {
					if s = brief(s, 512); s != "" && !slices.Contains(parts, s) {
						parts = append(parts, s)
					}
				} else {
					visit(x[k], depth+1)
				}
				if len(parts) >= 10 {
					return
				}
			}
		case []any:
			for _, item := range x[:min(len(x), 12)] {
				visit(item, depth+1)
			}
		}
	}
	visit(obj, 0)
	return "【分享卡片】" + brief(strings.Join(parts, " "), 1500)
}

type expansion struct {
	ctx          context.Context
	c            *Channel
	images       []string
	nodes, calls int
	seen         map[string]bool
}

func (c *Channel) richText(parent context.Context, text string, images []string) (string, []string) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	x := expansion{ctx: ctx, c: c, images: images, seen: make(map[string]bool)}
	s := x.render(text, 0)
	return s, reasoner.FilterImageURLs(x.images)
}

// 静默判断会再读正文。引用中的称呼加引号，避免被当成当前发言人的呼叫。
func (x *expansion) quoted(s string) string {
	name := strings.TrimSpace(x.c.selfName)
	quote := func(part string) string {
		part = strings.ReplaceAll(part, "[CQ:at,", "［CQ:at,")
		if name != "" {
			part = strings.ReplaceAll(part, name, "「"+name+"」")
		}
		return part
	}
	// 链接必须原样传给后续解析器。
	var b strings.Builder
	pos := 0
	for _, loc := range shareURL.FindAllStringIndex(s, -1) {
		b.WriteString(quote(s[pos:loc[0]]))
		b.WriteString(s[loc[0]:loc[1]])
		pos = loc[1]
	}
	b.WriteString(quote(s[pos:]))
	return b.String()
}

// 仅解析原始段，嵌套正文不能伪造外层的引用或点名。
func (x *expansion) render(text string, depth int) string {
	var b strings.Builder
	pos := 0
	for _, loc := range cqCode.FindAllStringIndex(text, -1) {
		b.WriteString(decodeText(text[pos:loc[0]]))
		code := text[loc[0]:loc[1]]
		pos = loc[1]
		kind, args, _ := strings.Cut(code[4:len(code)-1], ",")
		switch kind {
		case "json":
			v := cardSummary(parameter(args, "data"))
			if depth == 0 {
				v = x.quoted(v)
			}
			b.WriteString(v)
		case "forward":
			v := x.forward(parameter(args, "id"), depth)
			if depth == 0 {
				v = x.quoted(v)
			}
			b.WriteString(v)
		default:
			b.WriteString(cleanCQ(code, x.c.selfID))
		}
		if b.Len() > 16000 {
			pos = len(text)
			break
		}
	}
	b.WriteString(decodeText(text[pos:]))
	s := b.String()
	if depth == 0 && (x.calls > 0 || strings.Contains(text, "[CQ:json,")) && utf8.RuneCountInString(s) > 3000 {
		return string([]rune(s)[:3000])
	}
	return s
}

func parameter(args, key string) string {
	for _, part := range strings.Split(args, ",") {
		if v, ok := strings.CutPrefix(part, key+"="); ok {
			return cqUnescape.Replace(v)
		}
	}
	return ""
}

type forwardNode struct {
	Sender           struct{ Nickname, Card string }
	Nickname         string
	Content, Message json.RawMessage
}

func forwardNodes(data []byte) []forwardNode {
	if !isArray(data) {
		var env struct {
			Status  string
			Retcode int
			Data    json.RawMessage
		}
		if json.Unmarshal(data, &env) != nil || env.Retcode != 0 || env.Status != "" && env.Status != "ok" {
			return nil
		}
		data = env.Data
	}
	if isArray(data) {
		var nodes []forwardNode
		if json.Unmarshal(data, &nodes) == nil {
			return nodes
		}
	} else {
		var obj struct{ Messages []forwardNode }
		if json.Unmarshal(data, &obj) == nil {
			return obj.Messages
		}
	}
	return nil
}

func (x *expansion) forward(id string, depth int) string {
	const fallback = "【合并转发消息】"
	if depth >= 2 || x.nodes >= 12 || x.calls >= 12 || x.ctx.Err() != nil || !forwardID.MatchString(id) || x.seen[id] {
		return fallback
	}
	x.seen[id] = true
	x.calls++
	body, _ := json.Marshal(map[string]string{"id": id})
	nodes := forwardNodes(x.c.readAPI(x.ctx, "/get_forward_msg", body))
	var lines []string
	for _, node := range nodes {
		if x.nodes >= 12 {
			break
		}
		x.nodes++
		msg := node.Message
		if len(msg) == 0 || string(msg) == "null" || string(msg) == `""` {
			msg = node.Content
		}
		raw := (oneBotEvent{Message: msg}).messageText()
		if strings.TrimSpace(raw) == "" {
			continue
		}
		_, images := cqReferences(raw, x.c.selfID)
		x.images = append(x.images, images...)
		name := "匿名"
		for _, v := range []string{node.Sender.Card, node.Sender.Nickname, node.Nickname} {
			if s := brief(v, 32); s != "" {
				name = s
				break
			}
		}
		lines = append(lines, brief(name+"："+x.render(raw, depth+1), 512))
	}
	if len(lines) == 0 {
		return fallback
	}
	return fallback + "\n" + strings.Join(lines, "\n")
}
