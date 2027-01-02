package scene

import (
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
)

var aliasTimeCue = regexp.MustCompile(`明早|明晚|明天|今晚|后天|过会儿|一会儿|待会儿|秒后|[零一二两三四五六七八九十0-9]+[点时]|[0-9]{1,2}[:：][0-9]{2}`)

func detectAliasRequest(text string) (alias string, revoke bool, ok bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return "", false, false
	}
	// 只接受本人直接提出的称呼请求，避免转述或定时叫醒覆盖已有绑定。
	prefixes := []string{"【@我】", "请记住", "记住", "麻烦你", "以后", "你", "请", "就"}
	for range 16 {
		changed := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(text, prefix) {
				text = strings.TrimLeft(strings.TrimPrefix(text, prefix), " ，,：:")
				changed = true
			}
		}
		if !changed {
			break
		}
	}
	for _, cue := range []string{"开玩笑", "逗你", "起床", "叫醒", "提醒", "分钟后", "小时后"} {
		if strings.Contains(text, cue) {
			return "", false, false
		}
	}
	negative := []string{"不要再叫我", "不要叫我", "别再叫我", "别叫我", "不要再叫", "不要叫", "别再叫", "别叫", "不要喊我", "别喊我"}
	for _, key := range negative {
		if strings.HasPrefix(text, key) {
			if aliasTimeCue.MatchString(text) {
				return "", false, false
			}
			candidate := cleanAlias(text[len(key):])
			if candidate != "" {
				return candidate, true, true
			}
		}
	}
	for _, cue := range []string{"凭什么", "为什么", "怎么能", "难道", "是不是", "如果", "要是", "就给", "我给你", "给你充", "作为交换"} {
		if strings.Contains(text, cue) {
			return "", false, false
		}
	}
	positive := []string{"以后就叫我", "以后叫我", "你可以叫我", "可以叫我", "请叫我", "叫我", "喊我"}
	for _, key := range positive {
		if aliasTimeCue.MatchString(text) {
			return "", false, false
		}
		if strings.HasPrefix(text, key) {
			candidate := cleanAlias(text[len(key):])
			if candidate != "" {
				if strings.HasPrefix(candidate, "一声") || strings.ContainsAny(candidate, "/／") {
					return "", false, false
				}
				switch strings.TrimSuffix(candidate, "吗") {
				case "爸爸", "爸", "爹", "爷爷", "老公", "老婆", "宝贝", "妈妈", "妈", "爹爹":
					return "", false, false
				}
				return candidate, false, true
			}
		}
	}
	return "", false, false
}

func cleanAlias(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.TrimLeft(raw, "：:，,。.!！?？ \t“”\"'「」『』")
	stopWords := []string{"吧", "就行", "就好了", "好了", "可以", "谢谢", "好不好", "行吗", "啊", "呀"}
	for _, stop := range stopWords {
		if idx := strings.Index(raw, stop); idx >= 0 {
			raw = raw[:idx]
		}
	}
	for i, r := range raw {
		if strings.ContainsRune("，,。.!！?？；;、\r\n“”\"'「」『』", r) {
			raw = raw[:i]
			break
		}
	}
	raw = strings.Join(strings.Fields(raw), " ")
	if raw == "" || utf8.RuneCountInString(raw) > 16 {
		return ""
	}
	switch raw {
	case "什么", "啥", "谁", "我", "你", "他", "她":
		return ""
	}
	if strings.ContainsAny(raw, "？?") {
		return ""
	}
	return raw
}

func detectBoundary(text string) (value, kind string, ok bool) {
	keys := []struct {
		key  string
		kind string
	}{
		{"不要问", "question"}, {"别问", "question"},
		{"不要提", "topic"}, {"别提", "topic"},
		{"不想聊", "topic"}, {"不要聊", "topic"}, {"别聊", "topic"},
		{"不喜欢被", "behavior"}, {"不要叫我", "alias"}, {"别叫我", "alias"},
	}
	for _, item := range keys {
		if idx := strings.Index(text, item.key); idx >= 0 {
			value := strings.TrimSpace(text[idx:])
			if value != "" {
				return truncate(value, 160), item.kind, true
			}
		}
	}
	return "", "", false
}

