package worker

import (
	"context"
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
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type m47ScriptToolReasoner struct {
	mu         sync.Mutex
	toolReqs   []reasoner.ToolRequest
	genReqs    []reasoner.Request
	toolFn     func(reasoner.ToolRequest) (reasoner.ToolResponse, error)
	generateFn func(reasoner.Request) (reasoner.Response, error)
}

func (m *m47ScriptToolReasoner) GenerateTools(_ context.Context, req reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	m.mu.Lock()
	m.toolReqs = append(m.toolReqs, req)
	fn := m.toolFn
	m.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return reasoner.ToolResponse{Text: "默认工具回复", FinishReason: "stop"}, nil
}

func (m *m47ScriptToolReasoner) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	m.mu.Lock()
	m.genReqs = append(m.genReqs, req)
	fn := m.generateFn
	m.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return reasoner.Response{Text: "默认生成回复", FinishReason: "stop"}, nil
}

func makeEligiblePrivateEvent(id, threadID string, ch event.Channel, actorID, text string, now time.Time) event.Event {
	ev := event.Event{
		ID: id, Source: "synthetic", ThreadID: threadID, Channel: ch,
		Scope: event.ScopeUserPrivate, ActorID: actorID, ActorName: "合成私聊用户",
		Kind: event.KindMessage, Text: text, OccurredAt: now, ReceivedAt: now,
	}
	if ch == event.ChannelDM {
		ev = event.AttachDMProvenance(ev, event.NewEligibleDMProvenance("fish", actorID, "msg-"+id, now))
	}
	return ev
}

