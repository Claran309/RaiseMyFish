package msgfeed

import (
	"context"
	"encoding/json"
	"strings"
)

type CommentContext struct{ Title, RootText, ParentText, ParentID string }
type contextKey struct{}
type contextBatch map[[3]string]CommentContext

func summary(s string) string {
	r := []rune(strings.Join(strings.Fields(strings.ReplaceAll(s, "\x00", " ")), " "))
	return string(r[:min(len(r), 240)])
}

// CaptureContext 只保留通知页面的白名单摘要，按通知、主题和楼层对齐。
func CaptureContext(ctx context.Context, body []byte) {
	batch, ok := ctx.Value(contextKey{}).(contextBatch)
	if !ok {
		return
	}
	var env struct {
		Data struct {
			Items []struct {
				ID   json.RawMessage
				Item map[string]json.RawMessage
			}
		}
	}
	if json.Unmarshal(body, &env) != nil {
		return
	}
	for _, row := range env.Data.Items {
		field := func(keys ...string) string {
			for _, k := range keys {
				var s string
				if json.Unmarshal(row.Item[k], &s) == nil && summary(s) != "" {
					return summary(s)
				}
			}
			return ""
		}
		id := func(raw json.RawMessage) string {
			s := strings.Trim(string(raw), "\"")
			if !validMID(s) || s == "0" {
				return ""
			}
			return s
		}
		key := [3]string{id(row.ID), id(row.Item["subject_id"]), id(row.Item["source_id"])}
		v := batch[key]
		if v.Title == "" {
			v.Title = field("title", "subject_title", "business_title", "target_title")
		}
		if v.RootText == "" {
			v.RootText = field("root_content")
		}
		if v.ParentText == "" {
			v.ParentText = field("target_reply_content", "parent_content", "target_content", "reply_content")
		}
		if v.ParentID == "" {
			v.ParentID = id(row.Item["parent_id"])
		}
		batch[key] = v
	}
}

func (v CommentContext) add(meta map[string]any) {
	for k, s := range map[string]string{"topic_title": v.Title, "root_text": v.RootText, "parent_text": v.ParentText, "parent_rpid": v.ParentID} {
		if s != "" {
			meta[k] = s
		}
	}
}
