package event

import (
	"encoding/json"
	"strings"
	"unicode"
)

// MessageHints 是适配器映射平台消息时的统一提示，避免各通道各写一套。
type MessageHints struct {
	AddresseeID string
	Salience    float64
	Tags        []string
	Direct      bool
}

// ClassifyMessage 根据正文、自身 ID/昵称与平台直接指向标记生成基础显著度。
//
// 它只做协议归一化，不做回复决策；真正“是否回复”仍由 Attention 或 SilenceGate 决定。
func ClassifyMessage(text, selfID, selfName string, direct bool) MessageHints {
	text = strings.TrimSpace(text)
	selfID = strings.TrimSpace(selfID)
	selfName = strings.TrimSpace(selfName)
	direct = direct || mentionsSelf(text, selfName)
	hints := MessageHints{Direct: direct}
	switch {
	case direct:
		hints.AddresseeID = selfID
		hints.Salience = 1
		hints.Tags = append(hints.Tags, "direct")
	case isQuestion(text):
		hints.Salience = 0.72
		hints.Tags = append(hints.Tags, "question")
	default:
		hints.Salience = 0.12
	}
	if strings.Contains(text, "@") || strings.Contains(text, "＠") {
		hints.Tags = append(hints.Tags, "mention")
	}
	for _, topic := range []string{"猫", "狗", "游戏", "直播", "音乐", "工作", "学习", "吃", "动漫"} {
		if strings.Contains(text, topic) {
			hints.Tags = append(hints.Tags, topic)
		}
	}
	hints.Tags = uniqueStrings(hints.Tags)
	return hints
}

// ParseQQAtTargets 从 OneBot CQ 码中精确提取所有 [CQ:at,qq=...] 的目标 ID，避免前缀碰撞误判。
func ParseQQAtTargets(text string) []string {
	var targets []string
	rest := text
	for {
		idx := strings.Index(rest, "[CQ:at,")
		if idx < 0 {
			break
		}
		rest = rest[idx+len("[CQ:at,"):]
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			break
		}
		body := rest[:end]
		rest = rest[end+1:]
		for _, part := range strings.Split(body, ",") {
			part = strings.TrimSpace(part)
			if !strings.HasPrefix(part, "qq=") {
				continue
			}
			val := strings.TrimSpace(strings.TrimPrefix(part, "qq="))
			val = strings.Trim(val, `"'`)
			if val != "" {
				targets = append(targets, val)
			}
		}
	}
	return targets
}

// IsDirectMention 判断一条公屏/群聊对话事件是否为显式 @她 或直接点名提问。
// 严格遵循：平台显式目标优先 -> CQ:at / @提及边界判定 -> 句首/句尾直呼点名；
// 禁止将显式指向他人（AddresseeID/reply_to_id/CQ:at/@他人）或第三人称顺带提及误判为直接点名。
func IsDirectMention(e Event, selfID, selfName string) bool {
	if e.Domain != "" && e.Domain != Conversation {
		return false
	}
	if e.Kind != "" && e.Kind != KindMessage {
		return false
	}
	selfID = strings.TrimSpace(selfID)
	selfName = strings.TrimSpace(selfName)
	if selfID != "" && strings.TrimSpace(e.ActorID) == selfID {
		return false
	}
	if addressee := strings.TrimSpace(e.AddresseeID); addressee != "" {
		return selfID != "" && addressee == selfID
	}
	if len(e.Payload) > 0 {
		var meta struct {
			ReplyToID   string `json:"reply_to_id"`
			ReplyToName string `json:"reply_to_name"`
		}
		if json.Unmarshal(e.Payload, &meta) == nil {
			if target := strings.TrimSpace(meta.ReplyToID); target != "" {
				return selfID != "" && target == selfID
			}
			if targetName := strings.TrimSpace(meta.ReplyToName); targetName != "" {
				return selfName != "" && targetName == selfName
			}
		}
	}
	if e.Channel == ChannelComment && selfID != "" {
		if p, ok := ParseCommentProvenance(e); ok && p.RecvActor == selfID && (p.Feed == "reply" || p.Feed == "at") {
			return true
		}
	}
	if targets := ParseQQAtTargets(e.Text); len(targets) > 0 {
		hasOther := false
		for _, target := range targets {
			if selfID != "" && target == selfID {
				return true
			}
			if !strings.EqualFold(target, "all") {
				hasOther = true
			}
		}
		if hasOther {
			return false
		}
	}
	return mentionsSelf(e.Text, selfName)
}