func detectSocial(s Scene, e event.Event) (entityID, entityName, stance, summary string, ok bool) {
	stacks := []struct {
		words string
		label string
	}{
		{"幽默", "humor"}, {"搞笑", "humor"}, {"好笑", "humor"},
		{"偏颇", "bias"}, {"偏见", "bias"}, {"过分", "bias"}, {"离谱", "bias"},
	}
	var matched string
	for _, stack := range stacks {
		if strings.Contains(e.Text, stack.words) {
			matched = stack.label
			break
		}
	}
	if matched == "" {
		return "", "", "", "", false
	}
	for _, p := range s.Participants {
		if p.ID == e.ActorID || p.Name == "" {
			continue
		}
		if strings.Contains(e.Text, p.Name) {
			return p.ID, p.Name, matched, truncate(e.Text, 120), true
		}
	}
	for _, a := range self.ActiveFor(s.Aliases, s.ThreadID, e.OccurredAt) {
		if a.OwnerID == e.ActorID || a.Alias == "" {
			continue
		}
		if strings.Contains(e.Text, a.Alias) {
			name := a.OwnerID
			for _, p := range s.Participants {
				if p.ID == a.OwnerID && p.Name != "" {
					name = p.Name
					break
				}
			}
			return a.OwnerID, name, matched, truncate(e.Text, 120), true
		}
	}
	return "", "", "", "", false
}

func detectAliasSuggestion(s Scene, e event.Event) (entityID, entityName, suggestion string, ok bool) {
	if e.Kind != event.KindMessage || e.ActorID == "" {
		return "", "", "", false
	}
	if isQuestion(e.Text) {
		return "", "", "", false
	}
	if !containsAny(e.Text, "叫他", "叫她", "还是叫", "不如叫", "应该叫") {
		return "", "", "", false
	}
	for _, p := range s.Participants {
		if p.ID == e.ActorID || p.Name == "" || !strings.Contains(e.Text, p.Name) {
			continue
		}
		return p.ID, p.Name, truncate(e.Text, 120), true
	}
	for _, alias := range self.ActiveFor(s.Aliases, s.ThreadID, e.OccurredAt) {
		if alias.OwnerID == e.ActorID || alias.Alias == "" || !strings.Contains(e.Text, alias.Alias) {
			continue
		}
		name := alias.OwnerID
		for _, p := range s.Participants {
			if p.ID == alias.OwnerID && p.Name != "" {
				name = p.Name
				break
			}
		}
		return alias.OwnerID, name, truncate(e.Text, 120), true
	}
	return "", "", "", false
}

func isQuestion(text string) bool { return IsQuestion(text) }

// IsQuestion 统一场景与群聊门控的问句识别。
func IsQuestion(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	if strings.ContainsAny(text, "?？") {
		return true
	}
	return containsAny(text, "为什么", "怎么", "啥时候", "什么时候", "是不是", "能不能", "可不可以", "有没有", "吗")
}

func parseDue(text string, at time.Time) *time.Time {
	var t time.Time
	switch {
	case strings.Contains(text, "明天"):
		t = at.Add(24 * time.Hour)
	case strings.Contains(text, "后天"):
		t = at.Add(48 * time.Hour)
	case strings.Contains(text, "下周"):
		t = at.Add(7 * 24 * time.Hour)
	case strings.Contains(text, "今晚"):
		t = time.Date(at.Year(), at.Month(), at.Day(), 20, 0, 0, 0, at.Location())
		if !t.After(at) {
			t = t.Add(24 * time.Hour)
		}
	default:
		return nil
	}
	return &t
}

func actionIDFromPayload(payload []byte) string {
	if len(payload) == 0 {
		return ""
	}
	text := string(payload)
	for _, key := range []string{`"action_id":"`, `"action_id": "`} {
		if idx := strings.Index(text, key); idx >= 0 {
			rest := text[idx+len(key):]
			if end := strings.IndexByte(rest, '"'); end >= 0 {
				return rest[:end]
			}
		}
	}
	return ""
}

func truncate(s string, maxRunes int) string {
	s = strings.TrimSpace(s)
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func containsAny(text string, values ...string) bool {
	for _, value := range values {
		if value != "" && strings.Contains(text, value) {
			return true
		}
	}
	return false
}

func appendUnique(values []string, target string) []string {
	target = strings.TrimSpace(target)
	if target == "" {
		return values
	}
	for _, v := range values {
		if v == target {
			return values
		}
	}
	return append(values, target)
}

func appendLimited(values []string, target string, limit int) []string {
	values = appendUnique(values, target)
	if len(values) > limit {
		return append([]string(nil), values[len(values)-limit:]...)
	}
	return values
}

func nonEmpty(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	return []string{value}
}

func minFloat(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func topicsFromText(text string) []string {
	out := make([]string, 0, 3)
	for _, topic := range []string{"猫", "狗", "游戏", "音乐", "工作", "学习", "吃", "动漫", "直播"} {
		if strings.Contains(text, topic) {
			out = append(out, topic)
		}
	}
	return out
}
