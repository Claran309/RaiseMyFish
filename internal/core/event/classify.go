package event

import (
	"strings"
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
// 它只做协议归一化，不做回复决策；真正“是否回复”仍由 Attention 决定。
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

func mentionsSelf(text, selfName string) bool {
	if selfName == "" {
		return false
	}
	markers := []string{"@" + selfName, "＠" + selfName, selfName + "在吗", selfName + "你好", "叫" + selfName}
	for _, marker := range markers {
		if strings.Contains(text, marker) {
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
