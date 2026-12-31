package bili

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"RaiseMyFish/internal/core/reasoner"
)

// CommentMedia 只承接当前评论的附加字段，不读取父评论或用户资料。
type CommentMedia struct {
	Pictures json.RawMessage `json:"pictures"`
	Card     json.RawMessage `json:"card"`
	Cards    json.RawMessage `json:"cards"`
	Jump     json.RawMessage `json:"jump_url"`
	Link     json.RawMessage `json:"link"`
	BVID     json.RawMessage `json:"bvid"`
	Rich     json.RawMessage `json:"rich_text_nodes"`
}

func (m CommentMedia) Extract(text string) (string, []string) {
	var pictures []json.RawMessage
	var images []string
	if json.Unmarshal(m.Pictures, &pictures) == nil {
		for _, p := range pictures {
			var pic struct {
				Src string `json:"img_src"`
				URL string
			}
			var s string
			if json.Unmarshal(p, &s) != nil {
				if json.Unmarshal(p, &pic) != nil {
					continue
				}
				s = pic.Src
				if s == "" {
					s = pic.URL
				}
			}
			if strings.HasPrefix(s, "https://") {
				images = append(images, s)
			}
		}
	}
	var summary share
	for _, raw := range []json.RawMessage{m.Card, m.Cards, m.Jump, m.Link, m.BVID, m.Rich} {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			summary.walk(v, 0, true)
		}
	}
	if s := summary.text(); s != "" && !strings.Contains(text, s) {
		text = strings.TrimSpace(text + " 【分享】" + s)
	}
	return text, reasoner.FilterImageURLs(images)
}

var bvNumber = regexp.MustCompile(`^BV[0-9A-Za-z]{10}$`)

type share struct {
	parts, images []string
}

func (s *share) add(v string) {
	if len(s.parts) >= 12 {
		return
	}
	v = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return ' '
		}
		return r
	}, v)
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "{") || strings.HasPrefix(v, "[") || slices.Contains(s.parts, v) {
		return
	}
	r := []rune(v)
	s.parts = append(s.parts, string(r[:min(512, len(r))]))
}

func (s *share) text() string {
	r := []rune(strings.Join(s.parts, " "))
	return string(r[:min(len(r), 1600)])
}

// ShareSummary 仅解析本地载荷，跳转地址与封面分开收集。
func ShareSummary(raw string) (string, []string) {
	var v map[string]any
	if len(raw) > 128<<10 || json.Unmarshal([]byte(raw), &v) != nil {
		return "", nil
	}
	var s share
	s.walk(v, 0, false)
	return s.text(), reasoner.FilterImageURLs(s.images)
}

func (s *share) link(v string) {
	if bvNumber.MatchString(v) || len(reasoner.FilterImageURLs([]string{v})) > 0 {
		s.add(v)
	}
}

func (s *share) walk(v any, depth int, jump bool) {
	if depth > 5 {
		return
	}
	switch obj := v.(type) {
	case string:
		s.link(obj)
	case []any:
		for _, item := range obj[:min(12, len(obj))] {
			s.walk(item, depth+1, jump)
		}
	case map[string]any:
		for _, key := range []string{"title", "name", "desc", "description", "summary", "text", "content", "abstract"} {
			if val, ok := obj[key].(string); ok {
				s.add(val)
			}
		}
		for _, key := range []string{"bvid", "bv_id", "url", "jump_url", "jumpUrl", "link", "uri", "share_url", "target_url", "pc_url", "app_url"} {
			s.walk(obj[key], depth+1, true)
		}
		for _, key := range []string{"image", "cover", "pic", "img_url", "thumb", "cover_url", "image_url", "cover_pic"} {
			switch val := obj[key].(type) {
			case string:
				s.images = append(s.images, val)
			case []any:
				for _, item := range val {
					if image, ok := item.(string); ok {
						s.images = append(s.images, image)
					}
				}
			}
		}
		for _, key := range []string{"data", "card", "archive", "video", "dynamic", "article", "live", "item", "detail", "content", "extra", "rich_text_nodes"} {
			if _, plain := obj[key].(string); !plain {
				s.walk(obj[key], depth+1, false)
			}
		}
		if jump {
			var keys []string
			for k := range obj {
				if bvNumber.MatchString(k) || strings.HasPrefix(k, "http") {
					keys = append(keys, k)
				}
			}
			slices.Sort(keys)
			for _, k := range keys[:min(12, len(keys))] {
				s.link(k)
				s.walk(obj[k], depth+1, false)
			}
		}
	}
}
