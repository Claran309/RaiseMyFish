package cognition

import (
	"cmp"
	"slices"
	"unicode"
)

const historyLimit = 16

type gram [2]rune

// HistoryRecall 只保留前 16 个键，候选正文由仓储在受众与有效期过滤后逐条送入。
type HistoryRecall struct {
	query  map[gram]bool
	intent bool
	top    []historyHit
}

type historyHit struct {
	key      Target
	priority bool
	score    int
	seq      int64
}

// NewHistoryRecall 只使用预算内的经历前缀，保证提交重读时不依赖下一页。
func NewHistoryRecall(s PartitionSnapshot) *HistoryRecall {
	h := &HistoryRecall{query: make(map[gram]bool), intent: s.Trigger == IntentTrigger}
	for _, e := range s.Dependencies.Events {
		bigrams(e.Body, func(g gram) { h.query[g] = true })
	}
	return h
}

// 连续字母和数字按二元组匹配，标点、空白和经历边界断开。
func bigrams(body string, visit func(gram)) {
	var prev rune
	for _, r := range body {
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			prev = 0
			continue
		}
		r = unicode.ToLower(r)
		if prev != 0 {
			visit(gram{prev, r})
		}
		prev = r
	}
}

func compareHit(a, b historyHit) int {
	if a.priority != b.priority {
		if a.priority {
			return -1
		}
		return 1
	}
	if n := cmp.Compare(b.score, a.score); n != 0 {
		return n
	}
	if n := cmp.Compare(b.seq, a.seq); n != 0 {
		return n
	}
	if n := cmp.Compare(a.key.ID, b.key.ID); n != 0 {
		return n
	}
	if a.key.IsUnit == b.key.IsUnit {
		return 0
	}
	if a.key.IsUnit {
		return 1
	}
	return -1
}

// Consider 按重叠的不同二元组数排序，重复词不加分。同分取直接证据的最大来源序号。
// 意图触发保留已有的活跃意图优先级，避免延续所需的证据被挤出。
func (h *HistoryRecall) Consider(key Target, body string, openIntent bool, seq int64) {
	seen := make(map[gram]bool)
	if len(h.query) > 0 {
		bigrams(body, func(g gram) {
			if h.query[g] {
				seen[g] = true
			}
		})
	}
	hit := historyHit{key: key, priority: h.intent && openIntent, score: len(seen), seq: seq}
	i, _ := slices.BinarySearchFunc(h.top, hit, compareHit)
	if i < historyLimit {
		h.top = slices.Insert(h.top, i, hit)
		if len(h.top) > historyLimit {
			h.top = h.top[:historyLimit]
		}
	}
}

// Targets 返回按召回优先级排序的目标。
func (h *HistoryRecall) Targets() []Target {
	keys := make([]Target, len(h.top))
	for i, v := range h.top {
		keys[i] = v.key
	}
	return keys
}
