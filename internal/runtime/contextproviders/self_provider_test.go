package contextproviders

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
)

func TestSelfProviderInternalPresenceReasonIsolation(t *testing.T) {
	const (
		internalReason = "SYNTH_SELF_PROVIDER_INTERNAL_MARKER"
		publicReason   = "SYNTH_SELF_PROVIDER_PUBLIC"
		ownerID        = "synth-owner-1"
	)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	end := now.Add(-1 * time.Hour)
	store := inmem.New()
	store.DB.SetNow(func() time.Time { return now })
	if _, err := store.Self.RecordGap(ctx, self.PresenceInterval{
		Online: false, StartedAt: now.Add(-4 * time.Hour), LastSeenAt: end, EndedAt: &end,
		ReasonCode: "owner_injected", ReasonText: internalReason, PublicText: publicReason,
		Source: "test", Confidence: 1, CreatedAt: end,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Self.OpenPresence(ctx, self.PresenceInterval{
		Online: true, StartedAt: end, LastSeenAt: now,
		ReasonCode: "resumed", ReasonText: internalReason, PublicText: publicReason,
		Source: "test", Confidence: 1, CreatedAt: end,
	}); err != nil {
		t.Fatal(err)
	}

	provider := selfProvider{dep: Deps{SelfID: "fish", Self: store.Self, Now: func() time.Time { return now }}}
	cases := []struct {
		name        string
		audience    event.Audience
		wantVisible bool
	}{
		{
			name:        "public_live",
			audience:    event.Audience{Channel: event.ChannelLive, ThreadID: "live:1", ActorID: ownerID, Private: false},
			wantVisible: false,
		},
		{
			name:        "normal_dm",
			audience:    event.Audience{Channel: event.ChannelDM, ThreadID: "dm:fish:u-other", ActorID: "u-other", Private: true},
			wantVisible: false,
		},
		{
			name:        "owner_dm",
			audience:    event.Audience{Channel: event.ChannelDM, ThreadID: "dm:fish:" + ownerID, ActorID: ownerID, Private: true},
			wantVisible: true,
		},
		{
			name:        "background_shared",
			audience:    event.Audience{Channel: event.ChannelSystem, ThreadID: "sys:shared", ActorID: ownerID, Private: true},
			wantVisible: false,
		},
		{
			name:        "authorized_operator",
			audience:    event.Audience{Channel: event.ChannelOperator, ThreadID: "op:panel"},
			wantVisible: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sc := scene.New(scene.Thread{ID: tc.audience.ThreadID, Kind: scene.KindRoom, Channel: tc.audience.Channel, CreatedAt: now})
			data, err := provider.Provide(ctx, corecontext.Request{
				ThreadID: tc.audience.ThreadID,
				Scene:    sc,
				Audience: tc.audience,
				OwnerIDs: []string{ownerID},
				Now:      now,
			})
			if err != nil {
				t.Fatal(err)
			}
			card, ok := data.Payload.(corecontext.SelfCard)
			if !ok {
				t.Fatalf("Payload 类型不是 SelfCard：%T", data.Payload)
			}
			if card.Gap == nil || card.Gap.PublicText != publicReason {
				t.Fatalf("公开原因应始终保留：%+v", card.Gap)
			}
			if tc.wantVisible {
				if card.Gap.InternalText != internalReason {
					t.Fatalf("应可见 Gap.InternalText，实际 %q", card.Gap.InternalText)
				}
				if !strings.Contains(data.Text, internalReason) {
					t.Fatalf("渲染文本应包含内部原因：\n%s", data.Text)
				}
			} else {
				if card.Gap.InternalText != "" {
					t.Fatalf("不得暴露 Gap.InternalText，实际 %q", card.Gap.InternalText)
				}
				if card.Presence.ReasonText != "" {
					t.Fatalf("不得暴露 Presence.ReasonText，实际 %q", card.Presence.ReasonText)
				}
				if strings.Contains(data.Text, internalReason) {
					t.Fatalf("渲染文本不得包含内部原因：\n%s", data.Text)
				}
			}
		})
	}
}

func TestS4ColdStart(t *testing.T) {
	now := time.Now()
	b := inmem.New()
	_, err := b.Self.OpenPresence(t.Context(), self.PresenceInterval{Online: true, StartedAt: now.Add(-3 * time.Minute), LastSeenAt: now, Source: "test", CreatedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	d, err := (selfProvider{dep: Deps{Self: b.Self}}).Provide(t.Context(), corecontext.Request{Now: now})
	if err != nil || !strings.Contains(d.Text, "本次上线") || !strings.Contains(d.Text, "已持续在线3分钟") || !strings.Contains(d.Text, "切勿说一直在线") {
		t.Fatal(d.Text, err)
	}
}

type billingReader struct{}

func (billingReader) RuntimeView(context.Context, self.RuntimePerceptionQuery) self.RuntimePerceptionView {
	return self.RuntimePerceptionView{Billing: self.Billing{Status: "available", Balance: "12.34", Currency: "CNY"}}
}
func TestS4BillingPublic(t *testing.T) {
	b := inmem.New()
	p := selfProvider{dep: Deps{Self: b.Self, SelfPerception: billingReader{}}}
	for _, a := range []event.Audience{{Channel: event.ChannelQQ}, {Channel: event.ChannelLive}, {Channel: event.ChannelQQ, Private: true}} {
		d, err := p.Provide(t.Context(), corecontext.Request{Now: time.Now(), Audience: a})
		if err != nil || !strings.Contains(d.Text, "12.34 CNY") {
			t.Fatal(d.Text, err)
		}
	}
}
