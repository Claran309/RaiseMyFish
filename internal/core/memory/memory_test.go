package memory

import (
	"context"
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestBuildBriefKeepsPinnedFactsWhenSearchFails(t *testing.T) {
	now := time.Now().UTC()
	brief, err := BuildBrief(t.Context(), failingRepo{}, []PinnedFact{
		{Kind: "alias", OwnerID: "u1", Text: "u1 希望被叫 A", SourceID: "e1",
			Authority: AuthoritySelfLedger, Scope: event.ScopeRoom},
	}, Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "r1"},
		ThreadID: "r1", Now: now,
	}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !brief.Degraded || len(brief.Items) != 1 || brief.Items[0].Text == "" {
		t.Fatalf("向量故障时必须保留结构化称呼：%+v", brief)
	}
}

func TestScopeVisibilityInBrief(t *testing.T) {
	brief, err := BuildBrief(t.Context(), nil, []PinnedFact{
		{Kind: "fact", OwnerID: "u1", Text: "私密内容", SourceID: "m1",
			Authority: AuthorityFact, Scope: event.ScopeUserPrivate},
	}, Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "r1"},
		ThreadID: "r1",
	}, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(brief.Items) != 0 {
		t.Fatalf("公开上下文不得读到私密事实：%+v", brief)
	}
}

func TestDecayHourlySweepMatchesHalfLife(t *testing.T) {
	start := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	item := Item{
		ID:         "m-pref",
		Kind:       KindPreference,
		Scope:      event.ScopeRoom,
		Importance: 0.5,
		Strength:   1.0,
		Status:     StatusActive,
		CreatedAt:  start,
		UpdatedAt:  start,
	}
	cur := item
	for h := 1; h <= 24; h++ {
		cur = ApplyForgetting(cur, start.Add(time.Duration(h)*time.Hour))
	}
	if cur.Status != StatusActive {
		t.Fatalf("每小时 Sweep 24 次后 30 天半衰期偏好不应被归档：status=%s strength=%.4f", cur.Status, cur.Strength)
	}
	if cur.Strength < 0.95 || cur.Strength > 0.98 {
		t.Fatalf("24 小时衰减强度不符合有效半衰期预期：%.4f", cur.Strength)
	}
	// 长期不访问（超过 4 个有效半衰期）才进入归档。
	old := ApplyForgetting(item, start.Add(100*24*time.Hour))
	if old.Status != StatusArchived {
		t.Fatalf("100 天未访问的普通偏好应被归档：status=%s strength=%.4f", old.Status, old.Strength)
	}
}

type failingRepo struct{}

func (failingRepo) Upsert(context.Context, Item) (Item, error) { return Item{}, nil }
func (failingRepo) Get(context.Context, string) (Item, error)  { return Item{}, ErrNotFound }
func (failingRepo) Search(context.Context, Query) ([]Scored, error) {
	return nil, errors.New("向量索引不可用")
}
func (failingRepo) Archive(context.Context, string, time.Time) error     { return nil }
func (failingRepo) Touch(context.Context, []string, time.Time) error     { return nil }
func (failingRepo) SaveEvidence(context.Context, []Evidence) error       { return nil }
func (failingRepo) Evidence(context.Context, string) ([]Evidence, error) { return nil, nil }
func (failingRepo) SaveSummary(context.Context, Summary) error           { return nil }
func (failingRepo) LatestSummaries(context.Context, string, string, int) ([]Summary, error) {
	return nil, nil
}
func (failingRepo) SaveLink(context.Context, Link) error               { return nil }
func (failingRepo) Links(context.Context, string, int) ([]Link, error) { return nil, nil }
func (failingRepo) Sweep(context.Context, time.Time, int) (int, error) { return 0, nil }

type rankedRepo struct{ failingRepo }

func (rankedRepo) Search(context.Context, Query) ([]Scored, error) {
	return []Scored{
		{Item: Item{ID: "weak", Content: "弱", Authority: AuthorityFact, Scope: event.ScopeRoom}, Score: .1},
		{Item: Item{ID: "strong", Content: "强", Authority: AuthorityEpisode, Scope: event.ScopeRoom}, Score: .9},
	}, nil
}
func TestBriefRanksBeforeLimit(t *testing.T) {
	b, err := BuildBrief(t.Context(), rankedRepo{}, nil, Query{Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "room"}}, 1)
	if err != nil || len(b.Items) != 1 || b.Items[0].SourceID != "strong" {
		t.Fatalf("%+v %v", b, err)
	}
}
