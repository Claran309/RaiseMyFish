package app

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/contextproviders"
)

type ef09CapturedToolCall struct {
	ContextID string
	Context   string
	Messages  []reasoner.Message
}

type ef09RecordingReasoner struct {
	mu          sync.Mutex
	toolCalls   []ef09CapturedToolCall
	genRequests []reasoner.Request
	calledByCtx map[string]int
}

func newEF09RecordingReasoner() *ef09RecordingReasoner {
	return &ef09RecordingReasoner{calledByCtx: map[string]int{}}
}

func (r *ef09RecordingReasoner) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	r.mu.Lock()
	r.genRequests = append(r.genRequests, req)
	r.mu.Unlock()
	return reasoner.Response{Text: "好的，收到。"}, nil
}

func (r *ef09RecordingReasoner) GenerateTools(_ context.Context, req reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	r.mu.Lock()
	msgs := append([]reasoner.Message(nil), req.Messages...)
	r.toolCalls = append(r.toolCalls, ef09CapturedToolCall{
		ContextID: req.ContextID,
		Context:   req.Context,
		Messages:  msgs,
	})
	step := r.calledByCtx[req.ContextID]
	r.calledByCtx[req.ContextID] = step + 1
	r.mu.Unlock()
	if step == 0 {
		return reasoner.ToolResponse{
			Calls: []reasoner.ToolCall{{
				ID:   "call-presence-1",
				Name: "presence_history",
			}},
		}, nil
	}
	return reasoner.ToolResponse{Text: "昨天断了一会儿网，现在回来啦。"}, nil
}

