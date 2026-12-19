package shadowcog

import (
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/person"
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type EvalPair struct{ G0, G1 string }
type ranked struct {
	c.Projection
	index   int
	seq     int64
	score   int
	derived bool
	hits    []string
}

// 两组共享一个只读快照。复合摘要任一引用失效或超界，整条舍弃。
func CompileEval(ctx context.Context, r c.EvalReader, u person.Audience, a person.Access, through int64, question string, budget int) (EvalPair, error) {
	return CompileEvalWithGranularity(ctx, r, u, a, through, question, budget, EvalWhole, nil)
}

// EvalGranularity 只控制原文的候选粒度。
type EvalGranularity string

const (
	// EvalWhole 保留整条原文。
	EvalWhole EvalGranularity = "whole"
	// EvalSegment 按非空自然段召回。
	EvalSegment EvalGranularity = "segment"
)

// EvalCandidate 记录原文候选在两组的实际去向。段号从零开始，整条为零。
type EvalCandidate struct {
	Evidence  c.Evidence
	Paragraph int
	Matched   bool
	G0, G1    bool
}

// CompileEvalWithGranularity 可选记录原文入选情况，G1 计入同证据摘要完整覆盖的原文。
func CompileEvalWithGranularity(ctx context.Context, r c.EvalReader, u person.Audience, a person.Access, through int64, question string, budget int, mode EvalGranularity, audit *[]EvalCandidate) (EvalPair, error) {
	if audit != nil {
		*audit = nil
	}
	if mode != EvalWhole && mode != EvalSegment {
		return EvalPair{}, c.ErrRejected
	}
	sample, err := r.EvalSample(ctx, u, a, through)
	if err != nil {
		return EvalPair{}, err
	}
	refs := map[c.Evidence]int64{}
	var raw, derived []ranked
	// 连续片段优先于散字，相关性相同按最近序号排序。
	terms := map[string]int{}
	for _, word := range strings.FieldsFunc(strings.ToLower(question), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		chars := []rune(word)
		for i := range chars {
			for n := 1; n <= min(4, len(chars)-i); n++ {
				terms[string(chars[i:i+n])] = n * n
			}
		}
	}
	rank := func(p c.Projection, seq int64, derived bool) ranked {
		body := strings.ToLower(p.Body)
		var hits []string
		n := 0
		for term, w := range terms {
			if strings.Contains(body, term) {
				n += w
				hits = append(hits, term)
			}
		}
		return ranked{Projection: p, seq: seq, score: n, derived: derived, hits: hits}
	}
	var records []EvalCandidate
	for _, e := range sample.Raw {
		if e.Status != c.Active || !e.Valid() || e.Access != a || e.SourceSeq > through {
			return EvalPair{}, c.ErrConflict
		}
		ref := c.Evidence{ID: e.ID, BindingVersion: e.BindingVersion}
		refs[ref] = e.SourceSeq
		bodies := []string{e.Body}
		if mode == EvalSegment {
			bodies = strings.FieldsFunc(e.Body, func(r rune) bool { return r == '\n' || r == '\r' })
		}
		paragraph := 0
		for _, body := range bodies {
			if mode == EvalSegment {
				body = strings.TrimSpace(body)
				if body == "" {
					continue
				}
			}
			item := rank(c.Projection{ID: e.ID, Body: body, Access: e.Access, Status: e.Status, EvidenceIDs: []c.Evidence{ref}}, e.SourceSeq, false)
			if audit != nil {
				item.index = len(records)
				records = append(records, EvalCandidate{Evidence: ref, Paragraph: paragraph, Matched: item.score > 0})
			}
			raw = append(raw, item)
			paragraph++
		}
	}
	for _, v := range sample.Derived {
		if v.Access != a || v.Status != c.Active || len(v.EvidenceIDs) == 0 {
			return EvalPair{}, c.ErrConflict
		}
		var seq int64
		for _, ref := range v.EvidenceIDs {
			if refs[ref] == 0 {
				return EvalPair{}, c.ErrConflict
			}
			seq = max(seq, refs[ref])
		}
		derived = append(derived, rank(v.Projection, seq, true))
	}
	order := func(x, y ranked) int {
		if x.score != y.score {
			return cmp.Compare(y.score, x.score)
		}
		if x.derived != y.derived {
			if x.derived == (x.score > 0) {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(y.seq, x.seq), cmp.Compare(x.ID, y.ID), cmp.Compare(x.Body, y.Body))
	}
	slices.SortFunc(raw, order)
	pool := slices.Concat(raw, derived)
	slices.SortFunc(pool, order)
	render := func(items []ranked, mixed bool) string {
		var result string
		// 查询命中只用于判断是否跳过派生候选。原文须由同一条已入选摘要完整保留。
		normalize := func(body string) string { return strings.Join(strings.Fields(body), " ") }
		summaries := map[c.Evidence][]string{}
		seen := map[c.Evidence]map[string]bool{}
		var skipped []ranked
		skippedCount := map[c.Evidence]int{}
		selected := map[c.Evidence][]ranked{}
		for _, v := range items {
			if !v.derived {
				body := normalize(v.Body)
				if slices.ContainsFunc(summaries[v.EvidenceIDs[0]], func(summary string) bool { return containsWholeBody(summary, body) }) {
					if audit != nil {
						records[v.index].G1 = true
					}
					continue
				}
			} else if !slices.ContainsFunc(v.EvidenceIDs, func(e c.Evidence) bool {
				return seen[e] == nil || slices.ContainsFunc(v.hits, func(term string) bool { return !seen[e][term] })
			}) {
				if mode == EvalSegment && len(v.EvidenceIDs) == 1 && v.score == 1 {
					skipped = append(skipped, v)
					skippedCount[v.EvidenceIDs[0]]++
				}
				continue
			}
			next := strings.TrimSpace(result + "\n" + v.Body)
			if cc.EstimateTokens(next) > budget {
				continue
			}
			result = next
			if audit != nil && !v.derived {
				if mixed {
					records[v.index].G1 = true
				} else {
					records[v.index].G0 = true
				}
			}
			var summary string
			if v.derived {
				summary = normalize(v.Body)
			}
			for _, ref := range v.EvidenceIDs {
				if v.derived {
					summaries[ref] = append(summaries[ref], summary)
					selected[ref] = append(selected[ref], v)
				}
				if seen[ref] == nil {
					seen[ref] = map[string]bool{}
				}
				for _, term := range v.hits {
					seen[ref][term] = true
				}
			}
		}
		// 原筛选全部完成后才尝试追加，不改变原文覆盖、审计或任何已入选项。
		for _, v := range skipped {
			ref := v.EvidenceIDs[0]
			prior := selected[ref]
			// 多条候选竞争同一引用时，不用 ID 决定豁免哪一条。
			if len(prior) != 1 || skippedCount[ref] != 1 || !distinctParagraphs(raw, prior[0], v) {
				continue
			}
			if containsWholeBody(normalize(result), normalize(v.Body)) {
				continue
			}
			next := strings.TrimSpace(result + "\n" + v.Body)
			if cc.EstimateTokens(next) <= budget {
				result = next
			}
		}
		return result
	}
	pair := EvalPair{render(raw, false), render(pool, true)}
	if len(raw) > 0 && pair.G0 == "" {
		if audit != nil {
			for i := range records {
				records[i].G1 = false
			}
			*audit = records
		}
		return EvalPair{}, c.ErrInputBudget
	}
	if audit != nil {
		*audit = records
	}
	return pair, nil
}

// 只处理同版本单证据、仅共享一个查询字的摘要。至少一方有连续
// 三字原文依据，另一方允许紧跟查询字的短对象。多段命中一律回退。
func distinctParagraphs(raw []ranked, a, b ranked) bool {
	if len(a.EvidenceIDs) != 1 || a.score != 1 || a.hits[0] != b.hits[0] || a.ID == b.ID {
		return false
	}
	hit, _ := utf8.DecodeRuneInString(a.hits[0])
	if !unicode.Is(unicode.Han, hit) {
		return false
	}
	var paragraphs []string
	for _, r := range raw {
		if r.EvidenceIDs[0] == b.EvidenceIDs[0] {
			paragraphs = append(paragraphs, r.Body)
		}
	}
	if len(paragraphs) < 2 {
		return false
	}
	// 强锚可能只定位时间、地点。查询字任一侧的邻字在另一摘要中
	// 出现，或双方各隔一个限定字仍命中同字，都不能证明对象不同。
	left, right := hitNeighbors(a.Body, hit), hitNeighbors(b.Body, hit)
	for ch, distance := range left {
		if right[ch] != 0 || distance == 1 && strings.ContainsRune(b.Body, ch) {
			return false
		}
	}
	for ch, distance := range right {
		if distance == 1 && strings.ContainsRune(a.Body, ch) {
			return false
		}
	}
	// 其他共享连续词也可能指向同一对象。
	var prev rune
	for _, ch := range a.Body {
		if unicode.Is(unicode.Han, prev) && unicode.Is(unicode.Han, ch) && strings.Contains(b.Body, string([]rune{prev, ch})) {
			return false
		}
		prev = ch
	}
	i, strongA := summaryParagraph(a.Body, b.Body, paragraphs, hit)
	j, strongB := summaryParagraph(b.Body, a.Body, paragraphs, hit)
	return i >= 0 && j >= 0 && i != j && (strongA || strongB)
}

// 记录各汉字离查询字的最短距离，不跨标点或断句。
func hitNeighbors(body string, hit rune) map[rune]int {
	chars := []rune(body)
	near := make(map[rune]int)
	for i, r := range chars {
		if r != hit {
			continue
		}
		for _, step := range []int{-1, 1} {
			for distance := 1; distance <= 2; distance++ {
				j := i + step*distance
				if j < 0 || j >= len(chars) || !unicode.Is(unicode.Han, chars[j]) {
					break
				}
				ch := chars[j]
				if ch != hit && (near[ch] == 0 || distance < near[ch]) {
					near[ch] = distance
				}
			}
		}
	}
	return near
}

func summaryParagraph(body, other string, paragraphs []string, hit rune) (int, bool) {
	index := -1
	// 单个常用字跨段不构成冲突。
	for _, word := range strings.FieldsFunc(body, func(r rune) bool {
		return r == hit || !unicode.Is(unicode.Han, r)
	}) {
		chars := []rune(word)
		for k := 2; k < len(chars); k++ {
			anchor := string(chars[k-2 : k+1])
			for i, p := range paragraphs {
				if strings.Contains(p, anchor) {
					if index >= 0 && index != i {
						return -1, false
					}
					index = i
				}
			}
		}
	}
	if index >= 0 {
		if !strings.ContainsRune(paragraphs[index], hit) {
			return -1, false
		}
		return index, true
	}

	// 短对象只认一次查询字后紧接的汉字，原文同序且至多隔一个汉字。
	// 对象字在另一摘要或多个原段出现时，不能靠查询字消歧。
	_, tail, ok := strings.Cut(body, string(hit))
	obj, _ := utf8.DecodeRuneInString(tail)
	if !ok || strings.ContainsRune(tail, hit) || !unicode.Is(unicode.Han, obj) || strings.ContainsRune(other, obj) {
		return -1, false
	}
	for i, p := range paragraphs {
		if strings.ContainsRune(p, obj) {
			if index >= 0 {
				return -1, false
			}
			index = i
		}
	}
	if index >= 0 {
		chars := []rune(paragraphs[index])
		for i, r := range chars {
			if r == hit && i+1 < len(chars) && (chars[i+1] == obj ||
				i+2 < len(chars) && unicode.Is(unicode.Han, chars[i+1]) && chars[i+2] == obj) {
				return index, false
			}
		}
	}
	return -1, false
}

// 仅接受两侧都是正文边界的完整匹配。首处是编号片段时，后面仍可能独立出现。
func containsWholeBody(summary, body string) bool {
	if body == "" {
		return false
	}
	word := func(r rune) bool { return unicode.IsLetter(r) || unicode.IsNumber(r) }
	for start := range summary {
		if !strings.HasPrefix(summary[start:], body) {
			continue
		}
		before, _ := utf8.DecodeLastRuneInString(summary[:start])
		after, _ := utf8.DecodeRuneInString(summary[start+len(body):])
		if !word(before) && !word(after) {
			return true
		}
	}
	return false
}
