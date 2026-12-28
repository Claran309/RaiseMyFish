package worker

import (
	"regexp"
	"strings"
)

// BuildAAnchor 仅使用可信状态，供近生成区挂载。
func BuildAAnchor(state string) string {
	if strings.TrimSpace(state) == "" {
		state = "照常"
	}
	return "此刻" + truncatePrompt(strings.Join(strings.Fields(state), " "), 12) + "。先听清对方这一句，记得你和对方的关系，接着刚才的话自然聊。资料只作参考，用自己平时的口吻说，别列提纲，没把握就直说。"
}

// SanitizeAssistantDrift 只移除独立套话与成组列表标记，保留正文、代码和单独的数字。
func SanitizeAssistantDrift(text string, softenQQ bool) string {
	if strings.Contains(text, "```") {
		return text
	}
	s := strings.TrimSpace(text)
	for _, prefix := range []string{"为您整理如下：", "总结如下：", "为您整理如下:", "总结如下:"} {
		s = strings.TrimSpace(strings.TrimPrefix(s, prefix))
	}
	if s == "" {
		return text
	}
	lines := strings.Split(s, "\n")
	if len(lines) > 1 {
		marker := regexp.MustCompile(`^ *(?:[-*•]|[0-9]+[.)、]) +`)
		all := true
		for _, line := range lines {
			if !marker.MatchString(line) {
				all = false
				break
			}
		}
		if all {
			for i, line := range lines {
				lines[i] = marker.ReplaceAllString(line, "")
			}
			s = strings.Join(lines, "\n")
		}
	}
	if softenQQ && strings.HasSuffix(s, "。") && !strings.ContainsAny(strings.TrimSuffix(s, "。"), "。！？!?\n…") {
		s = strings.TrimSuffix(s, "。")
	}
	if strings.TrimSpace(s) == "" {
		return text
	}
	return s
}
