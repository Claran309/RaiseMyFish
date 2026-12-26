package contextproviders

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/scene"
)

type fakeGrowthPromptSource struct {
	mu    sync.Mutex
	calls int
	fn    func(corecontext.GrowthPromptQuery) (corecontext.GrowthPromptState, error)
}

func (f *fakeGrowthPromptSource) ReadGrowthPromptState(_ context.Context, q corecontext.GrowthPromptQuery) (corecontext.GrowthPromptState, error) {
	f.mu.Lock()
	f.calls++
	fn := f.fn
	f.mu.Unlock()
	if fn == nil {
		return corecontext.GrowthPromptState{}, nil
	}
	return fn(q)
}

func (f *fakeGrowthPromptSource) Calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func TestGrowthPromptProvidersFourZone20TurnAndInvalidation(t *testing.T) {
	ctx := t.Context()
	baseNow := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	backend := inmem.New()

	var (
		mu              sync.Mutex
		privateVerified = true
		bindingVersion  = uint16(1)
		relStatement    = "阿哲私密偏好：备考期间喜欢轻声鼓励"
		relVersion      = "rel-v1"
		l5Statement     = "精力充沛"
		snapBlock       = "L0_CORE core \"不编造经历\"\nL2_PREF drink \"喜欢桂花乌龙\""
		snapID          = "ps-v1"
		snapSHA         = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)

	source := &fakeGrowthPromptSource{
		fn: func(q corecontext.GrowthPromptQuery) (corecontext.GrowthPromptState, error) {
			mu.Lock()
			defer mu.Unlock()
			st := corecontext.GrowthPromptState{
				StaticSnapshot: corecontext.GrowthStaticSnapshot{
					SnapshotID:          snapID,
					ContentSHA256:       snapSHA,
					RenderedStaticBlock: snapBlock,
					CreatedAt:           baseNow,
				},
				L5States: []corecontext.GrowthL5StateItem{{
					ID:           "l5-mood",
					CanonicalKey: "mood",
					Statement:    l5Statement,
					UpdatedAt:    q.Now,
				}},
			}
			if q.Private && q.ActorID == "u-azhe" && privateVerified {
				st.Scope = corecontext.GrowthScopeState{
					VerifiedScope:   event.ScopeUserPrivate,
					PersonID:        "person:azhe",
					BindingVersion:  uint64(bindingVersion),
					PrivateVerified: true,
					RelationVersion: relVersion,
				}
				st.Relations = []corecontext.GrowthRelationItem{{
					ID:             "rel-azhe-1",
					Scope:          event.ScopeUserPrivate,
					CanonicalKey:   "rel.azhe",
					TargetPersonID: "person:azhe",
					Statement:      relStatement,
					Version:        int(bindingVersion),
				}}
			} else {
				st.Scope = corecontext.GrowthScopeState{
					VerifiedScope:   event.ScopeRoom,
					PersonID:        "person:azhe",
					BindingVersion:  uint64(bindingVersion),
					PrivateVerified: false,
				}
			}
			return st, nil
		},
	}

	relCache := corecontext.NewSessionRelationCache(corecontext.SessionRelationCacheOptions{MaxEntries: 16, TTL: 6 * time.Hour})
	pack := persona.Pack{
		Meta:         persona.Meta{Name: "testfish", Version: "v1"},
		Constitution: "严禁泄露私密信息。",
		Soul:         "你是一条记事的肥鱼。",
		Rules:        "事实高于人格。",
		Samples:      "嗯，我在。",
		Contexts:     map[string]string{"dm": "私信自然简洁。", "live": "直播简短。"},
	}

	compiler, err := corecontext.NewCompiler(All(Deps{
		GrowthPrompt:  source,
		RelationCache: relCache,
		Persona:       pack,
		SelfID:        "fish",
		Self:          backend.Self,
		Memory:        backend.Memory,
		Profiles:      backend.Viewer,
		Now:           func() time.Time { return baseNow },
	}), nil, 12000, func() time.Time { return baseNow })
	if err != nil {
		t.Fatal(err)
	}

	sc := scene.New(scene.Thread{ID: "dm:fish:azhe", Kind: scene.KindDM, Channel: event.ChannelDM, PeerID: "u-azhe", Private: true, CreatedAt: baseNow})
	var firstZone1 []byte
	var firstZone2 string
	var prevBP2 []byte

	for i := 0; i < 20; i++ {
		turnNow := baseNow.Add(time.Duration(i*11+1) * time.Minute)
		mu.Lock()
		l5Statement = fmt.Sprintf("第%d轮瞬时状态：放松", i+1)
		mu.Unlock()

		evID := fmt.Sprintf("dm-u-%02d", i+1)
		sc = scene.Apply(sc, event.Event{
			ID: evID, Seq: int64(i*2 + 1), Channel: event.ChannelDM, ThreadID: sc.ThreadID,
			ActorID: "u-azhe", ActorName: "阿哲", Kind: event.KindMessage,
			Text: fmt.Sprintf("第%d轮聊聊", i+1), Scope: event.ScopeUserPrivate, OccurredAt: turnNow,
		}, "fish")

		callsBefore := source.Calls()
		snap, err := compiler.Compile(ctx, corecontext.Request{
			ThreadID:    sc.ThreadID,
			Scene:       sc,
			Audience:    event.Audience{Channel: event.ChannelDM, ThreadID: sc.ThreadID, ActorID: "u-azhe", Private: true},
			SelfID:      "fish",
			ToolSchemas: "- recall_experiences：检索经历",
			Opportunity: &corecontext.Opportunity{
				ID:          fmt.Sprintf("opp-%02d", i+1),
				AddresseeID: "u-azhe",
				EventIDs:    []string{evID},
				Triggers:    []corecontext.Trigger{{EventID: evID, ActorID: "u-azhe", ActorName: "阿哲", Text: fmt.Sprintf("第%d轮聊聊", i+1), OccurredAt: turnNow}},
			},
			Now: turnNow,
		})
		if err != nil {
			t.Fatalf("第 %d 轮编译失败：%v", i+1, err)
		}
		if gotDelta := source.Calls() - callsBefore; gotDelta != 1 {
			t.Fatalf("单次 Compile 应通过 compile memo 仅查 1 次 GrowthPromptSource，实际 %d 次", gotDelta)
		}
		plan := snap.PromptPlan
		if plan == nil {
			t.Fatal("PromptPlan 为空")
		}
		if plan.StaticSnapshotID != "ps-v1" || plan.StaticSnapshotSHA256 != snapSHA {
			t.Fatalf("Zone 1 静态快照元信息缺失：%+v", plan)
		}
		if !strings.Contains(plan.Zone1Static, "喜欢桂花乌龙") {
			t.Fatalf("Zone 1 未包含 persona_snapshots.rendered_static_block：%s", plan.Zone1Static)
		}
		if i > 0 && !plan.Zone2CacheHit {
			t.Fatalf("第 %d 轮应命中 Zone 2 会话冻结缓存", i+1)
		}
		if plan.Zone4Tokens > corecontext.MaxDynamicSuffixTokens {
			t.Fatalf("第 %d 轮 Zone 4 超出 900 tokens：%d", i+1, plan.Zone4Tokens)
		}
		if !strings.Contains(plan.Zone4Dynamic, fmt.Sprintf("第%d轮瞬时状态", i+1)) {
			t.Fatalf("第 %d 轮 Zone 4 未包含 L5_STATE：%s", i+1, plan.Zone4Dynamic)
		}

		bp1 := plan.PrefixBytesBeforeBreakpoint1("")
		bp2 := plan.PrefixBytesBeforeBreakpoint2("")
		if i == 0 {
			firstZone1 = bp1
			firstZone2 = plan.Zone2Session
		} else {
			if !bytes.Equal(firstZone1, bp1) {
				t.Fatalf("第 %d 轮 Zone 1 漂移", i+1)
			}
			if plan.Zone2Session != firstZone2 {
				t.Fatalf("第 %d 轮 Zone 2 漂移", i+1)
			}
			if !bytes.HasPrefix(bp2, prevBP2) {
				t.Fatalf("第 %d 轮 Breakpoint 2 前缀破坏追加不变性", i+1)
			}
		}
		prevBP2 = bp2

		sc = scene.Apply(sc, event.Event{
			ID: fmt.Sprintf("dm-b-%02d", i+1), Seq: int64(i*2 + 2), Channel: event.ChannelDM, ThreadID: sc.ThreadID,
			ActorID: "fish", ActorName: "肥鱼", AddresseeID: "u-azhe", Kind: event.KindActionSent,
			Text: fmt.Sprintf("第%d轮回应", i+1), Scope: event.ScopeUserPrivate, OccurredAt: turnNow.Add(3 * time.Second),
		}, "fish")
	}

	// 隐私撤权：立即失效 Zone 2 缓存并清空私密关系
	mu.Lock()
	privateVerified = false
	bindingVersion = 2
	mu.Unlock()
	revokedSnap, err := compiler.Compile(ctx, corecontext.Request{
		ThreadID:    sc.ThreadID,
		Scene:       sc,
		Audience:    event.Audience{Channel: event.ChannelDM, ThreadID: sc.ThreadID, ActorID: "u-azhe", Private: true},
		SelfID:      "fish",
		ToolSchemas: "- recall_experiences：检索经历",
		Now:         baseNow.Add(5 * time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	if revokedSnap.PromptPlan.Zone2CacheHit || strings.Contains(revokedSnap.PromptPlan.Zone2Session, "备考期间") || strings.Contains(revokedSnap.Rendered, "备考期间") {
		t.Fatalf("隐私撤权后 Zone 2 未立即失效或泄露私密内容：hit=%v z2=%q", revokedSnap.PromptPlan.Zone2CacheHit, revokedSnap.PromptPlan.Zone2Session)
	}

	// 重新授权并升级关系版本：立即刷新 Zone 2，且公开直播间绝对不串读
	mu.Lock()
	privateVerified = true
	bindingVersion = 3
	relVersion = "rel-v2"
	relStatement = "阿哲新版关系：复试顺利结束"
	mu.Unlock()
	refreshedSnap, err := compiler.Compile(ctx, corecontext.Request{
		ThreadID:    sc.ThreadID,
		Scene:       sc,
		Audience:    event.Audience{Channel: event.ChannelDM, ThreadID: sc.ThreadID, ActorID: "u-azhe", Private: true},
		SelfID:      "fish",
		ToolSchemas: "- recall_experiences：检索经历",
		Now:         baseNow.Add(5*time.Hour + time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshedSnap.PromptPlan.Zone2CacheHit || !strings.Contains(refreshedSnap.PromptPlan.Zone2Session, "复试顺利结束") {
		t.Fatalf("版本变更后 Zone 2 未立即刷新：hit=%v z2=%q", refreshedSnap.PromptPlan.Zone2CacheHit, refreshedSnap.PromptPlan.Zone2Session)
	}

	liveScene := scene.New(scene.Thread{ID: "live:room:100", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: baseNow})
	pubSnap, err := compiler.Compile(ctx, corecontext.Request{
		ThreadID: liveScene.ThreadID,
		Scene:    liveScene,
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: liveScene.ThreadID, ActorID: "u-azhe", Private: false},
		SelfID:   "fish",
		Now:      baseNow.Add(5*time.Hour + 2*time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(pubSnap.PromptPlan.Zone2Session, "复试顺利结束") || strings.Contains(pubSnap.Rendered, "复试顺利结束") {
		t.Fatalf("公开直播间串读了私聊 L3_RELATION：%q", pubSnap.PromptPlan.Zone2Session)
	}
}
