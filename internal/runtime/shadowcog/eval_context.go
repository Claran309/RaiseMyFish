package shadowcog

import (
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/person"
	"cmp"
	"context"
	"slices"
	"strings"
)

type EvalPair struct{ G0, G1 string }
type ranked struct {
	c.Projection
	seq   int64
	score int
}

// 两组共享一个只读快照。复合摘要任一引用失效、超界或重叠，整条舍弃。
func CompileEval(ctx context.Context, r c.EvalReader, u person.Audience, a person.Access, through int64, question string, budget int) (EvalPair, error) {
	sample, err := r.EvalSample(ctx, u, a, through)
	if err != nil {
		return EvalPair{}, err
	}
	refs := map[c.Evidence]int64{}
	var raw, derived []ranked
	terms := map[rune]bool{}
	for _, ch := range strings.ToLower(question) {
		terms[ch] = true
	}
	score := func(body string) int {
		n := 0
		for ch := range terms {
			if strings.ContainsRune(strings.ToLower(body), ch) {
				n++
			}
		}
		return n
	}
	for _, e := range sample.Raw {
		if !e.Valid() || e.Access != a || e.SourceSeq > through {
			return EvalPair{}, c.ErrConflict
		}
		ref := c.Evidence{ID: e.ID, BindingVersion: e.BindingVersion}
		refs[ref] = e.SourceSeq
		raw = append(raw, ranked{c.Projection{ID: e.ID, Body: e.Body, EvidenceIDs: []c.Evidence{ref}}, e.SourceSeq, score(e.Body)})
	}
	for _, v := range sample.Derived {
		if v.Access != a || v.Status != c.Active || len(v.EvidenceIDs) == 0 {
			continue
		}
		var seq int64
		for _, ref := range v.EvidenceIDs {
			if refs[ref] == 0 {
				return EvalPair{}, c.ErrConflict
			}
			seq = max(seq, refs[ref])
		}
		derived = append(derived, ranked{v.Projection, seq, score(v.Body)})
	}
	order := func(x, y ranked) int {
		return cmp.Or(cmp.Compare(y.score, x.score), cmp.Compare(y.seq, x.seq), cmp.Compare(x.ID, y.ID), cmp.Compare(x.Body, y.Body))
	}
	slices.SortFunc(raw, order)
	slices.SortFunc(derived, order)
	render := func(items []ranked) string {
		var result string
		seen := map[string]bool{}
		for _, v := range items {
			if slices.ContainsFunc(v.EvidenceIDs, func(e c.Evidence) bool { return seen[e.ID] }) {
				continue
			}
			next := strings.TrimSpace(result + "\n" + v.Body)
			if cc.EstimateTokens(next) > budget {
				continue
			}
			result = next
			for _, ref := range v.EvidenceIDs {
				seen[ref.ID] = true
			}
		}
		return result
	}
	pair := EvalPair{render(raw), render(append(derived, raw...))}
	if len(raw) > 0 && pair.G0 == "" {
		return EvalPair{}, c.ErrInputBudget
	}
	return pair, nil
}
