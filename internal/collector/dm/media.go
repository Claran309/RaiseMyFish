package dm

import (
	"context"
	"encoding/json"
	"strings"

	"RaiseMyFish/internal/bili"
	"RaiseMyFish/internal/core/reasoner"
)

func safeImages(raw []string) []string {
	return reasoner.FilterImageURLs(raw)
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
	case "3":
		return "[语音消息]", nil
	case "4":
		return "[表情包]", nil
	case "5":
		return "[消息已撤回]", nil
	case "6":
		label = "[表情]"
	case "7":
		label = "[视频分享]"
	case "10", "11":
		label = "[动态分享]"
	case "12":
		label = "[专栏分享]"
	case "13":
		label = "[直播分享]"
	case "14":
		label = "[分享卡片]"
	case "18", "19", "20", "21", "22", "23", "24", "25", "27", "50":
		return "[系统提示]", nil
	}
	if !historyMedia(typ) && typ != "6" {
		summary, covers := bili.ShareSummary(raw)
		if typ == "14" && summary == "" {
			return "[表情包]", images
		}
		return strings.TrimSpace(label + " " + summary), covers
	}
	detail := get("title", "name", "text", "content", "desc", "description")
	if detail != "" {
		label += " " + detail
	}
	return label, images
}

type mediaKey struct{}
type mediaBatch map[[2]string]mediaInfo
type mediaState struct {
	batch          mediaBatch
	includeHistory bool
}
type mediaInfo struct {
	typ    string
	images []string
}

// WithMediaDecode 为私信远程核验启用可回复富媒体解码，但不改写撤回与系统提示等历史消息。
func WithMediaDecode(ctx context.Context) context.Context {
	if _, ok := ctx.Value(mediaKey{}).(mediaState); ok {
		return ctx
	}
	return context.WithValue(ctx, mediaKey{}, mediaState{batch: make(mediaBatch), includeHistory: false})
}

func jsonFieldID(m map[string]any, key string) string {
	switch v := m[key].(type) {
	case json.Number:
		return v.String()
	case string:
		return v
	}
	return ""
}

// DecodeMedia 在共享客户端过滤无 content 字段的卡片前提取可读摘要。
// 附加信息按本轮会话对端与消息键隔离，不把系统提示或他方历史类型提升为可回复正文。
func DecodeMedia(ctx context.Context, talkerID string, body []byte) []byte {
	state, ok := ctx.Value(mediaKey{}).(mediaState)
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
	reqPeer := strings.TrimSpace(talkerID)
	for _, key := range []string{"session_list", "messages"} {
		items, _ := data[key].([]any)
		for _, item := range items {
			row, _ := item.(map[string]any)
			m := row
			peerID := reqPeer
			if key == "session_list" {
				peerID = strings.TrimSpace(jsonFieldID(row, "talker_id"))
				m, _ = row["last_msg"].(map[string]any)
			}
			if m == nil {
				continue
			}
			typ := jsonFieldID(m, "msg_type")
			if typ == "" || typ == "1" || !validMID(typ) {
				continue
			}
			sender := strings.TrimSpace(jsonFieldID(m, "sender_uid"))
			if historyMedia(typ) && (!state.includeHistory || peerID == "" || sender != peerID) {
				if key == "messages" {
					m["content"] = ""
					changed = true
				}
				continue
			}
			raw, ok := m["content"].(string)
			if !ok {
				if obj, valid := m["content"].(map[string]any); valid {
					encoded, _ := json.Marshal(obj)
					raw = string(encoded)
				}
			}
			text, images := describeMedia(typ, raw)
			batchPeer := peerID
			if batchPeer == "" {
				batchPeer = sender
			}
			state.batch[[2]string{batchPeer, jsonFieldID(m, "msg_key")}] = mediaInfo{typ, images}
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
