package skills

import (
	"strings"
	"unicode/utf8"
)

// RenderCatalog 按 UTF-8 字节保守计费，每字节至多一个字节级 token。
// 只截断描述，名称必须完整。启动时渲染后可复用同一快照。
func (r *Registry) RenderCatalog(maxPromptTokens int) string {
	budget := maxPromptTokens / 50
	if budget <= 0 {
		return ""
	}
	var b strings.Builder
	for _, s := range r.List() {
		prefix := s.Name + " "
		if b.Len() > 0 {
			prefix = "\n" + prefix
		}
		n := min(120, budget-b.Len()-len(prefix), len(s.Description))
		for n > 0 && !utf8.ValidString(s.Description[:n]) {
			n--
		}
		if n <= 0 {
			break
		}
		b.WriteString(prefix)
		b.WriteString(s.Description[:n])
	}
	return b.String()
}
