package memory

import (
	"context"
	"strings"
	"unicode"

	"RaiseMyFish/internal/core/person"
)

type LexicalTokenizer interface{ Tokenize(string) []string }

// LexicalSearcher 仅返回当前受众可见的经历 ID，顺序即词法排名。
type LexicalSearcher interface {
	SearchLexical(context.Context, person.Audience, string, int) ([]string, error)
}
type BigramTokenizer struct{}

// Tokenize 仅在连续汉字段内滑窗，不跨标点拼接，也不保留 tsquery 操作符。
func (BigramTokenizer) Tokenize(text string) []string {
	var out []string
	r := []rune(strings.ToLower(text))
	ascii := func(c rune) bool { return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' }
	for i := 0; i < len(r); {
		start := i
		i++
		switch {
		case unicode.Is(unicode.Han, r[start]):
			for i < len(r) && unicode.Is(unicode.Han, r[i]) {
				out = append(out, string(r[i-1:i+1]))
				i++
			}
			if i == start+1 {
				out = append(out, string(r[start]))
			}
		case ascii(r[start]):
			for i < len(r) && ascii(r[i]) {
				i++
			}
			if i-start < 2047 {
				out = append(out, string(r[start:i]))
			}
		}
	}
	return out
}
func LexicalText(text string) string { return strings.Join(BigramTokenizer{}.Tokenize(text), " ") }
