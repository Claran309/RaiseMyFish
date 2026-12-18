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
				}
				if seen[ref] == nil {
					seen[ref] = map[string]bool{}
				}
				for _, term := range v.hits {
					seen[ref][term] = true
				}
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
