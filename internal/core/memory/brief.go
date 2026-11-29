package memory

import (
	"context"
	"sort"
	"strings"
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

// SummaryReader 是仓储的可选摘要读取能力。
type SummaryReader interface {
	LatestSummaries(context.Context, string, string, int) ([]Summary, error)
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
			Kind: p.Kind, Confidence: 1,
		})
	}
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
					Text: text, Authority: s.Item.Authority, Scope: s.Item.Scope,
					SourceID: s.Item.ID, Kind: string(s.Item.Kind), Confidence: s.Item.Confidence,
				})
			}
		}
		if summaries, ok := repo.(SummaryReader); ok {
			recent, err := summaries.LatestSummaries(ctx, q.ThreadID, "", 3)
			if err != nil {
				out.Degraded = true
				out.DegradedReason = "摘要读取不可用；保留结构化事实"
			} else {
				for _, summary := range recent {
					if !event.Visible(summary.Scope, summary.OwnerID, q.Audience) || strings.TrimSpace(summary.Text) == "" {
						continue
					}
					out.Summaries = append(out.Summaries, BriefSummary{
						ID: summary.ID, Resolution: summary.Resolution, Text: summary.Text,
						Scope: summary.Scope, From: summary.From, To: summary.To,
					})
					out.Items = append(out.Items, BriefItem{
						Text: summary.Text, Authority: AuthorityEpisode, Scope: summary.Scope,
						SourceID: summary.ID, Kind: "summary", Confidence: 0.8,
					})
				}
			}
		}
	}
	sort.SliceStable(out.Items, func(i, j int) bool {
		return out.Items[i].Authority.Rank() < out.Items[j].Authority.Rank()
	})
	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
	}
	return out, nil
}
