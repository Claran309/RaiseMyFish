package shadowcog

import (
	"context"
	"slices"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/person"
)

type Comparison struct {
	Main      int      `json:"main_view_tokens"`
	Drill     int      `json:"episode_drilldown_tokens"`
	Saved     int      `json:"dedup_saved_tokens"`
	Truncated int      `json:"truncated"`
	Count     int      `json:"sample_count"`
	P50       *float64 `json:"p50_ms"`
	P95       *float64 `json:"p95_ms"`
}

type window struct {
	data   [200]float64
	cursor int
	last   Comparison
}

func (v *window) add(result Comparison, d time.Duration) {
	result.Count = min(v.last.Count+1, len(v.data))
	v.data[v.cursor] = float64(d) / float64(time.Millisecond)
	v.cursor = (v.cursor + 1) % len(v.data)
	v.last = result
}
func (w *Consumer) Compare() Comparison {
	if w == nil {
		return Comparison{}
	}
	w.mu.RLock()
	v := w.samples
	w.mu.RUnlock()
	res := v.last
	if res.Count > 0 {
		times := v.data[:res.Count]
		slices.Sort(times)
		res.P50 = &times[(50*res.Count-1)/100]
		res.P95 = &times[(95*res.Count-1)/100]
	}
	return res
}

// 复合摘要不能按证据安全拆分，任何重叠均保守舍弃整条。
func compile(main, episodes []c.Projection, budget int) Comparison {
	seen := make(map[string]bool)
	var out Comparison
	add := func(items []c.Projection, total *int) {
		for _, item := range items {
			n := cc.EstimateTokens(item.Body)
			if slices.ContainsFunc(item.EvidenceIDs, func(e c.Evidence) bool { return seen[e.ID] }) {
				out.Saved += n
				continue
			}
			if n > budget || len(item.EvidenceIDs) == 0 {
				out.Truncated++
				continue
			}
			budget -= n
			*total += n
			for _, e := range item.EvidenceIDs {
				seen[e.ID] = true
			}
		}
	}
	add(main, &out.Main)
	add(episodes, &out.Drill)
	return out
}

func (w *Consumer) sample(ctx context.Context, u person.Audience, drill bool) {
	start := time.Now()
	q, cancel := context.WithTimeout(ctx, w.query)
	defer cancel()
	const limit = 50
	main, err := w.store.Views(q, u, true, limit+1)
	if err != nil {
		return
	}
	var episodes []c.Projection
	if drill {
		episodes, err = w.store.Views(q, u, false, limit+1)
		if err != nil {
			return
		}
	}
	res := compile(main[:min(len(main), limit)], episodes[:min(len(episodes), limit)], w.budget)
	res.Truncated += max(0, len(main)-limit) + max(0, len(episodes)-limit)
	elapsed := time.Since(start)
	w.mu.Lock()
	w.samples.add(res, elapsed)
	w.mu.Unlock()
	if w.metrics != nil {
		w.metrics.Observe("shadow_compare", elapsed)
	}
}
