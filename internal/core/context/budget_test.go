package context

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/scene"
)

func TestChineseBudgetNeverExceedsMaxTokens(t *testing.T) {
	long := strings.Repeat("这是一段很长的中文上下文材料。", 300)
	providers := []Provider{
		ProviderFunc{Name: SectionSafety, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Section: SectionSafety, Text: "安全约束", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionMemory, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Section: SectionMemory, Text: long}, nil
		}},
		ProviderFunc{Name: SectionRecent, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Section: SectionRecent, Text: long}, nil
		}},
	}
	compiler, err := NewCompiler(providers, nil, 120, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := compiler.Compile(context.Background(), Request{
		ThreadID: "room-budget", Scene: scene.New(scene.Thread{ID: "room-budget", Channel: "live"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if EstimateTokens(snapshot.Rendered) > 120 {
		t.Fatalf("中文预算越界：used=%d rendered=%q", EstimateTokens(snapshot.Rendered), snapshot.Rendered)
	}
	if snapshot.Budget.UsedTokens > snapshot.Budget.MaxTokens {
		t.Fatalf("预算账本越界：%+v", snapshot.Budget)
	}
}

func TestProviderFailureVisibleInManifest(t *testing.T) {
	providers := []Provider{
		ProviderFunc{Name: SectionSafety, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{Section: SectionSafety, Text: "安全", Mandatory: true}, nil
		}},
		ProviderFunc{Name: SectionParticipants, Provider: func(context.Context, Request) (SectionData, error) {
			return SectionData{}, errors.New("profile unavailable")
		}},
	}
	compiler, err := NewCompiler(providers, nil, 1000, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := compiler.Compile(context.Background(), Request{
		ThreadID: "room-fail", Scene: scene.New(scene.Thread{ID: "room-fail", Channel: "live"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Manifest.Degraded) != 1 || snapshot.Manifest.Degraded[0].Section != SectionParticipants {
		t.Fatalf("provider 失败未进 manifest：%+v", snapshot.Manifest)
	}
}
