package memory

import (
	"cmp"
	"context"
	"sort"
	"time"

	"RaiseMyFish/internal/core/event"
)

// PinnedFact 是上下文必须直出的结构化事实。
type PinnedFact struct {
	Kind      string      `json:"kind"`
	OwnerID   string      `json:"owner_id"`
	Text      string      `json:"text"`
	SourceID  string      `json:"source_id"`
	Authority Authority   `json:"authority"`
	Scope     event.Scope `json:"scope"`
	ExpiresAt *time.Time  `json:"expires_at,omitempty"`
}

// BriefItem 是 MemoryBrief 中的一条可解释条目。
type BriefItem struct {
	At         time.Time   `json:"at"`
	Subject    string      `json:"subject"`
	Score      float64     `json:"score"`
	Text       string      `json:"text"`
	Authority  Authority   `json:"authority"`
	Scope      event.Scope `json:"scope"`
	SourceID   string      `json:"source_id"`
	Kind       string      `json:"kind"`
	Confidence float64     `json:"confidence"`
}

// Brief 是统一记忆门面输出。
type Brief struct {
	Items          []BriefItem    `json:"items"`
	Summaries      []BriefSummary `json:"summaries,omitempty"`
	Degraded       bool           `json:"degraded"`
	DegradedReason string         `json:"degraded_reason,omitempty"`
}

// BriefSummary 是进入 MemoryBrief 的最近摘要。
type BriefSummary struct {
	ID         string      `json:"id"`
	Resolution string      `json:"resolution"`
	Text       string      `json:"text"`
	Scope      event.Scope `json:"scope"`
	From       time.Time   `json:"from"`
	To         time.Time   `json:"to"`
}

// BuildBrief 合并结构化 pins 与检索结果；检索失败时降级但保留结构化事实。
func BuildBrief(ctx context.Context, repo Repository, pins []PinnedFact, q Query, limit int) (Brief, error) {
	if limit <= 0 {
		limit = 10
	}
	out := Brief{Items: make([]BriefItem, 0, limit)}
	for _, p := range pins {
		if p.Text == "" || !event.Visible(p.Scope, p.OwnerID, q.Audience) {
			continue
		}
		auth := p.Authority
		if !auth.Valid() {
			auth = AuthoritySelfLedger
		}
		out.Items = append(out.Items, BriefItem{
			Text: p.Text, Authority: auth, Scope: p.Scope, SourceID: p.SourceID,
			Kind: p.Kind, Confidence: 1, Subject: p.OwnerID, At: q.Now,
		})
	}
	pinned := len(out.Items)
	if repo != nil {
		scored, err := repo.Search(ctx, q)
		if err != nil {
			out.Degraded = true
			out.DegradedReason = "记忆检索不可用，保留结构化事实"
		} else {
			for _, s := range scored {
				if !event.Visible(s.Item.Scope, s.Item.OwnerID, q.Audience) {
					continue
				}
				text := s.Item.Content
				if s.Item.Kind == KindClaim || s.Item.Authority == AuthorityClaim {
					text = "（未核实，可能只是听说）" + text
				}
				out.Items = append(out.Items, BriefItem{
					Subject: s.Item.OwnerID, At: cmp.Or(s.Item.ValidFrom, s.Item.CreatedAt), Score: s.Score,
					Text: text, Authority: s.Item.Authority, Scope: s.Item.Scope,
					SourceID: s.Item.ID, Kind: string(s.Item.Kind), Confidence: s.Item.Confidence,
				})
			}
		}
	}
	// 结构化事实独立保留。权威每级加 0.02 分，仅调整接近的检索结果。
	hits := out.Items[pinned:]
	rank := func(item BriefItem) float64 { return item.Score - 0.02*float64(item.Authority.Rank()) }
	sort.SliceStable(hits, func(i, j int) bool { return rank(hits[i]) > rank(hits[j]) })
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
	}
	return out, nil
}
