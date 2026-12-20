package worker_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"RaiseMyFish/internal/runtime/worker"
)

func TestSelectRouteTierDeterministic(t *testing.T) {
	cases := []struct {
		name      string
		op        attention.Opportunity
		sceneKind scene.Kind
		isPrivate bool
		wantTier  toolruntime.Tier
		wantSteps int
	}{
		{
			name:      "live 弹幕走 Fast",
			op:        attention.Opportunity{Channel: event.ChannelLive, ThreadID: "live:100", Kind: attention.KindDirect, Triggers: []attention.Trigger{{Text: "晚上好呀"}}},
			sceneKind: scene.KindRoom,
			wantTier:  toolruntime.TierFast,
			wantSteps: toolruntime.FastMaxSteps,
		},
		{
			name:      "live 主动插话保持 Fast 且 0 步",
			op:        attention.Opportunity{Channel: event.ChannelLive, ThreadID: "live:100", Kind: attention.KindLiveRoom, Triggers: []attention.Trigger{{Text: "记得刚才那个操作吗"}}},
			sceneKind: scene.KindRoom,
			wantTier:  toolruntime.TierFast,
			wantSteps: 0,
		},
		{
			name:      "qq_group 普通消息走 Fast",
			op:        attention.Opportunity{Channel: event.ChannelQQ, ThreadID: "qq:group:999", Kind: attention.KindDirect, Triggers: []attention.Trigger{{Text: "今晚玩什么"}}},
			sceneKind: scene.KindQQ,
			wantTier:  toolruntime.TierFast,
			wantSteps: toolruntime.FastMaxSteps,
		},
		{
			name:      "普通 comment 走 Fast",
			op:        attention.Opportunity{Channel: event.ChannelComment, ThreadID: "comment:1", Kind: attention.KindDirect, Triggers: []attention.Trigger{{Text: "这期视频真好看"}}},
			sceneKind: scene.KindThread,
			wantTier:  toolruntime.TierFast,
			wantSteps: toolruntime.FastMaxSteps,
		},
		{
			name:      "dm 私信走 Strong",
			op:        attention.Opportunity{Channel: event.ChannelDM, ThreadID: "dm:u1", Kind: attention.KindDirect, Triggers: []attention.Trigger{{Text: "你好"}}},
			sceneKind: scene.KindDM,
			isPrivate: true,
			wantTier:  toolruntime.TierStrong,
			wantSteps: toolruntime.StrongMaxSteps,
		},
		{
			name:      "qq_private 私聊走 Strong",
			op:        attention.Opportunity{Channel: event.ChannelQQ, ThreadID: "qq:private:u2", Kind: attention.KindDirect, Triggers: []attention.Trigger{{Text: "在吗"}}},
			sceneKind: scene.KindDM,
			isPrivate: true,
			wantTier:  toolruntime.TierStrong,
			wantSteps: toolruntime.StrongMaxSteps,
		},
		{
			name:      "公开 comment 要求详细解释走 Strong",
			op:        attention.Opportunity{Channel: event.ChannelComment, ThreadID: "comment:2", Kind: attention.KindDirect, Triggers: []attention.Trigger{{Text: "@鱼 展开讲讲这个机制"}}},
			sceneKind: scene.KindThread,
			wantTier:  toolruntime.TierStrong,
			wantSteps: toolruntime.StrongMaxSteps,
		},
		{
			name:      "公开 live 弹幕询问回忆历史走 Strong",
			op:        attention.Opportunity{Channel: event.ChannelLive, ThreadID: "live:100", Kind: attention.KindDirect, Triggers: []attention.Trigger{{Text: "@鱼 你还记得上次我们聊过什么吗"}}},
			sceneKind: scene.KindRoom,
			wantTier:  toolruntime.TierStrong,
			wantSteps: toolruntime.StrongMaxSteps,
		},
		{
			name:      "qq_group 要求细说走 Strong",
			op:        attention.Opportunity{Channel: event.ChannelQQ, ThreadID: "qq:group:999", Kind: attention.KindDirect, Triggers: []attention.Trigger{{Text: "@鱼 细说一下以前的事"}}},
			sceneKind: scene.KindQQ,
			wantTier:  toolruntime.TierStrong,
			wantSteps: toolruntime.StrongMaxSteps,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := worker.SelectRouteTier(tc.op, tc.sceneKind, tc.isPrivate)
			if got.Tier != tc.wantTier || got.MaxSteps != tc.wantSteps {
				t.Fatalf("SelectRouteTier() = %+v, want tier=%s steps=%d", got, tc.wantTier, tc.wantSteps)
			}
		})
	}
}

