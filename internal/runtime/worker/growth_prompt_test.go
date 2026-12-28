package worker_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/contextproviders"
	"RaiseMyFish/internal/runtime/toolruntime"
	"RaiseMyFish/internal/runtime/worker"
)

type promptGrowthStub struct {
	mu    sync.Mutex
	state func(corecontext.GrowthPromptQuery) corecontext.GrowthPromptState
}

func (s *promptGrowthStub) ReadGrowthPromptState(_ context.Context, q corecontext.GrowthPromptQuery) (corecontext.GrowthPromptState, error) {
	s.mu.Lock()
	fn := s.state
	s.mu.Unlock()
	if fn == nil {
		return corecontext.GrowthPromptState{}, nil
	}
	return fn(q), nil
}

type promptCaptureFastReasoner struct {
	mu       sync.Mutex
	requests []reasoner.Request
}

func (r *promptCaptureFastReasoner) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	if req.Purpose == "reply" {
		r.mu.Lock()
		r.requests = append(r.requests, req)
		r.mu.Unlock()
	}
	return reasoner.Response{Text: "好的，我在听。", Model: "fast-4zone", FinishReason: "stop"}, nil
}

type promptCaptureJSONToolReasoner struct {
	mu       sync.Mutex
	requests []reasoner.Request
}

func (r *promptCaptureJSONToolReasoner) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	r.mu.Lock()
	r.requests = append(r.requests, req)
	r.mu.Unlock()
	if req.Purpose == "tool_react" {
		return reasoner.Response{Text: `{"action":"final","final":"工具链已按四区回答。"}`, Model: "json-4zone", FinishReason: "stop"}, nil
	}
	return reasoner.Response{Text: "工具链已按四区回答。", Model: "json-4zone", FinishReason: "stop"}, nil
}

type bloatedMemoryRepo struct {
	memory.Repository
	items []memory.Scored
}

func (b *bloatedMemoryRepo) Search(context.Context, memory.Query) ([]memory.Scored, error) {
	return b.items, nil
}

func (b *bloatedMemoryRepo) LatestSummaries(context.Context, string, string, int) ([]memory.Summary, error) {
	return nil, nil
}

