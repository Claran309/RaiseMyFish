package postgres

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
)

func TestMemoryFiniteChineseFusion(t *testing.T) {
	ctx := t.Context()
	store := integrationStore(t)
	defer store.Close()
	now := time.Now().UTC()
	thread := fmt.Sprintf("fusion-%d", now.UnixNano())
	vec, zero := make([]float32, 1024), make([]float32, 1024)
	vec[0] = 1
	put := func(id, content string, v []float32, scope event.Scope) {
		key := thread + id
		_, err := store.Memory.Upsert(ctx, memory.Item{ID: key, Kind: memory.KindFact, Scope: scope,
			OwnerID: "other", ThreadID: thread, Content: content, ContentHash: key, Embedding: v, EmbeddingModel: "test",
			Authority: memory.AuthorityFact, Importance: 0.5, Confidence: 1, Strength: 1, ValidFrom: now, Status: memory.StatusActive})
		if err != nil {
			t.Fatal(err)
		}
	}
	put("semantic", "山间星空", vec, event.ScopeRoom)
	put("hidden", "海岛", vec, event.ScopeUserPrivate)
	for i := range 45 {
		var v []float32
		if i%2 == 0 {
			v = zero
		}
		put(fmt.Sprint(i), fmt.Sprintf("海岛旅行%d", i), v, event.ScopeRoom)
	}
	q := memory.Query{ThreadID: thread, Audience: event.Audience{ThreadID: thread, Channel: event.ChannelLive, ActorID: "reader"}, Text: "海岛", Embedding: vec, Limit: 1, Now: now}
	search := func() []memory.Scored {
		rows, err := store.Memory.Search(ctx, q)
		if err != nil || len(rows) == 0 {
			t.Fatalf("检索失败 %v", err)
		}
		for _, r := range rows {
			if !strings.HasPrefix(r.Item.ID, thread) {
				continue
			}
			if math.IsNaN(r.Score) || math.IsInf(r.Score, 0) || math.IsNaN(r.Vector) || r.Item.ID == thread+"hidden" || ((r.Item.ID != thread+"semantic" || q.Embedding[0] == 0) && r.Vector != 0) {
				t.Fatalf("非法结果 %s %v %v", r.Item.ID, r.Vector, r.Score)
			}
		}
		return rows
	}
	if search()[0].Item.ID != thread+"semantic" {
		t.Error("语义命中被文本候选挤出")
	}
	q.Limit = 60
	count := 0
	for _, hit := range search() {
		if strings.HasPrefix(hit.Item.ID, thread) {
			count++
		}
	}
	if count != 46 {
		t.Error("缺少候选")
	}
	q.Embedding = zero
	q.Text = "无关 海岛"
	if search()[0].Text < 0.9 {
		t.Error("中文关键词子串未命中")
	}
	q.Text = "%_"
	if search()[0].Text != 0 {
		t.Error("通配符不应匹配普通文本")
	}
}

func TestMemoryPublicAndRoomThreads(t *testing.T) {
	ctx := t.Context()
	store := integrationStore(t)
	defer store.Close()
	now := time.Now().UTC()
	prefix := fmt.Sprintf("pub-%d-", now.UnixNano())
	here, there := prefix+"here", prefix+"there"
	for _, row := range []struct {
		id, thread string
		scope      event.Scope
	}{
		{"global", "", event.ScopePublic},
		{"shared", here, event.ScopeRoom},
		{"public", there, event.ScopePublic},
		{"room", there, event.ScopeRoom},
		{"other", here, event.ScopeUserPrivate},
		{"system", here, event.ScopeSystem},
	} {
		key := prefix + row.id
		_, err := store.Memory.Upsert(ctx, memory.Item{ID: key, Kind: memory.KindFact, Scope: row.scope, OwnerID: "other", ThreadID: row.thread, Content: prefix, ContentHash: key, Authority: memory.AuthorityFact, ValidFrom: now})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		thread          string
		private, public bool
	}{
		{"", false, true}, {here, false, true}, {there, false, true}, {here, true, true},
	} {
		a := event.Audience{Channel: event.ChannelLive, ThreadID: here, ActorID: "reader", Private: tc.private}
		if tc.private {
			a.Channel = event.ChannelDM
		}
		rows, err := store.Memory.Search(ctx, memory.Query{ThreadID: tc.thread, Audience: a, Text: prefix, Now: now, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		seen := map[string]bool{}
		for _, row := range rows {
			if id, ok := strings.CutPrefix(row.Item.ID, prefix); ok {
				seen[id] = true
			}
		}
		if seen["shared"] != (!tc.private && tc.thread != there) || !seen["global"] || seen["public"] != tc.public || seen["room"] || seen["other"] || seen["system"] {
			t.Errorf("%+v %v", tc, seen)
		}
	}
}

func TestVerifiedRoomSearch(t *testing.T) {
	store := integrationStore(t)
	defer store.Close()
	now := time.Now().UTC()
	prefix := fmt.Sprintf("verified-%d-", now.UnixNano())
	for _, owner := range []string{"reader", "other", "collision"} {
		key := prefix + owner
		thread := "qq:self:group:fixture"
		if owner == "collision" {
			thread = "live:fixture"
			owner = "reader"
		}
		_, err := store.Memory.Upsert(t.Context(), memory.Item{ID: key, Kind: memory.KindFact, Scope: event.ScopeRoom, OwnerID: owner, ThreadID: thread, Content: prefix, ContentHash: key, Authority: memory.AuthorityFact, ValidFrom: now})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, verified := range []bool{false, true} {
		a := event.Audience{Channel: event.ChannelQQ, Private: true, PrivateVerified: verified, ActorID: "reader", ThreadID: "qq:self:private:reader"}
		rows, err := store.Memory.Search(t.Context(), memory.Query{ThreadID: a.ThreadID, Audience: a, Text: prefix, Now: now, Limit: 20})
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, v := range rows {
			if v.Item.ID == prefix+"other" || v.Item.ID == prefix+"collision" {
				t.Fatal("跨人泄露")
			}
			found = found || v.Item.ID == prefix+"reader"
		}
		if found != verified {
			t.Fatal(verified, found)
		}
	}
}
