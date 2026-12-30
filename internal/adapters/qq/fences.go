package qq

import (
	"regexp"
	"strings"
)

// 仅删独占一行的围栏和语言标签，保留代码空行、缩进与行内反引号。
var fenceLine = regexp.MustCompile("^```[ \\t]*[a-zA-Z0-9_+.#-]*$")

func stripFences(text string) string {
	if !strings.Contains(text, "```") {
		return text
	}
	lines := strings.Split(text, "\n")
	kept := lines[:0]
	for _, line := range lines {
		if !fenceLine.MatchString(strings.TrimSpace(line)) {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}
