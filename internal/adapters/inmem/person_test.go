package inmem

import (
	"context"
	"testing"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/person"
)

func TestRecallCoreMemoryVisibility(t *testing.T) {
	s := NewShadowStore()
	reader, ok := any(s).(interface {
		RecallCoreMemory(context.Context, person.Audience, c.RecallQuery) ([]memory.CoreMemoryIndex, error)
	})
	if !ok {
		t.Fatal("未实现核心记忆召回")
	}
	ctx := t.Context()
	if err := s.BindOwnerIdentities(ctx, event.ChannelQQ, []string{"peer"}); err != nil {
		t.Fatal(err)
	}
	u := person.Audience{Account: person.Account{Channel: event.ChannelQQ, ExternalUserID: "peer"}, ThreadID: "qq:test:private:peer", PersonID: person.OwnerID, IsPrivate: true, AllowPrivateChannel: true}
	vec := make([]float32, c.ExperienceEmbeddingDim)
	vec[0] = 1
	in := memory.CoreMemoryInput{SourceEventID: "source", CanonicalKey: "tea", Summary: "茉莉茶", Embedding: vec}
	if _, err := s.UpsertCoreMemory(ctx, u, in); err != nil {
		t.Fatal(err)
	}
	for _, q := range []c.RecallQuery{{Query: "茉莉"}, {Embedding: vec}} {
		rows, err := reader.RecallCoreMemory(ctx, u, q)
		if err != nil || len(rows) != 1 || rows[0].Summary != in.Summary || rows[0].Embedding != nil || rows[0].SourceEventID != "" {
			t.Fatalf("召回或裁剪错误: %v", err)
		}
		room := person.Audience{Account: u.Account, ThreadID: "qq:group:public"}
		if rows, err := reader.RecallCoreMemory(ctx, room, q); err != nil || len(rows) != 0 {
			t.Fatalf("公开群隔离失败: %v", err)
		}
	}
	for _, q := range []c.RecallQuery{{Query: "咖啡"}, {Query: "茉莉", PersonID: "other"}, {Query: "茉莉", TimeWindowHours: 1, Now: time.Now().Add(2 * time.Hour)}} {
		if rows, err := reader.RecallCoreMemory(ctx, u, q); err != nil || len(rows) != 0 {
			t.Fatalf("过滤失败: %v", err)
		}
	}
}

