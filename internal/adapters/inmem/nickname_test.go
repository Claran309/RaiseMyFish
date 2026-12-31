package inmem

import (
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"context"
	"testing"
)

func TestW1Nickname(t *testing.T) {
	events := New().EventLog
	repo, ok := any(events).(interface {
		PublicNamesake(context.Context, person.Account, string) (bool, error)
		DenyNamesake(context.Context, person.Account, string) error
	})
	if !ok {
		t.Fatal("缺少昵称排除存储")
	}
	ctx := t.Context()
	a := person.Account{Channel: event.ChannelQQ, ExternalUserID: "fixture-peer"}
	name := "合成同名"
	check := func(want bool) {
		t.Helper()
		got, err := repo.PublicNamesake(ctx, a, name)
		if err != nil || got != want {
			t.Fatalf("同名结果 %t %v", got, err)
		}
	}
	for _, scope := range []event.Scope{event.ScopeUserPrivate, event.ScopeSystem, event.ScopeRoom, event.ScopePublic} {
		ev := event.Event{ActorID: "synthetic-other", ActorName: name, Kind: event.KindMessage, Scope: scope, ThreadID: "fixture-" + string(scope), Channel: event.ChannelLive, Text: "合成内容"}
		if _, err := events.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
		check(scope == event.ScopePublic)
	}
	if got, err := repo.PublicNamesake(ctx, person.Account{Channel: event.ChannelComment, ExternalUserID: "other"}, name); err != nil || got {
		t.Fatal("同平台误认", err)
	}
	for range 2 {
		if err := repo.DenyNamesake(ctx, a, name); err != nil {
			t.Fatal(err)
		}
	}
	check(false)
	a.ExternalUserID = "fixture-another"
	check(true)

}