func TestShouldDegradeStrongToFastBoundary(t *testing.T) {
	should := []error{
		context.DeadlineExceeded,
		&reasoner.Error{Code: "timeout", Retryable: true},
		&reasoner.Error{Code: "http_500", Retryable: true},
		&reasoner.Error{Code: "http_502", Retryable: true},
		&reasoner.Error{Code: "http_503", Retryable: true},
		&reasoner.Error{Code: "http_504", Retryable: true},
		&reasoner.Error{Code: "network_timeout", Retryable: true},
	}
	for _, err := range should {
		if !worker.ShouldDegradeStrongToFast(err) {
			t.Errorf("错误 %v 应触发 Strong→Fast 降级", err)
		}
	}
	shouldNot := []error{
		nil,
		context.Canceled,
		&reasoner.Error{Code: "http_400", Retryable: false},
		&reasoner.Error{Code: "http_401", Retryable: false},
		&reasoner.Error{Code: "http_422", Retryable: false},
		&reasoner.Error{Code: "provider_invalid", Retryable: false},
		&reasoner.Error{Code: "parse_response", Retryable: false},
		&reasoner.Error{Code: "not_configured", Retryable: false},
		errors.New("ordinary business error"),
	}
	for _, err := range shouldNot {
		if worker.ShouldDegradeStrongToFast(err) {
			t.Errorf("错误 %v 不应触发 Strong→Fast 降级", err)
		}
	}
}

type captureNativeReasoner struct {
	mu           sync.Mutex
	modelName    string
	toolPrefixes [][]byte
	genCalls     int
	toolCalls    int
	onGen        func(reasoner.Request) (reasoner.Response, error)
	onTools      func(reasoner.ToolRequest) (reasoner.ToolResponse, error)
}

func (c *captureNativeReasoner) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	c.mu.Lock()
	c.genCalls++
	c.mu.Unlock()
	if c.onGen != nil {
		return c.onGen(req)
	}
	return reasoner.Response{
		Text: "默认回复。", Model: c.modelName,
		Usage: reasoner.Usage{PromptTokens: obs.IntPtr(100), CachedPromptTokens: obs.IntPtr(80), CompletionTokens: obs.IntPtr(20)},
	}, nil
}

func (c *captureNativeReasoner) GenerateTools(_ context.Context, req reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	prefixBytes, _ := json.Marshal(struct {
		System string                    `json:"system"`
		Tools  []reasoner.ToolDefinition `json:"tools"`
	}{System: req.System, Tools: req.Tools})
	c.mu.Lock()
	c.toolCalls++
	c.toolPrefixes = append(c.toolPrefixes, prefixBytes)
	c.mu.Unlock()
	if c.onTools != nil {
		return c.onTools(req)
	}
	return reasoner.ToolResponse{
		Text: "工具回复。", Model: c.modelName,
		Usage: reasoner.Usage{PromptTokens: obs.IntPtr(200), CachedPromptTokens: obs.IntPtr(150), CompletionTokens: obs.IntPtr(30)},
	}, nil
}

type nopIngestor struct{}

func (nopIngestor) Ingest(_ context.Context, e event.Event) (event.AppendResult, error) {
	return event.AppendResult{Event: e, Inserted: true}, nil
}

type nopContextProvider struct{}