func TestCoreErasureAtRest(t *testing.T) {
	s := NewShadowStore()
	ctx := t.Context()
	if err := s.EnsureOwnerPrivateTrust(ctx, event.ChannelQQ, []string{"core-source"}); err != nil {
		t.Fatal(err)
	}
	v, err := s.ResolveOrCreate(ctx, person.Account{Channel: event.ChannelQQ, ExternalUserID: "core-source"})
	if err != nil {
		t.Fatal(err)
	}
	u := person.Audience{Account: v.Account, ThreadID: "qq:test:private:core-source", PersonID: v.PersonID, IsPrivate: true, AllowPrivateChannel: true}
	in := memory.CoreMemoryInput{SourceEventID: "core-source-event", CanonicalKey: "topic", Summary: "合成摘要", Embedding: make([]float32, 1024)}
	in.Embedding[0] = 1
	for range 2 {
		if _, err := s.UpsertCoreMemory(ctx, u, in); err != nil {
			t.Fatal(err)
		}
	}
	if len(s.core) != 2 || len(s.core[0].Embedding) != 1024 || s.core[0].Status != "superseded" {
		t.Fatal("缺少历史版本")
	}
	if err := s.ApplyTombstone(ctx, c.RedactionTombstone{SourceEventID: in.SourceEventID, OperatorID: person.OwnerID, Operation: c.PrivacyDelete, Reason: c.PrivacyRequest, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	for _, row := range s.core {
		if row.original != v.Account || row.bindingVersion != v.Version || row.Summary != "" || row.Embedding != nil || row.Status != "redacted" || row.ValidUntil == nil {
			t.Fatal("记忆归属错误或存在残留")
		}
	}
}

func TestShadowErasureAtRest(t *testing.T) {
	s := NewShadowStore()
	ctx := t.Context()
	v, err := s.ResolveOrCreate(ctx, person.Account{Channel: event.ChannelQQ, ExternalUserID: "synthetic"})
	if err != nil {
		t.Fatal(err)
	}
	p := c.Projection{ID: "view", Status: c.Active, Access: person.Access{Scope: event.ScopePublic}, Body: "旧摘要"}
	for i, id := range []string{"first", "second"} {
		e := c.ExperienceEvent{ID: id, SourceEventID: id, SourceSeq: int64(i + 1), Original: v.Account, PersonID: v.PersonID, BindingVersion: v.Version, Access: p.Access, Status: c.Active, Body: "合成原文", EventAuthenticity: c.RecordedInbound, SourceType: c.UserClaim, ClaimVeracity: c.UnverifiedClaim}
		if err := s.RecordExperience(ctx, e); err != nil {
			t.Fatal(err)
		}
		p.EvidenceIDs = append(p.EvidenceIDs, c.Evidence{ID: id, BindingVersion: v.Version})
	}
	if err := s.UpsertEpisode(ctx, c.ParentEpisode{Projection: p}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertUnit(ctx, c.CognitionUnit{Projection: p, Kind: c.EpisodicNote}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		if err := s.ApplyTombstone(ctx, c.RedactionTombstone{SourceEventID: id, Operation: c.PrivacyDelete, OperatorID: person.OwnerID, At: time.Unix(1, 0), Reason: c.PrivacyRequest}); err != nil {
			t.Fatal(err)
		}
		if s.experiences[id].Body != "" || s.experiences[id].Status != c.Redacted || len(s.reverse[id]) != 0 {
			t.Fatal("影子经历或索引残留")
		}
		for _, v := range s.views {
			if v.Body != "" {
				t.Fatal("派生正文仍在存储中")
			}
		}
	}
}

func TestBindOwnerIdentities(t *testing.T) {
	s := NewShadowStore()
	ctx := t.Context()
	for _, ch := range []event.Channel{event.ChannelQQ, event.ChannelDM, event.ChannelComment, event.ChannelLive} {
		a := person.Account{Channel: ch, ExternalUserID: "legacy"}
		old, err := s.ResolveOrCreate(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := s.BindOwnerIdentities(ctx, ch, []string{" legacy ", "fresh", ""}); err != nil {
				t.Fatal(err)
			}
			for _, uid := range []string{"legacy", "fresh", "ordinary"} {
				a.ExternalUserID = uid
				v, err := s.ResolveOrCreate(ctx, a)
				if err != nil {
					t.Fatal(err)
				}
				owner := uid != "ordinary"
				if (v.PersonID == person.OwnerID) != owner || v.AllowPrivateChannel != (owner && (ch == event.ChannelQQ || ch == event.ChannelDM)) || uid == "legacy" && v.Version != old.Version+1 || uid != "legacy" && v.Version != 1 {
					t.Fatal(v)
				}
				again, err := s.ResolveOrCreate(ctx, a)
				if err != nil || again != v {
					t.Fatal(again, err)
				}
			}
		}
	}
}

func TestS4SystemCore(t *testing.T) {
	s := NewShadowStore()
	ctx := t.Context()
	if err := s.BindOwnerIdentities(ctx, event.ChannelQQ, []string{"owner-fixture"}); err != nil {
		t.Fatal(err)
	}
	s.core = append(s.core, coreRecord{CoreMemoryIndex: memory.CoreMemoryIndex{CoreMemoryInput: memory.CoreMemoryInput{Scope: event.ScopeSystem, PersonID: person.OwnerID, OwnerPersonID: person.OwnerID, Summary: "系统哨兵"}, Status: "active"}})
	owner := person.Audience{Account: person.Account{Channel: event.ChannelQQ, ExternalUserID: "owner-fixture"}, PersonID: person.OwnerID, ThreadID: "qq:private:owner-fixture", IsPrivate: true, AllowPrivateChannel: true}
	forged := owner
	forged.ExternalUserID = "cold"
	group := owner
	group.ThreadID = "qq:group:fixture"
	group.IsPrivate = false
	for _, mode := range []string{"scheme_c", "shared_all"} {
		s.SetCrossChannelMode(mode)
		for _, u := range []person.Audience{owner, forged, group} {
			rows, err := s.ListCoreMemory(ctx, u, 8)
			if err != nil || (len(rows) > 0) != (u == owner) {
				t.Fatal(mode, u, rows, err)
			}
		}
	}
}