func TestWorkerFourZoneRealIntegrationFastAndToolChain(t *testing.T) {
	baseNow := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	pack := persona.Pack{
		Meta:         persona.Meta{Name: "fish-4z", Version: "v1"},
		Constitution: "CONST_GUARD 严禁编造经历与泄露隐私。",
		Soul:         "你是一条会记事的肥鱼。",
		Rules:        "事实高于人格。",
		Samples:      "嗯，我在。",
		Contexts: map[string]string{
			"live":       "直播简短回复。",
			"comment":    "评论自然回复。",
			"dm":         "私信温和细致。",
			"qq_group":   "群聊轻松。",
			"qq_private": "私聊认真陪伴。",
		},
	}

	t.Run("fast_single_step_20_turns_and_900_token_cap", func(t *testing.T) {
		ctx := context.Background()
		backend := inmem.New()
		curNow := baseNow
		var turn int
		var privAllowed = true
		var bindVer uint64 = 1
		var mu sync.Mutex

		growthSrc := &promptGrowthStub{
			state: func(q corecontext.GrowthPromptQuery) corecontext.GrowthPromptState {
				mu.Lock()
				defer mu.Unlock()
				st := corecontext.GrowthPromptState{
					StaticSnapshot: corecontext.GrowthStaticSnapshot{
						SnapshotID:          "ps-fast-1",
						ContentSHA256:       "2222222222222222222222222222222222222222222222222222222222222222",
						RenderedStaticBlock: "L0_CORE core \"安全底线\"\nL2_PREF snack \"爱吃桂花糕\"",
					},
					L5States: []corecontext.GrowthL5StateItem{{
						ID: "l5-1", CanonicalKey: "energy", Statement: fmt.Sprintf("第%d轮精力状态", turn+1), UpdatedAt: q.Now,
					}},
				}
				if q.ActorID == "u-1" && privAllowed {
					st.Scope = corecontext.GrowthScopeState{
						VerifiedScope: event.ScopeRoom, PersonID: "person:u1", BindingVersion: bindVer, RelationVersion: "room-rel-1",
					}
					st.Relations = []corecontext.GrowthRelationItem{{
						ID: "rel-room-1", Scope: event.ScopeRoom, CanonicalKey: "rel.u1", TargetPersonID: "person:u1", Statement: "常客小鱼干", Version: 1,
					}}
				} else {
					st.Scope = corecontext.GrowthScopeState{
						VerifiedScope: event.ScopeRoom, PersonID: "person:u1", BindingVersion: bindVer,
					}
				}
				return st
			},
		}

		// 构造超过 2000 tokens 的召回，验证 Zone 4 仍严格 <= 900 tokens 且不截断安全段与当前请求
		var bigItems []memory.Scored
		for i := 0; i < 20; i++ {
			bigItems = append(bigItems, memory.Scored{
				Score: 0.9 - float64(i)*0.01,
				Item: memory.Item{
					ID:        fmt.Sprintf("mem-%02d", i),
					Kind:      memory.KindEpisode,
					OwnerID:   "u-1",
					Scope:     event.ScopeRoom,
					Authority: memory.AuthorityClaim,
					Content:   strings.Repeat(fmt.Sprintf("超长历史召回片段%d用于压测动态尾注硬上限。", i), 4),
					CreatedAt: baseNow,
				},
			})
		}

		providers := contextproviders.All(contextproviders.Deps{
			GrowthPrompt:  growthSrc,
			RelationCache: corecontext.NewSessionRelationCache(corecontext.SessionRelationCacheOptions{MaxEntries: 32, TTL: time.Hour}),
			Persona:       pack,
			SelfID:        "fish",
			Self:          backend.Self,
			Memory:        &bloatedMemoryRepo{Repository: backend.Memory, items: bigItems},
			Profiles:      backend.Viewer,
			Now:           func() time.Time { return curNow },
		})
		compiler, err := corecontext.NewCompiler(providers, nil, 12000, func() time.Time { return curNow })
		if err != nil {
			t.Fatal(err)
		}
		fastR := &promptCaptureFastReasoner{}
		sender := dryrun.New()
		rules := policy.DefaultActionPolicy()
		rules.AutoApproveLive = true
		dispatcher, err := action.NewDispatcher(backend.Actions, sender, rules, func() time.Time { return curNow })
		if err != nil {
			t.Fatal(err)
		}
		pool, err := worker.New(ctx, worker.Deps{
			Persona: pack, Compiler: compiler, Contexts: backend.Contexts, Events: backend.EventLog,
			Attention: backend.Attention, Dispatcher: dispatcher, Ingest: nopIngestor{},
			Reasoner: fastR, SelfID: "fish", SelfName: "肥鱼", Workers: 1, Queue: 32,
			Metrics: obs.NewMetrics(128), Now: func() time.Time { return curNow },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		sc := scene.New(scene.Thread{ID: "live:100", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: baseNow})
		var firstSys string
		var firstZ2 string
		var prevPrefix []reasoner.Message

		for i := 0; i < 20; i++ {
			mu.Lock()
			turn = i
			curNow = baseNow.Add(time.Duration(i*13+2) * time.Minute)
			nowCopy := curNow
			mu.Unlock()

			evID := fmt.Sprintf("live-ev-%02d", i+1)
			qText := fmt.Sprintf("REQ_START_%02d 今晚玩点啥 REQ_END_%02d", i+1, i+1)
			sc = scene.Apply(sc, event.Event{
				ID: evID, Seq: int64(i*2 + 1), Channel: event.ChannelLive, ThreadID: sc.ThreadID,
				ActorID: "u-1", ActorName: "小鱼干", Kind: event.KindMessage, Text: qText, Scope: event.ScopeRoom, OccurredAt: nowCopy,
			}, "fish")
			op := attention.Opportunity{
				ID: fmt.Sprintf("opp-fast-%02d", i+1), ThreadID: sc.ThreadID, Channel: event.ChannelLive,
				Kind: attention.KindDirect, AddresseeID: "u-1", AddresseeName: "小鱼干",
				EventIDs: []string{evID}, Mode: action.ModeFast, CreatedAt: nowCopy, Deadline: nowCopy.Add(time.Minute),
				Triggers: []attention.Trigger{{EventID: evID, ActorID: "u-1", ActorName: "小鱼干", Text: qText, OccurredAt: nowCopy}},
			}
			if err := pool.Submit(ctx, op, sc); err != nil {
				t.Fatal(err)
			}
			if err := pool.Wait(ctx); err != nil {
				t.Fatal(err)
			}

			fastR.mu.Lock()
			req := fastR.requests[len(fastR.requests)-1]
			fastR.mu.Unlock()

			if len(req.CacheBreakpoints) != 2 || req.CacheBreakpoints[0] != 0 || len(req.Messages) < 3 {
				t.Fatalf("第 %d 轮 Fast 请求未携带完整四区消息与双断点：msgs=%d bps=%v", i+1, len(req.Messages), req.CacheBreakpoints)
			}
			if !strings.Contains(req.Messages[0].Content, "CONST_GUARD") || !strings.Contains(req.Messages[0].Content, "爱吃桂花糕") {
				t.Fatalf("第 %d 轮 Zone 1 缺少宪法或 PG 静态人格快照：%s", i+1, req.Messages[0].Content)
			}
			finalUser := req.Messages[len(req.Messages)-1].Content
			if !strings.Contains(finalUser, fmt.Sprintf("REQ_START_%02d", i+1)) || !strings.Contains(finalUser, fmt.Sprintf("REQ_END_%02d", i+1)) {
				t.Fatalf("第 %d 轮当前用户请求被截断：%s", i+1, finalUser)
			}
			if !strings.Contains(finalUser, "公开回复只可使用") {
				t.Fatalf("第 %d 轮关键安全策略被截断：%s", i+1, finalUser)
			}

			// 校验 Zone 1 / Zone 2 / Zone 3 前缀跨 20 轮零扰动
			if i == 0 {
				firstSys = req.Messages[0].Content
				firstZ2 = req.Messages[1].Content
			} else {
				if req.Messages[0].Content != firstSys {
					t.Fatalf("第 %d 轮 Fast Zone 1 发生变化", i+1)
				}
				if req.Messages[1].Content != firstZ2 {
					t.Fatalf("第 %d 轮 Fast Zone 2 发生变化", i+1)
				}
				for idx, prevMsg := range prevPrefix {
					if req.Messages[idx].Role != prevMsg.Role || req.Messages[idx].Content != prevMsg.Content {
						t.Fatalf("第 %d 轮 Fast Breakpoint 2 前消息[%d]被扰动", i+1, idx)
					}
				}
			}
			bp2 := req.CacheBreakpoints[1]
			prevPrefix = append([]reasoner.Message(nil), req.Messages[:bp2+1]...)

			// 校验快照落库中的 Zone 4 token 上限
			saved, err := backend.Contexts.GetSnapshot(ctx, req.ContextID)
			if err != nil {
				t.Fatal(err)
			}
			if saved.PromptPlan == nil || saved.PromptPlan.Zone4Tokens > corecontext.MaxDynamicSuffixTokens {
				t.Fatalf("第 %d 轮落库 PromptPlan Zone 4 超限：%+v", i+1, saved.PromptPlan)
			}

			sc = scene.Apply(sc, event.Event{
				ID: fmt.Sprintf("live-bot-%02d", i+1), Seq: int64(i*2 + 2), Channel: event.ChannelLive, ThreadID: sc.ThreadID,
				ActorID: "fish", ActorName: "肥鱼", AddresseeID: "u-1", Kind: event.KindActionSent,
				Text: "好的，我在听。", Scope: event.ScopeRoom, OccurredAt: nowCopy.Add(2 * time.Second),
			}, "fish")
		}

		// 模拟版本变更与撤权：Zone 2 必须立刻更新
		mu.Lock()
		privAllowed = false
		bindVer = 2
		curNow = baseNow.Add(8 * time.Hour)
		revokedNow := curNow
		mu.Unlock()
		evRev := "live-ev-revoked"
		sc = scene.Apply(sc, event.Event{
			ID: evRev, Seq: 99, Channel: event.ChannelLive, ThreadID: sc.ThreadID,
			ActorID: "u-1", ActorName: "小鱼干", Kind: event.KindMessage, Text: "撤权后问一句", Scope: event.ScopeRoom, OccurredAt: revokedNow,
		}, "fish")
		if err := pool.Submit(ctx, attention.Opportunity{
			ID: "opp-fast-revoked", ThreadID: sc.ThreadID, Channel: event.ChannelLive, Kind: attention.KindDirect,
			AddresseeID: "u-1", EventIDs: []string{evRev}, Mode: action.ModeFast, CreatedAt: revokedNow, Deadline: revokedNow.Add(time.Minute),
			Triggers: []attention.Trigger{{EventID: evRev, ActorID: "u-1", Text: "撤权后问一句", OccurredAt: revokedNow}},
		}, sc); err != nil {
			t.Fatal(err)
		}
		if err := pool.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		fastR.mu.Lock()
		lastReq := fastR.requests[len(fastR.requests)-1]
		fastR.mu.Unlock()
		for _, m := range lastReq.Messages {
			if strings.Contains(m.Content, "常客小鱼干") {
				t.Fatalf("版本变更/撤权后仍残留旧 Zone 2 冻结关系：%s", m.Content)
			}
		}
	})

	t.Run("native_tool_chain_openai_wire_4zone_prefix", func(t *testing.T) {
		ctx := context.Background()
		backend := inmem.New()
		curNow := baseNow

		type wireMsg struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}
		type wireReq struct {
			Messages []wireMsg       `json:"messages"`
			Tools    json.RawMessage `json:"tools"`
		}
		var wireMu sync.Mutex
		var captured []wireReq

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body wireReq
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("解码 OpenAI 请求失败：%v", err)
			}
			wireMu.Lock()
			captured = append(captured, body)
			wireMu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"r-4z","model":"m-4z","choices":[{"message":{"role":"assistant","content":"工具链原生回复。"},"finish_reason":"stop"}],"usage":{"prompt_tokens":120,"completion_tokens":12}}`))
		}))
		defer srv.Close()

		client, err := llm.NewOpenAI(llm.OpenAIOptions{BaseURL: srv.URL + "/v1", APIKey: "k", Model: "m-4z", Timeout: 5 * time.Second})
		if err != nil {
			t.Fatal(err)
		}
		reg, err := toolruntime.NewRegistry(toolruntime.Tool{
			Name: "live_status", Description: "查在线状态", Risk: policy.RiskRead,
			Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
				return toolruntime.Output{Summary: "在线", Verified: true}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		fastLoop, err := toolruntime.New(client, reg, toolruntime.FastMaxSteps, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}

		growthSrc := &promptGrowthStub{
			state: func(q corecontext.GrowthPromptQuery) corecontext.GrowthPromptState {
				return corecontext.GrowthPromptState{
					StaticSnapshot: corecontext.GrowthStaticSnapshot{
						SnapshotID:          "ps-tool-1",
						ContentSHA256:       "3333333333333333333333333333333333333333333333333333333333333333",
						RenderedStaticBlock: "L0_CORE core \"真实可靠\"\nL4_HABIT reply \"短句回应\"",
					},
					Scope: corecontext.GrowthScopeState{
						VerifiedScope: event.ScopeRoom, PersonID: "person:u2", BindingVersion: 1, RelationVersion: "r-v1",
					},
					Relations: []corecontext.GrowthRelationItem{{
						ID: "rel-2", Scope: event.ScopeRoom, CanonicalKey: "rel.u2", TargetPersonID: "person:u2", Statement: "老熟人阿星", Version: 1,
					}},
					L5States: []corecontext.GrowthL5StateItem{{
						ID: "l5-2", CanonicalKey: "mood", Statement: "今天心情不错", UpdatedAt: q.Now,
					}},
				}
			},
		}
		compiler, err := corecontext.NewCompiler(contextproviders.All(contextproviders.Deps{
			GrowthPrompt:  growthSrc,
			RelationCache: corecontext.NewSessionRelationCache(corecontext.DefaultSessionRelationCacheOptions()),
			Persona:       pack,
			SelfID:        "fish",
			Self:          backend.Self,
			Memory:        backend.Memory,
			Now:           func() time.Time { return curNow },
		}), nil, 12000, func() time.Time { return curNow })
		if err != nil {
			t.Fatal(err)
		}
		sender := dryrun.New()
		rules := policy.DefaultActionPolicy()
		rules.AutoApproveLive = true
		dispatcher, err := action.NewDispatcher(backend.Actions, sender, rules, func() time.Time { return curNow })
		if err != nil {
			t.Fatal(err)
		}
		pool, err := worker.New(ctx, worker.Deps{
			Persona: pack, Compiler: compiler, Contexts: backend.Contexts, Events: backend.EventLog,
			Attention: backend.Attention, Dispatcher: dispatcher, Ingest: nopIngestor{},
			Reasoner: client, FastToolLoop: fastLoop, SelfID: "fish", SelfName: "肥鱼",
			Workers: 1, Queue: 16, Metrics: obs.NewMetrics(64), Now: func() time.Time { return curNow },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		sc := scene.New(scene.Thread{ID: "live:200", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: baseNow})
		for i := 0; i < 3; i++ {
			curNow = baseNow.Add(time.Duration(i*20) * time.Minute)
			evID := fmt.Sprintf("tool-ev-%d", i+1)
			sc = scene.Apply(sc, event.Event{
				ID: evID, Seq: int64(i*2 + 1), Channel: event.ChannelLive, ThreadID: sc.ThreadID,
				ActorID: "u-2", ActorName: "阿星", Kind: event.KindMessage, Text: fmt.Sprintf("第%d句工具问话", i+1), Scope: event.ScopeRoom, OccurredAt: curNow,
			}, "fish")
			if err := pool.Submit(ctx, attention.Opportunity{
				ID: fmt.Sprintf("opp-tool-%d", i+1), ThreadID: sc.ThreadID, Channel: event.ChannelLive, Kind: attention.KindDirect,
				AddresseeID: "u-2", EventIDs: []string{evID}, Mode: action.ModeFast, CreatedAt: curNow, Deadline: curNow.Add(time.Minute),
				Triggers: []attention.Trigger{{EventID: evID, ActorID: "u-2", Text: fmt.Sprintf("第%d句工具问话", i+1), OccurredAt: curNow}},
			}, sc); err != nil {
				t.Fatal(err)
			}
			if err := pool.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			sc = scene.Apply(sc, event.Event{
				ID: fmt.Sprintf("tool-bot-%d", i+1), Seq: int64(i*2 + 2), Channel: event.ChannelLive, ThreadID: sc.ThreadID,
				ActorID: "fish", ActorName: "肥鱼", AddresseeID: "u-2", Kind: event.KindActionSent, Text: "工具链原生回复。", Scope: event.ScopeRoom, OccurredAt: curNow.Add(time.Second),
			}, "fish")
		}

		wireMu.Lock()
		defer wireMu.Unlock()
		if len(captured) != 3 {
			t.Fatalf("应收到 3 轮 OpenAI native 请求，实际 %d", len(captured))
		}
		// 校验第 1-3 轮 Zone 1 (messages[0]) 与 Zone 2 (messages[1]) 字节完全一致，且第 2 轮 Zone 3 前缀保留在第 3 轮
		for i := 1; i < len(captured); i++ {
			if !bytes.Contains(captured[i].Tools, []byte("live_status")) || !bytes.Equal(captured[0].Tools, captured[i].Tools) {
				t.Fatal("工具定义漂移")
			}
			prefix := captured[i].Messages[0].Content
			old := prefix + "\n\n## 工具定义\n" + fastLoop.SchemaText()
			t.Logf("对照含工具段 %d bytes/%d tokens，实际 %d bytes/%d tokens", len(old), corecontext.EstimateTokens(old), len(prefix), corecontext.EstimateTokens(prefix))
			if captured[i].Messages[0] != captured[0].Messages[0] {
				t.Fatalf("OpenAI wire 第 %d 轮 Zone 1 漂移", i+1)
			}
			if captured[i].Messages[1] != captured[0].Messages[1] {
				t.Fatalf("OpenAI wire 第 %d 轮 Zone 2 漂移", i+1)
			}
			if strings.Contains(captured[i].Messages[0].Content, "live_status") || !strings.Contains(captured[i].Messages[0].Content, "短句回应") {
				t.Fatalf("Zone 1 重复工具或缺静态快照：%s", captured[i].Messages[0].Content)
			}
		}
		if len(captured[2].Messages) != len(captured[1].Messages)+2 {
			t.Fatalf("第 3 轮应严格追加 2 条历史消息：turn2=%d turn3=%d", len(captured[1].Messages), len(captured[2].Messages))
		}
		for idx := 0; idx < len(captured[1].Messages)-1; idx++ {
			if captured[2].Messages[idx] != captured[1].Messages[idx] {
				t.Fatalf("OpenAI wire Zone 3 历史消息[%d]发生篡改", idx)
			}
		}
	})

	t.Run("json_react_tool_chain_4zone", func(t *testing.T) {
		ctx := context.Background()
		backend := inmem.New()
		jsonR := &promptCaptureJSONToolReasoner{}
		reg, err := toolruntime.NewRegistry(toolruntime.Tool{
			Name: "live_status", Description: "查在线状态", Risk: policy.RiskRead,
			Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
				return toolruntime.Output{Summary: "在线", Verified: true}, nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		loop, err := toolruntime.New(jsonR, reg, toolruntime.FastMaxSteps, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		growthSrc := &promptGrowthStub{
			state: func(q corecontext.GrowthPromptQuery) corecontext.GrowthPromptState {
				return corecontext.GrowthPromptState{
					StaticSnapshot: corecontext.GrowthStaticSnapshot{
						SnapshotID: "ps-json-1", ContentSHA256: "4444444444444444444444444444444444444444444444444444444444444444",
						RenderedStaticBlock: "L0_CORE core \"底线不可改\"",
					},
					Scope:     corecontext.GrowthScopeState{VerifiedScope: event.ScopeRoom, PersonID: "p-json", BindingVersion: 1, RelationVersion: "rj-1"},
					Relations: []corecontext.GrowthRelationItem{{ID: "rj", Scope: event.ScopeRoom, CanonicalKey: "rel.j", Statement: "JSON 熟人", Version: 1}},
				}
			},
		}
		compiler, err := corecontext.NewCompiler(contextproviders.All(contextproviders.Deps{
			GrowthPrompt: growthSrc, Persona: pack, SelfID: "fish", Self: backend.Self, Now: func() time.Time { return baseNow },
		}), nil, 12000, func() time.Time { return baseNow })
		if err != nil {
			t.Fatal(err)
		}
		sender := dryrun.New()
		rules := policy.DefaultActionPolicy()
		rules.AutoApproveLive = true
		dispatcher, err := action.NewDispatcher(backend.Actions, sender, rules, func() time.Time { return baseNow })
		if err != nil {
			t.Fatal(err)
		}
		pool, err := worker.New(ctx, worker.Deps{
			Persona: pack, Compiler: compiler, Contexts: backend.Contexts, Events: backend.EventLog,
			Attention: backend.Attention, Dispatcher: dispatcher, Ingest: nopIngestor{},
			Reasoner: jsonR, FastToolLoop: loop, SelfID: "fish", SelfName: "肥鱼",
			Workers: 1, Queue: 8, Metrics: obs.NewMetrics(32), Now: func() time.Time { return baseNow },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		sc := scene.New(scene.Thread{ID: "live:300", Kind: scene.KindRoom, Channel: event.ChannelLive, CreatedAt: baseNow})
		if err := pool.Submit(ctx, attention.Opportunity{
			ID: "opp-json-1", ThreadID: sc.ThreadID, Channel: event.ChannelLive, Kind: attention.KindDirect,
			AddresseeID: "u-3", EventIDs: []string{"ev-j1"}, Mode: action.ModeFast, CreatedAt: baseNow, Deadline: baseNow.Add(time.Minute),
			Triggers: []attention.Trigger{{EventID: "ev-j1", ActorID: "u-3", Text: "JSON工具链测试", OccurredAt: baseNow}},
		}, sc); err != nil {
			t.Fatal(err)
		}
		if err := pool.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		jsonR.mu.Lock()
		defer jsonR.mu.Unlock()
		if len(jsonR.requests) == 0 {
			t.Fatal("JSON ReAct 未调用模型")
		}
		req := jsonR.requests[0]
		if len(req.CacheBreakpoints) != 2 || len(req.Messages) < 3 || !bytes.Contains([]byte(req.System), []byte("底线不可改")) || !strings.Contains(req.User, "JSON 熟人") {
			t.Fatalf("JSON ReAct 未正确接入 4-Zone 布局：bps=%v sys=%q user=%q", req.CacheBreakpoints, req.System, req.User)
		}
	})
}