func (nopContextProvider) Section() corecontext.Section { return corecontext.SectionTrigger }
func (nopContextProvider) Provide(context.Context, corecontext.Request) (corecontext.SectionData, error) {
	return corecontext.SectionData{Section: corecontext.SectionTrigger, Text: "测试触发"}, nil
}

func newRoutingTestHarness(t *testing.T, fastR, strongR reasoner.Reasoner, fastLoop, strongLoop *toolruntime.Loop) (*worker.Pool, *inmem.Backend, *dryrun.Sender, *obs.Metrics) {
	t.Helper()
	backend := inmem.New()
	sender := dryrun.New()
	rules := policy.DefaultActionPolicy()
	rules.AutoApproveLive = true
	rules.AutoApproveComment = true
	rules.AutoApproveDM = true
	dispatcher, err := action.NewDispatcher(backend.Actions, sender, rules, nil)
	if err != nil {
		t.Fatal(err)
	}
	compiler, err := corecontext.NewCompiler([]corecontext.Provider{nopContextProvider{}}, nil, 4000, nil)
	if err != nil {
		t.Fatal(err)
	}
	metrics := obs.NewMetrics(256)
	usage := &obs.UsageRecorder{Store: backend.Usage, Metrics: metrics}
	pack := persona.Pack{Soul: "你是测试肥鱼。"}
	pool, err := worker.New(context.Background(), worker.Deps{
		Persona: pack, Compiler: compiler, Contexts: backend.Contexts,
		Events: backend.EventLog, Attention: backend.Attention, Dispatcher: dispatcher,
		Ingest: nopIngestor{}, Reasoner: fastR, StrongReasoner: strongR,
		SelfID: "fish", SelfName: "鱼", Workers: 1, Queue: 16,
		Metrics: metrics, Usage: usage,
		DefaultModel: "fast-llm", StrongModel: "strong-llm",
		FastToolLoop: fastLoop, StrongToolLoop: strongLoop,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, backend, sender, metrics
}

func TestWorkerDualTierRoutingAndStaticPrefixByteIdentity(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()

	fastR := &captureNativeReasoner{modelName: "fast-llm"}
	strongR := &captureNativeReasoner{modelName: "strong-llm"}

	fastReg, err := toolruntime.NewRegistry(
		toolruntime.Tool{Name: "live_status", Description: "查在线状态", Risk: policy.RiskRead, Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			return toolruntime.Output{Summary: "在线", Verified: true}, nil
		}},
		toolruntime.Tool{Name: "get_recent_timeline", Description: "查最近时间线", Risk: policy.RiskRead, Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			return toolruntime.Output{Summary: "刚聊过猫", Verified: true}, nil
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	strongReg, err := toolruntime.NewRegistry(
		toolruntime.Tool{Name: "recall_experiences", Description: "检索历史经历", Risk: policy.RiskRead, Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			return toolruntime.Output{Summary: "历史经历：爱玩拼图", Verified: true}, nil
		}},
		toolruntime.Tool{Name: "get_person_context", Description: "检索人物上下文", Risk: policy.RiskRead, Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			return toolruntime.Output{Summary: "老朋友", Verified: true}, nil
		}},
		toolruntime.Tool{Name: "get_recent_timeline", Description: "查最近时间线", Risk: policy.RiskRead, Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
			return toolruntime.Output{Summary: "最近记录", Verified: true}, nil
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	fastLoop, _ := toolruntime.New(fastR, fastReg, toolruntime.FastMaxSteps, 5*time.Second)
	strongLoop, _ := toolruntime.New(strongR, strongReg, toolruntime.StrongMaxSteps, 5*time.Second)

	pool, _, sender, metrics := newRoutingTestHarness(t, fastR, strongR, fastLoop, strongLoop)

	// 不同内容的 Fast（短弹幕、comment 与 qq_group），验证走 Fast 模型且前缀字节完全一致
	for i, tc := range []struct {
		id     string
		ch     event.Channel
		thread string
		kind   scene.Kind
		text   string
	}{
		{"fast-0", event.ChannelLive, "live:100", scene.KindRoom, "早呀"},
		{"fast-1", event.ChannelComment, "comment:1", scene.KindThread, "这期太好笑了"},
		{"fast-2", event.ChannelQQ, "qq:group:888", scene.KindQQ, "今晚播不播呀"},
	} {
		op := attention.Opportunity{
			ID: tc.id, ThreadID: tc.thread, Channel: tc.ch, Kind: attention.KindDirect,
			AddresseeID: "u-fast", Mode: action.ModeFast, CreatedAt: now, Deadline: now.Add(time.Minute),
			Triggers: []attention.Trigger{{EventID: tc.id, Text: tc.text, ActorID: "u-fast", OccurredAt: now}},
		}
		if err := pool.Submit(ctx, op, scene.Scene{ThreadID: tc.thread, Kind: tc.kind, LastSeq: int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
	}

	// 连续两条不同内容的 Strong（comment 明确要求细说 + qq_private），验证走 Strong 模型且前缀字节完全一致
	for i, tc := range []struct {
		id     string
		ch     event.Channel
		thread string
		kind   scene.Kind
		text   string
	}{
		{"strong-1", event.ChannelComment, "comment:2", scene.KindThread, "详细展开讲讲这个设定"},
		{"strong-2", event.ChannelQQ, "qq:private:u9", scene.KindDM, "你好呀"},
	} {
		op := attention.Opportunity{
			ID: tc.id, ThreadID: tc.thread, Channel: tc.ch, Kind: attention.KindDirect,
			AddresseeID: "u-strong", Mode: action.ModeDeep, CreatedAt: now, Deadline: now.Add(time.Minute),
			Triggers: []attention.Trigger{{EventID: tc.id, Text: tc.text, ActorID: "u-strong", OccurredAt: now}},
		}
		if err := pool.Submit(ctx, op, scene.Scene{ThreadID: tc.thread, Kind: tc.kind, LastSeq: int64(i + 10)}); err != nil {
			t.Fatal(err)
		}
	}

	if err := pool.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if sender.Stats().Sent != 5 {
		t.Fatalf("5 条路由任务应全部发出，实际 %+v", sender.Stats())
	}
	if len(fastR.toolPrefixes) != 3 {
		t.Fatalf("Fast 档应被调用 3 次，实际 %d", len(fastR.toolPrefixes))
	}
	if !bytes.Equal(fastR.toolPrefixes[0], fastR.toolPrefixes[1]) || !bytes.Equal(fastR.toolPrefixes[0], fastR.toolPrefixes[2]) {
		t.Fatal("Fast 档跨轮 System+Tools 静态前缀字节不一致")
	}
	if len(strongR.toolPrefixes) != 2 {
		t.Fatalf("Strong 档应被调用 2 次，实际 %d", len(strongR.toolPrefixes))
	}
	if !bytes.Equal(strongR.toolPrefixes[0], strongR.toolPrefixes[1]) {
		t.Fatal("Strong 档跨轮 System+Tools 静态前缀字节不一致")
	}
	if bytes.Equal(fastR.toolPrefixes[0], strongR.toolPrefixes[0]) {
		t.Fatal("Fast 精简工具目录与 Strong 完整工具目录不应相同")
	}
	rt := metrics.RoutingSnapshot()
	if rt[obs.TierFast].Turns != 3 || rt[obs.TierStrong].Turns != 2 {
		t.Fatalf("按 tier 轮次计数错误：%+v", rt)
	}
}

func TestWorkerStrongToFastDegradeOnTimeoutAnd5xxAndNoDegradeOn4xx(t *testing.T) {
	cases := []struct {
		name         string
		strongErr    error
		withToolLoop bool
		wantSent     int
		wantDegraded int64
		wantFastGen  int
	}{
		{
			name:         "Strong 单步 503 显式降级到 Fast",
			strongErr:    &reasoner.Error{Code: "http_503", Retryable: true},
			wantSent:     1,
			wantDegraded: 1,
			wantFastGen:  1,
		},
		{
			name:         "Strong 单步超时显式降级到 Fast",
			strongErr:    context.DeadlineExceeded,
			wantSent:     1,
			wantDegraded: 1,
			wantFastGen:  1,
		},
		{
			name:         "Strong 工具循环上游 502 显式降级到 Fast",
			strongErr:    &reasoner.Error{Code: "http_502", Retryable: true},
			withToolLoop: true,
			wantSent:     1,
			wantDegraded: 1,
			wantFastGen:  1,
		},
		{
			name:         "Strong 400 非瞬时错误不乱降级",
			strongErr:    &reasoner.Error{Code: "http_400", Retryable: false},
			wantSent:     0,
			wantDegraded: 0,
			wantFastGen:  0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now().UTC()
			fastGenCount := 0
			fastR := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
				if req.Purpose == "reply" {
					fastGenCount++
				}
				return reasoner.Response{
					Text: "Fast 兜底回复。", Model: "fast-llm",
					Usage: reasoner.Usage{PromptTokens: obs.IntPtr(60), CachedPromptTokens: obs.IntPtr(30), CompletionTokens: obs.IntPtr(10)},
				}, nil
			})
			strongR := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
				return reasoner.Response{}, tc.strongErr
			})

			var strongLoop *toolruntime.Loop
			if tc.withToolLoop {
				reg, err := toolruntime.NewRegistry(toolruntime.Tool{
					Name: "recall_experiences", Risk: policy.RiskRead,
					Run: func(context.Context, string, toolruntime.Scope) (toolruntime.Output, error) {
						return toolruntime.Output{Summary: "经历", Verified: true}, nil
					},
				})
				if err != nil {
					t.Fatal(err)
				}
				strongLoop, err = toolruntime.New(strongR, reg, toolruntime.StrongMaxSteps, 2*time.Second)
				if err != nil {
					t.Fatal(err)
				}
			}

			pool, backend, sender, metrics := newRoutingTestHarness(t, fastR, strongR, nil, strongLoop)
			op := attention.Opportunity{
				ID: "opp-" + tc.name, ThreadID: "qq:private:u1", Channel: event.ChannelQQ,
				Kind: attention.KindDirect, AddresseeID: "u1", Mode: action.ModeDeep,
				CreatedAt: now, Deadline: now.Add(time.Minute),
				Triggers: []attention.Trigger{{EventID: "ev-1", Text: "详细说说", ActorID: "u1", OccurredAt: now}},
			}
			if err := pool.Submit(ctx, op, scene.Scene{ThreadID: op.ThreadID, Kind: scene.KindDM, LastSeq: 1}); err != nil {
				t.Fatal(err)
			}
			if err := pool.Wait(ctx); err != nil {
				t.Fatal(err)
			}
			if sender.Stats().Sent != tc.wantSent {
				t.Fatalf("发送次数错误：got %d, want %d", sender.Stats().Sent, tc.wantSent)
			}
			if fastGenCount != tc.wantFastGen {
				t.Fatalf("Fast 兜底调用次数错误：got %d, want %d", fastGenCount, tc.wantFastGen)
			}
			rt := metrics.RoutingSnapshot()
			if rt[obs.TierStrong].DegradedCount != tc.wantDegraded {
				t.Fatalf("Strong degraded_count 错误：got %d, want %d", rt[obs.TierStrong].DegradedCount, tc.wantDegraded)
			}
			if tc.wantDegraded > 0 {
				rows, err := backend.Usage.ListUsage(ctx, obs.UsageQuery{Purpose: "reply_degraded_fast", Limit: 10})
				if err != nil || len(rows) != 1 || !rows[0].OK {
					t.Fatalf("降级兜底应落账 reply_degraded_fast：rows=%+v err=%v", rows, err)
				}
			}
		})
	}
}
