package context

import (
	"context"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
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
