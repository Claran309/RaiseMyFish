package memory

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"
)

type QueryRewriter func(context.Context, string, []string) (string, error)

func NeedsCQR(query string) bool {
	q := strings.TrimSpace(query)
	if utf8.RuneCountInString(q) >= 15 {
		return false
	}
	for _, signal := range []string{"这个", "那个", "这些", "那些", "它", "第几", "现在有哪些", "刚才", "上次", "前面说", "然后呢", "这是", "那是", "这次", "那次", "这事", "那件", "那边", "这里", "那呢", "这呢"} {
		if strings.Contains(q, signal) {
			return true
		}
	}
	if strings.HasPrefix(q, "第") {
		rest := strings.TrimLeft(strings.TrimPrefix(q, "第"), "一二三四五六七八九十0123456789")
		return strings.HasPrefix(rest, "点") || strings.HasPrefix(rest, "个") || strings.HasPrefix(rest, "条")
	}
	return q == "这" || q == "那" || strings.HasPrefix(q, "那还") || strings.HasPrefix(q, "这又")
}

func RewriteQuery(ctx context.Context, query string, recentTurns []string, rewriter QueryRewriter) string {
	if rewriter == nil || !NeedsCQR(query) || ctx.Err() != nil {
		return query
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	rewritten, err := rewriter(ctx, query, recentTurns)
	if err != nil || ctx.Err() != nil || strings.TrimSpace(rewritten) == "" {
		return query
	}
	return strings.TrimSpace(rewritten)
}
