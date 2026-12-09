package context

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
)

func TestCompilerBudgetAndManifest(t *testing.T) {
	now := time.Now().UTC()
	s := scene.New(scene.Thread{ID: "r1", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: now})
	compiler, err := NewCompiler([]Provider{
		ProviderFunc{Name: SectionPersona, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "人格", Items: []ItemRef{{Kind: "persona", ID: "p1"}}}, nil
		}},
		ProviderFunc{Name: SectionScene, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: "场景"}, nil
		}},
		ProviderFunc{Name: SectionRecent, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Text: strings.Repeat("很长的原文", 200)}, nil
		}},
	}, nil, 30, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	snap, err := compiler.Compile(context.Background(), Request{ThreadID: "r1", Scene: s, Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snap.Rendered, "人格核心") || snap.Budget.UsedTokens > 60 {
		t.Fatalf("预算/渲染异常：used=%d render=%s", snap.Budget.UsedTokens, snap.Rendered)
	}
	if snap.Manifest.SnapshotID == "" || len(snap.Manifest.Items) == 0 {
		t.Fatalf("manifest 缺少可回查信息：%+v", snap.Manifest)
	}
}

func TestCanReadInternalPresenceAudiencePolicy(t *testing.T) {
	owners := []string{"owner-1", " owner-2 "}
	cases := []struct {
		name string
		req  Request
		want bool
	}{
		{
			name: "public_live_viewer",
			req:  Request{Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:1", ActorID: "u-1"}, OwnerIDs: owners},
			want: false,
		},
		{
			name: "public_live_owner_denied",
			req:  Request{Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:1", ActorID: "owner-1"}, OwnerIDs: owners},
			want: false,
		},
		{
			name: "public_live_misconfigured_private_denied",
			req:  Request{Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:1", ActorID: "owner-1", Private: true}, OwnerIDs: owners},
			want: false,
		},
		{
			name: "public_comment_owner_denied",
			req:  Request{Audience: event.Audience{Channel: event.ChannelComment, ThreadID: "comment:1", ActorID: "owner-1", Private: true}, OwnerIDs: owners},
			want: false,
		},
		{
			name: "normal_dm_denied",
			req:  Request{Audience: event.Audience{Channel: event.ChannelDM, ThreadID: "dm:1", ActorID: "u-normal", Private: true}, OwnerIDs: owners},
			want: false,
		},
		{
			name: "normal_dm_substring_owner_denied",
			req:  Request{Audience: event.Audience{Channel: event.ChannelDM, ThreadID: "dm:1", ActorID: "owner-10", Private: true}, OwnerIDs: owners},
			want: false,
		},
		{
			name: "normal_dm_empty_owners_and_empty_actor_denied",
			req:  Request{Audience: event.Audience{Channel: event.ChannelDM, ThreadID: "dm:1", ActorID: "", Private: true}, OwnerIDs: []string{""}},
			want: false,
		},
		{
			name: "owner_dm_without_private_flag_denied",
			req:  Request{Audience: event.Audience{Channel: event.ChannelDM, ThreadID: "dm:1", ActorID: "owner-1", Private: false}, OwnerIDs: owners},
			want: false,
		},
		{
			name: "owner_dm_allowed",
			req:  Request{Audience: event.Audience{Channel: event.ChannelDM, ThreadID: "dm:1", ActorID: "owner-1", Private: true}, OwnerIDs: owners},
			want: true,
		},
		{
			name: "owner_qq_private_allowed",
			req:  Request{Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:dm:owner-2", ActorID: "owner-2", Private: true}, OwnerIDs: owners},
			want: true,
		},
		{
			name: "background_system_denied",
			req:  Request{Audience: event.Audience{Channel: event.ChannelSystem, ThreadID: "sys:1", ActorID: "owner-1", Private: true}, OwnerIDs: owners},
			want: false,
		},
		{
			name: "background_empty_channel_denied",
			req:  Request{Audience: event.Audience{ThreadID: "bg:1", ActorID: "owner-1", Private: true}, OwnerIDs: owners},
			want: false,
		},
		{
			name: "authorized_operator_allowed",
			req:  Request{Audience: event.Audience{Channel: event.ChannelOperator, ThreadID: "op:1"}},
			want: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.req.CanReadInternalPresence(); got != tc.want {
				t.Fatalf("CanReadInternalPresence() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCompilerSanitizesSelfCardInternalPresenceForUnauthorizedAudience(t *testing.T) {
	now := time.Now().UTC()
	s := scene.New(scene.Thread{ID: "dm:u1", Kind: scene.KindDM, Channel: event.ChannelDM, CreatedAt: now})
	sourceGap := &self.Gap{PublicText: "SYNTH_PUBLIC", InternalText: "SYNTH_SECRET"}
	compiler, err := NewCompiler([]Provider{
		ProviderFunc{Name: SectionSelf, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{
				Text: "在线状态：在线",
				Payload: SelfCard{
					Name:     "fish",
					Presence: self.PresenceInterval{ID: 1, Online: true, ReasonText: "SYNTH_SECRET", PublicText: "SYNTH_PUBLIC"},
					Gap:      sourceGap,
				},
			}, nil
		}},
	}, nil, 1000, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	snap, err := compiler.Compile(context.Background(), Request{
		ThreadID: "dm:u1",
		Scene:    s,
		Audience: event.Audience{Channel: event.ChannelDM, ThreadID: "dm:u1", ActorID: "u-normal", Private: true},
		OwnerIDs: []string{"u-owner"},
		Now:      now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if snap.SelfCard.Presence.ReasonText != "" {
		t.Fatalf("未授权受众不得保留 Presence.ReasonText：%q", snap.SelfCard.Presence.ReasonText)
	}
	if snap.SelfCard.Gap == nil || snap.SelfCard.Gap.InternalText != "" || snap.SelfCard.Gap.PublicText != "SYNTH_PUBLIC" {
		t.Fatalf("未授权受众应清空 Gap.InternalText 并保留 PublicText：%+v", snap.SelfCard.Gap)
	}
	if sourceGap.InternalText != "SYNTH_SECRET" {
		t.Fatalf("脱敏不应就地修改原 Gap 指针")
	}
}