func mentionsSelf(text, selfName string) bool {
	text = strings.TrimSpace(text)
	selfName = strings.TrimSpace(selfName)
	if text == "" || selfName == "" {
		return false
	}
	// 1. 存在显式 @ / ＠ 提及时，严格按 @ 目标边界判定，防止 @他人 或 @昵称前缀 误判。
	if strings.ContainsAny(text, "@＠") {
		matchedSelf, sawOther := scanAtMentions(text, selfName)
		if matchedSelf {
			return true
		}
		if sawOther {
			return false
		}
	}
	// 2. 经典直接呼叫短语（保持向后兼容）。
	for _, marker := range []string{selfName + "在吗", selfName + "你好", "叫" + selfName} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	// 3. 句首直接点名呼叫或直接点名提问（如“魔鱼，今晚吃啥”“魔鱼今晚看流星吗”），
	//    不匹配第三人称泛聊（如“我看魔鱼直播好久了”）。
	trimmed := trimLeadingVocative(text)
	if strings.HasPrefix(trimmed, selfName) {
		rest := trimmed[len(selfName):]
		if rest == "" {
			return true
		}
		firstRune := []rune(rest)[0]
		if isDirectBoundaryRune(firstRune) {
			return true
		}
		if isDirectSelfSuffix(rest) || isQuestion(rest) {
			return true
		}
	}
	// 4. 句尾呼唤（如“晚上好呀，魔鱼！”、“今晚播吗，魔鱼？”）。
	cleanTail := strings.TrimRightFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("?!？！。.~～…", r)
	})
	if strings.HasSuffix(cleanTail, selfName) {
		prefix := cleanTail[:len(cleanTail)-len(selfName)]
		if prefix != "" {
			runes := []rune(prefix)
			if isDirectBoundaryRune(runes[len(runes)-1]) {
				return true
			}
		}
	}
	return false
}

func scanAtMentions(text, selfName string) (matchedSelf, sawOther bool) {
	runes := []rune(text)
	for i := 0; i < len(runes); i++ {
		if runes[i] != '@' && runes[i] != '＠' {
			continue
		}
		j := i + 1
		for j < len(runes) && !isDirectBoundaryRune(runes[j]) {
			j++
		}
		token := string(runes[i+1 : j])
		if token == "" {
			continue
		}
		if token == selfName {
			matchedSelf = true
			continue
		}
		if strings.HasPrefix(token, selfName) {
			rest := token[len(selfName):]
			if isDirectSelfSuffix(rest) {
				matchedSelf = true
				continue
			}
		}
		sawOther = true
	}
	return matchedSelf, sawOther
}

func trimLeadingVocative(text string) string {
	s := strings.TrimSpace(text)
	for _, pref := range []string{"请问", "那个", "喂", "诶", "哎", "嗨", "哈喽"} {
		if strings.HasPrefix(s, pref) {
			rest := strings.TrimLeftFunc(strings.TrimPrefix(s, pref), isDirectBoundaryRune)
			if rest != "" {
				return rest
			}
		}
	}
	return s
}

func isDirectBoundaryRune(r rune) bool {
	return unicode.IsSpace(r) || strings.ContainsRune(",，。！？!?:：;；、~～()（）[]【】\"'“”‘’", r)
}

func isDirectSelfSuffix(rest string) bool {
	lower := strings.ToLower(strings.TrimSpace(rest))
	for _, marker := range []string{
		"在吗", "在不在", "你好", "您好", "早安", "午安", "晚安", "晚上好", "早上好", "下午好",
		"哈喽", "hello", "hi", "请问", "今晚", "今天", "明天", "刚才", "现在",
		"怎么", "为什么", "啥时候", "什么时候", "能不能", "可以", "可不可以", "有没有", "是不是",
		"帮我", "帮", "觉得", "知道", "喜欢", "吃", "开播", "下播", "播",
		"吗", "呢", "呀", "啊", "啦",
	} {
		if strings.HasPrefix(lower, marker) {
			return true
		}
	}
	return false
}

func isQuestion(text string) bool {
	if strings.ContainsAny(text, "?？") {
		return true
	}
	for _, marker := range []string{"为什么", "怎么", "啥时候", "什么时候", "是不是", "能不能", "可不可以", "有没有", "吗"} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func uniqueStrings(values []string) []string {
	out := make([]string, 0, len(values))
	seen := map[string]struct{}{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}
