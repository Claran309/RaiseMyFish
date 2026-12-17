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
)

type EvalPair struct{ G0, G1 string }
type ranked struct {
	c.Projection
	seq     int64
	score   int
	derived bool
	hits    []string
}

// 两组共享一个只读快照。复合摘要任一引用失效或超界，整条舍弃。
func CompileEval(ctx context.Context, r c.EvalReader, u person.Audience, a person.Access, through int64, question string, budget int) (EvalPair, error) {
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
		return ranked{p, seq, n, derived, hits}
	}
	for _, e := range sample.Raw {
		if e.Status != c.Active || !e.Valid() || e.Access != a || e.SourceSeq > through {
			return EvalPair{}, c.ErrConflict
		}
		ref := c.Evidence{ID: e.ID, BindingVersion: e.BindingVersion}
		refs[ref] = e.SourceSeq
		raw = append(raw, rank(c.Projection{ID: e.ID, Body: e.Body, EvidenceIDs: []c.Evidence{ref}}, e.SourceSeq, false))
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
	render := func(items []ranked) string {
		var result string
		// 逐证据记录实际入选的命中词，防止其他经历的相同词掩盖细节。
		seen := map[c.Evidence]map[string]bool{}
		for _, v := range items {
			if !slices.ContainsFunc(v.EvidenceIDs, func(e c.Evidence) bool {
				return seen[e] == nil || slices.ContainsFunc(v.hits, func(term string) bool { return !seen[e][term] })
			}) {
				continue
			}
			next := strings.TrimSpace(result + "\n" + v.Body)
			if cc.EstimateTokens(next) > budget {
				continue
			}
			result = next
			for _, ref := range v.EvidenceIDs {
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
	pair := EvalPair{render(raw), render(pool)}
	if len(raw) > 0 && pair.G0 == "" {
		return EvalPair{}, c.ErrInputBudget
	}
	return pair, nil
}