func TestM47PrivateChatBudgetAndTruncationGuards(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)

	for _, chCase := range []struct {
		name      string
		channel   event.Channel
		threadFmt func(peer string) string
	}{
		{"bili_dm", event.ChannelDM, func(peer string) string { return "dm:fish:" + peer }},
		{"qq_private", event.ChannelQQ, func(peer string) string { return "qq:fish:private:" + peer }},
	} {
		t.Run(chCase.name+"_direct_and_degraded_fast_truncated_blocked", func(t *testing.T) {
			threadID := chCase.threadFmt("u1")
			backend := inmem.New()
			sender := dryrun.NewWithClock(func() time.Time { return now })
			rules := policy.DefaultActionPolicy()
			rules.AutoApproveDM = true
			dispatcher, err := action.NewDispatcher(backend.Actions, sender, rules, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			compiler, err := corecontext.NewCompiler([]corecontext.Provider{staticTriggerProvider{}}, nil, 4000, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			ev := makeEligiblePrivateEvent("ev-priv-"+chCase.name, threadID, chCase.channel, "u1", "今晚聊点什么好呀", now)
			if _, err := backend.EventLog.Append(ctx, ev); err != nil {
				t.Fatal(err)
			}

			var overlong bool
			var sawStrongMax, sawFastMax int
			strongModel := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
				sawStrongMax = req.MaxTokens
				checkPrivateTask(t, req.User, ev.Text)
				// 触发 Strong -> Fast 降级，验证降级 Fast 路径同样提高预算且阻止截断交付
				return reasoner.Response{}, &reasoner.Error{Code: "timeout", Retryable: true}
			})
			fastModel := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
				sawFastMax = req.MaxTokens
				checkPrivateTask(t, req.User, ev.Text)
				if overlong {
					if req.Purpose == "reflection" {
						return reasoner.Response{}, context.DeadlineExceeded
					}
					return reasoner.Response{Text: strings.Repeat("鱼", 500) + "。", FinishReason: "stop"}, nil
				}
				return reasoner.Response{Text: "说到一半被截断的私聊残句", FinishReason: "length"}, nil
			})

			metrics := obs.NewMetrics(64)
			pool, err := New(ctx, Deps{
				Persona: persona.Pack{Soul: "合成鱼"}, Compiler: compiler, Contexts: backend.Contexts,
				Events: backend.EventLog, Attention: backend.Attention, Dispatcher: dispatcher,
				Ingest: noopIngest{}, Reasoner: fastModel, StrongReasoner: strongModel,
				SelfID: "fish", SelfName: "鱼", Workers: 1, Queue: 8, MaxReplyTokens: 300,
				Metrics: metrics, Now: func() time.Time { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()

			op := attention.Opportunity{
				ID: "opp-priv-" + chCase.name, ThreadID: threadID, Channel: chCase.channel,
				Kind: attention.KindDirect, AddresseeID: "u1", Mode: action.ModeDeep,
				EventIDs: []string{ev.ID},
				Status:   attention.StatusOpen, CreatedAt: now, Deadline: now.Add(time.Minute),
				Triggers: []attention.Trigger{{EventID: ev.ID, Text: ev.Text, ActorID: "u1", OccurredAt: now}},
			}
			if err := backend.Attention.SaveOpportunity(ctx, op); err != nil {
				t.Fatal(err)
			}
			if err := pool.Submit(ctx, op, scene.Scene{ThreadID: threadID, Channel: chCase.channel, Kind: scene.KindDM, LastSeq: 1}); err != nil {
				t.Fatal(err)
			}
			if err := pool.Wait(ctx); err != nil {
				t.Fatal(err)
			}

			if sawStrongMax < 1024 || sawFastMax < 1024 {
				t.Fatalf("%s 私聊 Strong/Fast 预算应 >= 1024，实际 strong=%d fast=%d", chCase.name, sawStrongMax, sawFastMax)
			}
			if stats := sender.Stats(); stats.Sent != 0 {
				t.Fatalf("%s 私聊截断残句绝不可交付，实际 sent=%d", chCase.name, stats.Sent)
			}
			reasons, _ := metrics.NonDeliverySnapshot()
			if reasons["private_reply_truncated"] != 1 {
				t.Fatalf("%s 应记录 private_reply_truncated，实际 %+v", chCase.name, reasons)
			}

			overlong = true
			op.ID += "-long"
			if err := backend.Attention.SaveOpportunity(ctx, op); err != nil {
				t.Fatal(err)
			}
			if err := pool.Submit(ctx, op, scene.Scene{ThreadID: threadID, Channel: chCase.channel, Kind: scene.KindDM, LastSeq: 1}); err != nil {
				t.Fatal(err)
			}
			if err := pool.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if r, _ := metrics.NonDeliverySnapshot(); r["private_reply_truncated"] != 2 || sender.Stats().Sent != 0 {
				t.Fatalf("stop 超长草稿不得硬切后交付，sent=%d reasons=%v", sender.Stats().Sent, r)
			}
		})

		t.Run(chCase.name+"_tool_loop_truncated_keeps_direct_reply", func(t *testing.T) {
			threadID := chCase.threadFmt("u2")
			backend := inmem.New()
			sender := dryrun.NewWithClock(func() time.Time { return now })
			rules := policy.DefaultActionPolicy()
			rules.AutoApproveDM = true
			dispatcher, err := action.NewDispatcher(backend.Actions, sender, rules, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			compiler, err := corecontext.NewCompiler([]corecontext.Provider{staticTriggerProvider{}}, nil, 4000, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			ev := makeEligiblePrivateEvent("ev-tool-"+chCase.name, threadID, chCase.channel, "u2", "我们上次聊到几点？", now)
			if _, err := backend.EventLog.Append(ctx, ev); err != nil {
				t.Fatal(err)
			}

			const answer = "昨晚八点左右，隔了大概十四小时。"
			model := &m47ScriptToolReasoner{
				toolFn: func(req reasoner.ToolRequest) (reasoner.ToolResponse, error) {
					return reasoner.ToolResponse{Text: "工具链截断残句", FinishReason: "length"}, nil
				},
				generateFn: func(req reasoner.Request) (reasoner.Response, error) {
					if req.Purpose == "reflection" {
						t.Error("私聊不得用反思覆盖主回复")
						// 模拟后置模型被旧话题带偏。
						return reasoner.Response{Text: "我当然记得咱们定好的暗号呀，下次见面一定稳稳对上！", FinishReason: "stop"}, nil
					}
					return reasoner.Response{Text: answer, FinishReason: "stop"}, nil
				},
			}
			reg, err := toolruntime.NewRegistry(toolruntime.Tool{
				Name: "dummy_read", Description: "合成只读工具", Risk: policy.RiskRead,
				Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
					return toolruntime.Output{Summary: "ok", Verified: true}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			loop, err := toolruntime.New(model, reg, 3, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}

			pool, err := New(ctx, Deps{
				Persona: persona.Pack{Soul: "合成鱼"}, Compiler: compiler, Contexts: backend.Contexts,
				Events: backend.EventLog, Attention: backend.Attention, Dispatcher: dispatcher,
				Ingest: noopIngest{}, Reasoner: model, StrongReasoner: model, StrongToolLoop: loop,
				SelfID: "fish", SelfName: "鱼", Workers: 1, Queue: 8, MaxReplyTokens: 300,
				Now: func() time.Time { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()

			op := attention.Opportunity{
				ID: "opp-tool-" + chCase.name, ThreadID: threadID, Channel: chCase.channel,
				Kind: attention.KindDirect, AddresseeID: "u2", Mode: action.ModeDeep,
				EventIDs: []string{ev.ID},
				Status:   attention.StatusOpen, CreatedAt: now, Deadline: now.Add(time.Minute),
				Triggers: []attention.Trigger{{EventID: ev.ID, Text: ev.Text, ActorID: "u2", OccurredAt: now}},
			}
			if err := backend.Attention.SaveOpportunity(ctx, op); err != nil {
				t.Fatal(err)
			}
			if err := pool.Submit(ctx, op, scene.Scene{ThreadID: threadID, Channel: chCase.channel, Kind: scene.KindDM, LastSeq: 1}); err != nil {
				t.Fatal(err)
			}
			if err := pool.Wait(ctx); err != nil {
				t.Fatal(err)
			}

			if len(model.toolReqs) == 0 || model.toolReqs[0].MaxTokens < 1024 {
				t.Fatalf("%s 工具链私聊预算应 >= 1024，实际 %+v", chCase.name, model.toolReqs)
			}
			checkPrivateTask(t, model.toolReqs[0].Question, ev.Text)
			acts, err := backend.Actions.ListActions(ctx, action.StatusAcked, 10)
			if err != nil || len(acts) != 1 {
				t.Fatalf("%s 工具截断后应回退完整生成并交付，实际 acts=%+v err=%v", chCase.name, acts, err)
			}
			if strings.Contains(acts[0].Text, "工具链截断残句") {
				t.Fatalf("%s 绝不应交付工具链截断残句: %q", chCase.name, acts[0].Text)
			}
			want := answer
			if chCase.channel == event.ChannelQQ {
				want = strings.TrimSuffix(want, "。")
			}
			if acts[0].Text != want {
				t.Fatalf("%s 必须保留主回复，实际: %q", chCase.name, acts[0].Text)
			}
		})

		t.Run(chCase.name+"_json_react_truncated_fallback", func(t *testing.T) {
			threadID := chCase.threadFmt("u3")
			backend := inmem.New()
			sender := dryrun.NewWithClock(func() time.Time { return now })
			rules := policy.DefaultActionPolicy()
			rules.AutoApproveDM = true
			dispatcher, err := action.NewDispatcher(backend.Actions, sender, rules, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			compiler, err := corecontext.NewCompiler([]corecontext.Provider{staticTriggerProvider{}}, nil, 4000, func() time.Time { return now })
			if err != nil {
				t.Fatal(err)
			}
			ev := makeEligiblePrivateEvent("ev-react-"+chCase.name, threadID, chCase.channel, "u3", "陪我聊聊今天的安排", now)
			if _, err := backend.EventLog.Append(ctx, ev); err != nil {
				t.Fatal(err)
			}

			var reactMax int
			// 使用不实现 ToolReasoner 的 llm.Fake 走 JSON ReAct 工具路径，验证截断检测与完整草稿回退
			jsonModel := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
				switch req.Purpose {
				case "tool_react":
					reactMax = req.MaxTokens
					checkPrivateTask(t, req.User, ev.Text)
					comp := req.MaxTokens
					// 无 finish_reason 但满额消耗预算 -> 必须被判截断，不交付
					return reasoner.Response{
						Text:             `{"action":"final","final":"JSON工具满额残句"}`,
						FinishReason:     "",
						CompletionTokens: comp,
						Usage:            reasoner.Usage{CompletionTokens: &comp},
					}, nil
				case "reflection":
					t.Error("私聊不应反思")
					return reasoner.Response{Text: "反思说到一半截断", FinishReason: "max_tokens"}, nil
				default:
					return reasoner.Response{Text: "今天的安排我都记着呢，慢慢来不着急！", FinishReason: "stop"}, nil
				}
			})
			reg, err := toolruntime.NewRegistry(toolruntime.Tool{
				Name: "dummy_read", Description: "合成只读工具", Risk: policy.RiskRead,
				Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
					return toolruntime.Output{Summary: "ok", Verified: true}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			loop, err := toolruntime.New(jsonModel, reg, 3, 5*time.Second)
			if err != nil {
				t.Fatal(err)
			}
			pool, err := New(ctx, Deps{
				Persona: persona.Pack{Soul: "合成鱼"}, Compiler: compiler, Contexts: backend.Contexts,
				Events: backend.EventLog, Attention: backend.Attention, Dispatcher: dispatcher,
				Ingest: noopIngest{}, Reasoner: jsonModel, StrongReasoner: jsonModel, StrongToolLoop: loop,
				SelfID: "fish", SelfName: "鱼", Workers: 1, Queue: 8, MaxReplyTokens: 300,
				Now: func() time.Time { return now },
			})
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()

			op := attention.Opportunity{
				ID: "opp-react-" + chCase.name, ThreadID: threadID, Channel: chCase.channel,
				Kind: attention.KindDirect, AddresseeID: "u3", Mode: action.ModeDeep,
				EventIDs: []string{ev.ID},
				Status:   attention.StatusOpen, CreatedAt: now, Deadline: now.Add(time.Minute),
				Triggers: []attention.Trigger{{EventID: ev.ID, Text: ev.Text, ActorID: "u3", OccurredAt: now}},
			}
			if err := backend.Attention.SaveOpportunity(ctx, op); err != nil {
				t.Fatal(err)
			}
			if err := pool.Submit(ctx, op, scene.Scene{ThreadID: threadID, Channel: chCase.channel, Kind: scene.KindDM, LastSeq: 1}); err != nil {
				t.Fatal(err)
			}
			if err := pool.Wait(ctx); err != nil {
				t.Fatal(err)
			}

			if reactMax < 1024 {
				t.Fatalf("%s JSON ReAct 私聊预算应 >= 1024，实际 %d", chCase.name, reactMax)
			}
			acts, err := backend.Actions.ListActions(ctx, action.StatusAcked, 10)
			if err != nil || len(acts) != 1 || acts[0].Text != "今天的安排我都记着呢，慢慢来不着急！" {
				t.Fatalf("%s 应拒绝 JSON ReAct 满额残句并保留完整草稿，实际 acts=%+v err=%v", chCase.name, acts, err)
			}
		})
	}

	t.Run("public_live_budget_and_truncation_boundary_unchanged", func(t *testing.T) {
		backend := inmem.New()
		sender := dryrun.NewWithClock(func() time.Time { return now })
		dispatcher, err := action.NewDispatcher(backend.Actions, sender, policy.DefaultActionPolicy(), func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		compiler, err := corecontext.NewCompiler([]corecontext.Provider{staticTriggerProvider{}}, nil, 4000, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		var sawLiveMax int
		metrics := obs.NewMetrics(64)
		pool, err := New(ctx, Deps{
			Persona: persona.Pack{Soul: "合成鱼"}, Compiler: compiler, Contexts: backend.Contexts,
			Events: backend.EventLog, Attention: backend.Attention, Dispatcher: dispatcher,
			Ingest: noopIngest{}, Reasoner: llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
				sawLiveMax = req.MaxTokens
				return reasoner.Response{Text: "公屏截断", FinishReason: "length"}, nil
			}),
			SelfID: "fish", SelfName: "鱼", Workers: 1, Queue: 8, MaxReplyTokens: 300,
			Metrics: metrics, Now: func() time.Time { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		op := attention.Opportunity{
			ID: "opp-live-bound", ThreadID: "live:room-1", Channel: event.ChannelLive, Kind: attention.KindDirect,
			AddresseeID: "u-live", Mode: action.ModeFast, Status: attention.StatusOpen, CreatedAt: now, Deadline: now.Add(time.Minute),
			Triggers: []attention.Trigger{{EventID: "ev-live-1", Text: "@鱼 你好", ActorID: "u-live", OccurredAt: now}},
		}
		if err := backend.Attention.SaveOpportunity(ctx, op); err != nil {
			t.Fatal(err)
		}
		if err := pool.Submit(ctx, op, scene.Scene{ThreadID: "live:room-1", Channel: event.ChannelLive, Kind: scene.KindRoom, LastSeq: 1}); err != nil {
			t.Fatal(err)
		}
		if err := pool.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		if sawLiveMax != 300 {
			t.Fatalf("公屏直播预算边界不得被私聊配置削弱，期望 300，实际 %d", sawLiveMax)
		}
		if r, _ := metrics.NonDeliverySnapshot(); r["live_reply_truncated"] != 1 {
			t.Fatalf("公屏直播截断仍应记录 live_reply_truncated，实际 %+v", r)
		}
	})
}

func checkPrivateTask(t *testing.T, prompt, trigger string) {
	t.Helper()
	if !strings.Contains(prompt, "一对一私聊") || !strings.Contains(prompt, trigger) || strings.Contains(prompt, "房间里的人") {
		t.Error("任务必须标识私聊并绑定当前触发消息")
	}
}

func TestM49QuotedReply(t *testing.T) {
	for input, want := range map[string]string{
		"“听说”后面呢？":      "“听说”后面呢？",
		"“纸月亮开花”——接上了。": "“纸月亮开花”——接上了。",
		"我也听说过“那条鲸”":    "我也听说过“那条鲸”",
		"“小船”和“风帆”":     "“小船”和“风帆”",
		"“今天晴天。”":       "今天晴天。",
		`"今天晴天。"`:       "今天晴天。",
	} {
		if got := normalizeReply(input); got != want {
			t.Errorf("normalizeReply(%q)=%q want %q", input, got, want)
		}
	}
}

func TestM49PrivateTaskFourZoneAndToolAnswer(t *testing.T) {
	op := attention.Opportunity{Channel: event.ChannelQQ, EventIDs: []string{"a", "b"}, Triggers: []attention.Trigger{{Text: "还有件事"}, {Text: "我们约过看鲸吗？"}}}
	snap := corecontext.Snapshot{Rendered: strings.Repeat("旧暗号", 1000), PromptPlan: &corecontext.FourZonePrompt{Active: true, Zone2Session: "旧暗号"}}
	req := buildReplyReasonerRequest("合成鱼", snap, op, 1024, 40, true, 0.8, nil)
	checkPrivateTask(t, req.User, "还有件事；我们约过看鲸吗？")
	checkPrivateTask(t, req.Messages[len(req.Messages)-1].Content, "还有件事；我们约过看鲸吗？")
	const draft = "我没想起这件事，你还记得是在哪儿说的吗？"
	// 无后置模型依赖，合并消息与工具证据均不得触发二次生成。
	if got := (&Pool{}).reflectReply(context.Background(), snap, op, true, draft, true); got != draft {
		t.Fatalf("工具终答被覆盖：%q", got)
	}
	if shouldReflect(op, draft, false) || strings.Contains(buildReplyTaskPrompt(op, 40, false), "一对一私聊") {
		t.Fatal("QQ 群聊应跳过普通回复反思且保留公开场景")
	}
}
