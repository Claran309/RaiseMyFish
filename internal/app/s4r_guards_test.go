package app

import (
	"context"
	"errors"
	"testing"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/shadowcog"
)

type uncovered struct{ shadowcog.Store }

func (uncovered) Covered(context.Context, event.Event) (bool, error) { return false, nil }
func TestS4RSpeaker(t *testing.T) {
	s := inmem.NewShadowStore()
	a := &App{Stores: Stores{Experiences: s}}
	for _, acc := range []person.Account{{Channel: event.ChannelSystem, ExternalUserID: "internal"}, {Channel: event.ChannelQQ, ExternalUserID: "system:self"}, {Channel: "invalid", ExternalUserID: "internal"}} {
		if err := a.ensureSpeaker(t.Context(), acc); err != nil {
			t.Error(err)
		}
		if _, found, err := s.LookupIdentity(t.Context(), acc); found || err != nil {
			t.Error(acc, found, err)
		}
		if covered, err := (speakerShadow{Store: uncovered{}, app: a}).Covered(t.Context(), event.Event{Channel: acc.Channel, ActorID: acc.ExternalUserID, Kind: event.KindMessage}); !covered || err != nil {
			t.Error("未跳过", acc, err)
		}
	}
}
func TestS4RMicro(t *testing.T) {
	ctx := t.Context()
	s := inmem.NewShadowStore()
	s.SetCrossChannelMode("shared_all")
	a := &App{Stores: Stores{Experiences: s}, Embedder: &fakeEmbedder{}}
	e := event.Event{ID: "source", ActorID: "peer", ThreadID: "qq:fish:private:peer", Channel: event.ChannelQQ, Scope: event.ScopeUserPrivate, Source: "onebot", Kind: event.KindMessage, Text: "我喜欢喝茉莉茶"}
	if _, err := a.extractMicroStage(ctx, []event.Event{e}); err != nil {
		t.Error("未授权来源", err)
	}
	if _, err := s.ResolveOrCreate(ctx, person.Account{Channel: e.Channel, ExternalUserID: e.ActorID}); err != nil {
		t.Fatal(err)
	}
	u, _, err := memoryWriter(ctx, s, e)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.UpsertCoreMemory(ctx, u, memory.CoreMemoryInput{WriteKey: "manual", SourceEventID: "manual", CanonicalKey: "tea", Summary: "我喜欢喝 茉莉茶。", Origin: "user_told"}); err != nil {
		t.Fatal(err)
	}
	for _, quote := range []string{"我喜欢喝咖啡", "我喜欢喝茉莉茶", "喜欢喝茉莉茶"} {
		a.Reasoner = s4Model{output: `{"key":"饮品","quote":"` + quote + `"}`}
		if err := a.extractMicro(ctx, []event.Event{e}); err != nil {
			t.Error(quote, err)
		}
	}
	rows, err := s.ListCoreMemory(ctx, u, 32)
	if err != nil || len(rows) != 1 || rows[0].Origin != "user_told" {
		t.Error("重复或捏造", rows, err)
	}
	if err := a.extractMicro(ctx, nil); err != nil {
		t.Error(err)
	}
}

func TestS4RLocalReply(t *testing.T) {
	db := inmem.New()
	a := App{Stores: Stores{Events: db.EventLog}}
	e := event.Event{ID: "qq:42:7", ActorID: "a", Channel: event.ChannelQQ, Kind: event.KindMessage, Scope: event.ScopeRoom, ThreadID: "qq:group:3", Text: "原文", Payload: []byte(`{"images":["https://example.test/a"]}`)}
	if _, err := db.EventLog.Append(t.Context(), e); err != nil {
		t.Fatal(err)
	}
	next := event.Event{ActorID: "b", Channel: e.Channel, Scope: e.Scope, ThreadID: e.ThreadID, ReplyTo: e.ID}
	orig, err := a.LookupQQReply(t.Context(), next)
	if err != nil || orig.ActorID != "a" || orig.Text != e.Text || string(orig.Payload) != string(e.Payload) {
		t.Fatal(orig, err)
	}
	next.ThreadID = "qq:group:4"
	if _, err = a.LookupQQReply(t.Context(), next); !errors.Is(err, event.ErrNotFound) {
		t.Fatal("跨群引用", err)
	}
}

func TestS4RFactBoundaries(t *testing.T) {
	if sameMicroFact("我不喜欢喝茶", "我喜欢喝茶") || sameMicroFact("我有两条鱼", "我有两条鱼和一只猫") {
		t.Fatal("不应把差异事实合并")
	}
	if microQuote("我不喜欢喝茶", "喜欢喝茶") != "" {
		t.Fatal("不能截掉否定词")
	}
}