func (r *ef09RecordingReasoner) toolPayloadsForContext(ctxID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for _, call := range r.toolCalls {
		if call.ContextID != ctxID {
			continue
		}
		b.WriteString(call.Context)
		b.WriteByte('\n')
		for _, m := range call.Messages {
			b.WriteString(m.Content)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

func (r *ef09RecordingReasoner) reflectionPromptsForContext(ctxID string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	for _, req := range r.genRequests {
		if req.ContextID == ctxID || req.ContextID == ctxID+"-final" {
			b.WriteString(req.User)
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// TestEF09InternalPresenceReasonAudienceMatrix 验证系统级内部离线原因仅对主人私聊与授权控制面可见，
// 公开通道、普通私聊与后台共享在初编、工具调用、二次编译与反思全链路均不可见。
func TestEF09InternalPresenceReasonAudienceMatrix(t *testing.T) {
	const (
		internalSecret = "SYNTH_INTERNAL_REASON_EF09_SECRET"
		publicReason   = "SYNTH_PUBLIC_REASON_EF09"
		ownerID        = "synth-owner-100"
		normalDMUser   = "synth-user-200"
		publicUser     = "synth-user-300"
	)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	backend := newTestBackend(now)
	end := now.Add(-1 * time.Hour)
	gap, err := backend.Self.RecordGap(ctx, self.PresenceInterval{
		Online: false, StartedAt: now.Add(-5 * time.Hour), LastSeenAt: end, EndedAt: &end,
		ReasonCode: "owner_injected", ReasonText: internalSecret, PublicText: publicReason,
		Source: "test", Confidence: 1, CreatedAt: end,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 同时构造当前在场记录含内部原因标记，验证 SelfCard.Presence.ReasonText 也不会在非授权受众下泄漏。
	if _, err := backend.Self.OpenPresence(ctx, self.PresenceInterval{
		Online: true, StartedAt: end, LastSeenAt: now,
		ReasonCode: "resumed", ReasonText: internalSecret, PublicText: publicReason,
		Source: "test", Confidence: 1, CreatedAt: end,
	}); err != nil {
		t.Fatal(err)
	}

	providers := contextproviders.All(contextproviders.Deps{
		Persona: demoPersona(), SelfID: "fish", Self: backend.Self,
		Memory: backend.Memory, Profiles: backend.Viewer, Perception: backend.Perception,
		Injections: backend.Injections, Now: func() time.Time { return now },
	})
	compiler, err := corecontext.NewCompiler(providers, nil, 3000, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	recorder := newEF09RecordingReasoner()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "fish", SelfName: "鱼", OwnerIDs: []string{ownerID},
		Now: func() time.Time { return now }, Backend: backend, Reasoner: recorder, Compiler: compiler,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	if _, err := a.Operator.InjectPresenceReason(ctx, gap.ID, internalSecret, publicReason, "owner"); err != nil {
		t.Fatal(err)
	}

	// 1. 公开直播间（普通观众 + 主人本人在公开房间提问）
	ingest(t, ctx, a, event.Event{
		ID: "ef09-live-public", ThreadID: "live:ef09-room", Channel: event.ChannelLive,
		ActorID: publicUser, ActorName: "观众甲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼鱼，昨天为什么离线？", Salience: 1, OccurredAt: now,
	})
	ingest(t, ctx, a, event.Event{
		ID: "ef09-live-owner", ThreadID: "live:ef09-owner-room", Channel: event.ChannelLive,
		ActorID: ownerID, ActorName: "主人", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "鱼鱼，昨天为什么离线？", Salience: 1, OccurredAt: now.Add(time.Second),
	})
	// 2. 普通私聊（非主人）
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "ef09-dm-normal", ThreadID: "dm:fish:" + normalDMUser, Channel: event.ChannelDM,
		ActorID: normalDMUser, ActorName: "普通私信用户", AddresseeID: normalDMUser, Kind: event.KindMessage,
		Scope: event.ScopeUserPrivate, Text: "你昨天怎么没上线？查一下记录", OccurredAt: now.Add(2 * time.Second),
	}, "fish", normalDMUser, "ef09-dm-normal"))
	// 3. 主人私聊
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "ef09-dm-owner", ThreadID: "dm:fish:" + ownerID, Channel: event.ChannelDM,
		ActorID: ownerID, ActorName: "主人", AddresseeID: ownerID, Kind: event.KindMessage,
		Scope: event.ScopeUserPrivate, Text: "你昨天怎么没上线？查一下记录", OccurredAt: now.Add(3 * time.Second),
	}, "fish", ownerID, "ef09-dm-owner"))

	for _, tid := range []string{"live:ef09-room", "live:ef09-owner-room", "dm:fish:" + normalDMUser, "dm:fish:" + ownerID} {
		if err := a.Room.Wait(ctx, tid); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.WaitIdle(ctx); err != nil {
		t.Fatal(err)
	}

	assertNoInternalSecret := func(t *testing.T, label string, snaps []corecontext.Snapshot) {
		t.Helper()
		if len(snaps) == 0 {
			t.Fatalf("%s 缺少快照", label)
		}
		for _, snap := range snaps {
			if snap.SelfCard.Gap == nil || snap.SelfCard.Gap.PublicText != publicReason {
				t.Errorf("%s 应保留公开原因：%+v", label, snap.SelfCard.Gap)
			}
			if snap.SelfCard.Gap != nil && snap.SelfCard.Gap.InternalText != "" {
				t.Errorf("%s(%s) 不得包含 Gap.InternalText：%q", label, snap.ID, snap.SelfCard.Gap.InternalText)
			}
			if snap.SelfCard.Presence.ReasonText != "" {
				t.Errorf("%s(%s) 不得包含 Presence.ReasonText：%q", label, snap.ID, snap.SelfCard.Presence.ReasonText)
			}
			if strings.Contains(snap.Rendered, internalSecret) {
				t.Errorf("%s(%s) 渲染上下文不得泄漏内部原因", label, snap.ID)
			}
			for _, ev := range snap.ToolEvidence {
				if strings.Contains(ev.Summary, internalSecret) {
					t.Errorf("%s(%s) 工具证据(%s)不得泄漏内部原因", label, snap.ID, ev.Tool)
				}
			}
			baseID := strings.TrimSuffix(snap.ID, "-final")
			if payload := recorder.toolPayloadsForContext(baseID); strings.Contains(payload, internalSecret) {
				t.Errorf("%s(%s) 工具循环输入/输出不得泄漏内部原因", label, baseID)
			}
			if refl := recorder.reflectionPromptsForContext(baseID); strings.Contains(refl, internalSecret) {
				t.Errorf("%s(%s) 反思上下文不得泄漏内部原因", label, baseID)
			}
		}
	}

	// 验证 1：公开直播间（普通观众与主人在公开房间）均不可见内部原因
	t.Run("public_live_viewer", func(t *testing.T) {
		livePublicSnaps, _ := backend.Contexts.ListSnapshots(ctx, "live:ef09-room", 10)
		assertNoInternalSecret(t, "公开直播间(普通观众)", livePublicSnaps)
	})
	t.Run("public_live_owner", func(t *testing.T) {
		liveOwnerSnaps, _ := backend.Contexts.ListSnapshots(ctx, "live:ef09-owner-room", 10)
		assertNoInternalSecret(t, "公开直播间(主人发言)", liveOwnerSnaps)
	})

	// 验证 2：普通私聊（含初始编译、工具调用、二次编译 -final 与反思）均不可见内部原因
	t.Run("normal_dm_non_owner", func(t *testing.T) {
		normalDMSnaps, _ := backend.Contexts.ListSnapshots(ctx, "dm:fish:"+normalDMUser, 10)
		if len(normalDMSnaps) < 2 {
			t.Fatalf("普通私聊应产生初编与工具二次编译两份快照，实际 %d", len(normalDMSnaps))
		}
		assertNoInternalSecret(t, "普通私聊(非主人)", normalDMSnaps)
	})

	// 验证 3：主人私聊在初编、工具调用与二次编译中均可见内部原因
	t.Run("owner_dm", func(t *testing.T) {
		ownerDMSnaps, _ := backend.Contexts.ListSnapshots(ctx, "dm:fish:"+ownerID, 10)
		if len(ownerDMSnaps) < 2 {
			t.Fatalf("主人私聊应产生初编与工具二次编译两份快照，实际 %d", len(ownerDMSnaps))
		}
		hasFinalWithTool := false
		for _, snap := range ownerDMSnaps {
			if snap.SelfCard.Gap == nil || snap.SelfCard.Gap.InternalText != internalSecret {
				t.Fatalf("主人私聊应可见 Gap.InternalText：%+v", snap.SelfCard.Gap)
			}
			if !strings.Contains(snap.Rendered, internalSecret) {
				t.Fatalf("主人私聊渲染文本应包含内部原因：\n%s", snap.Rendered)
			}
			if strings.HasSuffix(snap.ID, "-final") {
				for _, ev := range snap.ToolEvidence {
					if ev.Tool == "presence_history" && strings.Contains(ev.Summary, internalSecret) {
						hasFinalWithTool = true
					}
				}
			}
		}
		if !hasFinalWithTool {
			t.Fatalf("主人私聊二次编译快照应包含带内部原因的 presence_history 工具证据：%+v", ownerDMSnaps)
		}
	})

	// 验证 4：后台共享上下文（ChannelSystem / 共享自述）不可见内部原因
	t.Run("background_shared", func(t *testing.T) {
		if err := a.RefreshNarrative(ctx); err != nil {
			t.Fatal(err)
		}
		nar, err := backend.Self.LatestSharedNarrative(ctx, "", "fish")
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(nar.Text, internalSecret) {
			t.Fatalf("后台共享自述不得包含内部原因：%s", nar.Text)
		}
		bgScene := scene.New(scene.Thread{ID: "system:shared-bg", Kind: scene.KindRoom, Channel: event.ChannelSystem, CreatedAt: now})
		bgSnap, err := compiler.Compile(ctx, corecontext.Request{
			SnapshotID: "ctx-bg-shared",
			ThreadID:   bgScene.ThreadID,
			Scene:      bgScene,
			Audience:   event.Audience{Channel: event.ChannelSystem, ThreadID: bgScene.ThreadID, ActorID: ownerID, Private: true},
			SelfID:     "fish",
			Now:        now,
		})
		if err != nil {
			t.Fatal(err)
		}
		assertNoInternalSecret(t, "后台共享(ChannelSystem)", []corecontext.Snapshot{bgSnap})
	})

	// 验证 5：授权控制面（ChannelOperator）可见内部原因
	t.Run("authorized_operator", func(t *testing.T) {
		opScene := scene.New(scene.Thread{ID: "operator:panel", Kind: scene.KindRoom, Channel: event.ChannelOperator, CreatedAt: now})
		opSnap, err := compiler.Compile(ctx, corecontext.Request{
			SnapshotID: "ctx-operator-panel",
			ThreadID:   opScene.ThreadID,
			Scene:      opScene,
			Audience:   event.Audience{Channel: event.ChannelOperator, ThreadID: opScene.ThreadID},
			SelfID:     "fish",
			Now:        now,
		})
		if err != nil {
			t.Fatal(err)
		}
		if opSnap.SelfCard.Gap == nil || opSnap.SelfCard.Gap.InternalText != internalSecret || !strings.Contains(opSnap.Rendered, internalSecret) {
			t.Fatalf("授权控制面应可见内部原因：gap=%+v rendered=%s", opSnap.SelfCard.Gap, opSnap.Rendered)
		}
	})
}
