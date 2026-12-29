package dm

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
)

func safeImages(raw []string) []string {
	var out []string
	for _, v := range raw {
		v = strings.TrimSpace(v)
		if len(v) > 2048 || strings.ContainsAny(v, " \\") {
			continue
		}
		u, err := url.Parse(v)
		if err != nil || u.Hostname() == "" || u.User != nil || u.Scheme != "https" && u.Scheme != "http" {
			continue
		}
		out = append(out, v)
		if len(out) == 4 {
			break
		}
	}
	return out
}

func historyMedia(typ string) bool {
	switch typ {
	case "", "1", "2", "6", "7", "10", "11", "12", "13", "14":
		return false
	default:
		return true
	}
}

func describeMedia(typ, raw string) (string, []string) {
	raw = strings.TrimSpace(raw)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal([]byte(raw), &fields)
	get := func(keys ...string) string {
		for _, k := range keys {
			var v string
			if json.Unmarshal(fields[k], &v) == nil {
				v = strings.TrimSpace(v)
				if v != "" && !strings.HasPrefix(v, "{") && !strings.HasPrefix(v, "[\"") && !strings.HasPrefix(v, "[{") {
					return v
				}
			}
		}
		return ""
	}
	var images []string
	for _, key := range []string{"url", "urls", "image", "cover", "pic", "img_url", "thumb"} {
		var single string
		var many []string
		if json.Unmarshal(fields[key], &single) == nil {
			images = append(images, single)
		} else if json.Unmarshal(fields[key], &many) == nil {
			images = append(images, many...)
		}
	}
	images = safeImages(images)
	label := "[富媒体消息]"
	switch typ {
	case "", "1":
		if strings.HasPrefix(raw, "{") || strings.HasPrefix(raw, "[{") {
			return get("content", "text"), nil
		}
		return raw, nil
	case "2":
		return "[图片]", images
	case "5":
		return "[消息已撤回]", nil
	case "6", "14":
		label = "[表情]"
	case "7":
		label = "[视频分享]"
	case "10", "11", "12", "13":
		label = "[动态分享]"
	case "18", "19", "20", "21", "22", "23", "24", "25", "27", "50":
		return "[系统提示]", nil
	}
	detail := get("title", "name", "text", "content", "desc", "description")
	if detail != "" {
		label += " " + detail
	}
	return label, images
}

type mediaKey struct{}
type mediaBatch map[[2]string]mediaInfo
type mediaInfo struct {
	typ    string
	images []string
}

// DecodeMedia 在共享客户端过滤无 content 字段的卡片前提取可读摘要。
// 附加信息按本轮发送者和消息键隔离，不把原始卡片写入事件。
func DecodeMedia(ctx context.Context, body []byte) []byte {
	batch, ok := ctx.Value(mediaKey{}).(mediaBatch)
	if !ok {
		return body
	}
	type object map[string]any
	var env object
	dec := json.NewDecoder(strings.NewReader(string(body)))
	dec.UseNumber()
	if !json.Valid(body) || dec.Decode(&env) != nil {
		return body
	}
	data, _ := env["data"].(map[string]any)
	changed := false
	for _, key := range []string{"session_list", "messages"} {
		items, _ := data[key].([]any)
		for _, item := range items {
			m, _ := item.(map[string]any)
			if key == "session_list" {
				m, _ = m["last_msg"].(map[string]any)
			}
			id := func(k string) string {
				switch v := m[k].(type) {
				case json.Number:
					return v.String()
				case string:
					return v
				}
				return ""
			}
			typ := id("msg_type")
			if typ == "" || typ == "1" || !validMID(typ) {
				continue
			}
			raw, _ := m["content"].(string)
			text, images := describeMedia(typ, raw)
			batch[[2]string{id("sender_uid"), id("msg_key")}] = mediaInfo{typ, images}
			// 图片同样走摘要分支，安全地址通过本轮批次单独携带。
			// 兼容客户端文本分支；原始类型只从批次取得，不接受正文伪造。
			m["msg_type"] = 1
			m["content"] = text
			changed = true
		}
	}
	if changed {
		if out, err := json.Marshal(env); err == nil {
			return out
		}
	}
	return body
}
