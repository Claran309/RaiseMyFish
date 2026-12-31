package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	gatesilence "RaiseMyFish/internal/runtime/silence"
)

// TestSilenceGateShadowModeZeroInterferenceInmem 验证 ShadowMode=true 时：
// 1. 端到端完整执行事件折叠、三级门控与审计记录（shadow_mode=true）；
// 2. 即使沉默门控判 stay_silent，也绝不改变既有 V2 发送行为，且永不调用主动提案入口。
func TestSilenceGateShadowModeZeroInterferenceInmem(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	sender := dryrun.New()
	var submitCalls atomic.Int32
	demo, err := NewDemo(ctx, DemoOptions{
		SelfID:   "fish-self",
		SelfName: "魔鱼",
		Sender:   sender,
		SilenceGate: &configv2.SilenceGate{
			Enabled:    true,
			ShadowMode: true,
		},
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			if req.Purpose == "gate_fast" {
				return reasoner.Response{Text: `{"action":"SILENT","proposition":"","silence_reason":"casual_chat","utility_score":0.2}`}, nil
			}
			return reasoner.Response{Text: "今晚一起看流星！"}, nil
		},
	})
	if err != nil {
		t.Fatalf("构造 Demo 应用失败: %v", err)
	}
	defer func() { _ = demo.Close(context.WithoutCancel(ctx)) }()
	demo.SilenceSubmit = func(context.Context, event.Delivery, gatesilence.Result) error {
		submitCalls.Add(1)
		return nil
	}

	runErr := make(chan error, 1)
	go func() { runErr <- demo.Run(ctx, 25*time.Millisecond) }()
	select {
	case <-demo.Started():
	case err := <-runErr:
		t.Fatalf("App.Run 提前退出: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("等待 App.Started 超时")
	}

	now := time.Now().UTC()
	// 1. 投递两条直播弹幕（含明确点名），即使门控侧判 SILENT，V2 既有发送链路仍必须正常发送
	if _, err := demo.Ingest(ctx, event.Event{
		ID: "evt-shadow-live-1", ThreadID: "live:room:77665", Channel: event.ChannelLive,
		Scope: event.ScopeRoom, ActorID: "熬夜煮泡面阿杰", ActorName: "熬夜煮泡面阿杰",
		AddresseeID: "fish-self", Kind: event.KindMessage, Text: "魔鱼今晚看流星吗",
		Salience: 1, OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := demo.Ingest(ctx, event.Event{
		ID: "evt-shadow-live-2", ThreadID: "live:room:77665", Channel: event.ChannelLive,
		Scope: event.ScopeRoom, ActorID: "晚风吹过南岸", ActorName: "晚风吹过南岸",
		Kind: event.KindMessage, Text: "外面起风了大家记得关窗",
		Salience: 0.4, OccurredAt: now.Add(time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}

	// 等待 V2 发送完成且影子审计落盘
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		sent := sender.Stats().Sent
		recs := demo.SilenceAuditRecords()
		if sent >= 1 && len(recs) >= 2 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	cancel()
	if err := <-runErr; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("App.Run 退出报错: %v", err)
	}

	if got := sender.Stats().Sent; got < 1 {
		t.Fatalf("ShadowMode=true 不应拦截既有 V2 发送，预期至少发送 1 条，实际: %d", got)
	}
	if submitCalls.Load() != 0 {
		t.Fatalf("ShadowMode=true 绝不可调用 SilenceSubmit，实际: %d", submitCalls.Load())
	}
	recs := demo.SilenceAuditRecords()
	if len(recs) == 0 {
		t.Fatal("ShadowMode=true 应记录完整的门控审计决策")
	}
	sawSilent := false
	for _, r := range recs {
		if !r.Shadow {
			t.Fatalf("ShadowMode=true 下审计记录必须标明 Shadow=true: %+v", r)
		}
		if r.Action == "stay_silent" && r.Reason != "" {
			sawSilent = true
		}
	}
	if !sawSilent {
		t.Fatalf("预期影子审计包含带原因码的 stay_silent 决策，实际: %+v", recs)
	}
}

// TestSilenceGateActiveModeSwitch 验证 shadow_mode=false 切换后的主动模式行为与安全护栏。
func TestSilenceGateActiveModeSwitch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// 1. 正常构造在 shadow_mode=false 时自动装配受控提案入口；缺失任一关键依赖仍必须拒绝启动（防绕过 ActionLedger）
	noSubmitApp, err := NewDemo(ctx, DemoOptions{
		SelfID:   "fish-self",
		SelfName: "魔鱼",
		SilenceGate: &configv2.SilenceGate{
			Enabled:    true,
			ShadowMode: false,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = noSubmitApp.Close(context.WithoutCancel(ctx)) }()
	if noSubmitApp.SilenceSubmit == nil {
		t.Fatal("shadow_mode=false 正常构造应自动装配 SilenceSubmit")
	}
	noSubmitApp.SilenceSubmit = nil
	if err := noSubmitApp.startSilenceGate(ctx); err == nil || !strings.Contains(err.Error(), "缺少提案入口") {
		t.Fatalf("shadow_mode=false 且缺少 SilenceSubmit 应拒绝启动，实际 err=%v", err)
	}
	noSubmitApp.SilenceSubmit = noSubmitApp.SubmitSilenceDecision
	noSubmitApp.silenceSubmitDefault = true
	origDisp := noSubmitApp.Dispatcher
	noSubmitApp.Dispatcher = nil
	if err := noSubmitApp.startSilenceGate(ctx); err == nil || !strings.Contains(err.Error(), "缺少动作调度器") {
		t.Fatalf("shadow_mode=false 且缺少 Dispatcher 应拒绝启动，实际 err=%v", err)
	}
	noSubmitApp.Dispatcher = origDisp
	noSubmitApp.Reasoner = nil
	if err := noSubmitApp.startSilenceGate(ctx); err == nil || !strings.Contains(err.Error(), "缺少推理模型") {
		t.Fatalf("缺少 Reasoner 应拒绝启动，实际 err=%v", err)
	}

	// 2. 设置 SilenceSubmit 后，shadow_mode=false 正常产出 Shadow=false 审计并回调提案入口
	var (
		mu         sync.Mutex
		submitted  []gatesilence.Result
		submitDone = make(chan struct{}, 1)
	)
	activeApp, err := NewDemo(ctx, DemoOptions{
		SelfID:   "fish-self",
		SelfName: "魔鱼",
		SilenceGate: &configv2.SilenceGate{
			Enabled:    true,
			ShadowMode: false,
		},
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			if req.Purpose == "gate_fast" {
				return reasoner.Response{Text: `{"action":"SPEAK","proposition":"今晚有双子座流星雨","utility_score":0.93}`}, nil
			}
			return reasoner.Response{Text: "抬头看看，今晚说不定能撞见流星！"}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = activeApp.Close(context.WithoutCancel(ctx)) }()
	activeApp.SilenceSubmit = func(_ context.Context, _ event.Delivery, out gatesilence.Result) error {
		mu.Lock()
		submitted = append(submitted, out)
		mu.Unlock()
		select {
		case submitDone <- struct{}{}:
		default:
		}
		return nil
	}

	runErr := make(chan error, 1)
	go func() { runErr <- activeApp.Run(ctx, 25*time.Millisecond) }()
	select {
	case <-activeApp.Started():
	case err := <-runErr:
		t.Fatalf("App.Run 提前退出: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("等待 App.Started 超时")
	}

	if _, err := activeApp.Ingest(ctx, event.Event{
		ID: "evt-active-live-1", ThreadID: "live:room:77665", Channel: event.ChannelLive,
		Scope: event.ScopeRoom, ActorID: "海盐芝士泡芙", ActorName: "海盐芝士泡芙",
		AddresseeID: "fish-self", Kind: event.KindMessage, Text: "魔鱼今晚有流星吗",
		Salience: 1, OccurredAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-submitDone:
	case <-time.After(5 * time.Second):
		t.Fatal("shadow_mode=false 模式下等待 SilenceSubmit 回调超时")
	}

	cancel()
	if err := <-runErr; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("App.Run 退出报错: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(submitted) == 0 || submitted[0].Shadow || submitted[0].Action != "speak" {
		t.Fatalf("主动模式提交结果异常: %+v", submitted)
	}
	recs := activeApp.SilenceAuditRecords()
	if len(recs) == 0 {
		t.Fatal("主动模式应写入审计记录")
	}
	for _, r := range recs {
		if r.Shadow {
			t.Fatalf("shadow_mode=false 下审计记录必须为 Shadow=false: %+v", r)
		}
	}
}

// TestSilenceGateShadowModePG17 在原生 PG17 上端到端验证：
// 配置 shadow_mode=true 后，App.Run 完整执行 event_outbox 折叠、三级门控与 gate_decision_log(shadow_mode=true) 落库，
// 且既有 V2 发送链路零拦截、零退化。
func TestSilenceGateShadowModePG17(t *testing.T) {
	ctx, pgStore, shadow := shadowDB(t)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cfg := configv2.Default()
	cfg.Persona.Dir = writeM3TestPersonaDir(t)
	cfg.Identity = configv2.Identity{SelfID: "fish-self", SelfName: "魔鱼", OwnerIDs: []string{"直播间掌柜"}}
	cfg.Web.Enabled = false
	cfg.Watch.Enabled = false
	cfg.LLM.Enabled = false
	cfg.Action.DryRun = true
	cfg.Action.AutoApproveLive = true
	cfg.SilenceGate = configv2.SilenceGate{Enabled: true, ShadowMode: true}

	a, err := newWithStores(runCtx, cfg, Stores{
		Events: pgStore.Events, Scenes: pgStore.Scenes, Self: pgStore.Self, Memory: pgStore.Memory,
		Actions: pgStore.Actions, Attention: pgStore.Attention, Contexts: pgStore.Contexts,
		Injections: pgStore.Injections, Operator: pgStore.Operator, Audit: pgStore.Audit,
		Usage: pgStore.Usage, Social: pgStore.Social, Jobs: pgStore.Jobs, Viewer: pgStore.Viewer,
		Perception: pgStore.Perception, ChannelModes: pgStore.ChannelModes, Continuity: pgStore.Continuity,
		Experiences: shadow,
	}, nil, pgStore.Ping)
	if err != nil {
		t.Fatalf("装配 PG17 App 失败: %v", err)
	}
	defer func() { _ = a.Close(context.WithoutCancel(ctx)) }()

	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(runCtx, 30*time.Millisecond) }()
	select {
	case <-a.Started():
	case err := <-runErr:
		t.Fatalf("PG17 App.Run 提前退出: %v", err)
	case <-time.After(8 * time.Second):
		t.Fatal("等待 PG17 App.Started 超时")
	}

	now := time.Now().UTC()
	// 1. 直播间点名弹幕：验证 V2 正常发送 + gate_decision_log(shadow_mode=true) 落库
	if _, err := a.Ingest(runCtx, event.Event{
		ID: "evt-pg-shadow-live-1", ThreadID: "live:room:77665", Channel: event.ChannelLive,
		Scope: event.ScopeRoom, ActorID: "烤冷面加俩蛋", ActorName: "烤冷面加俩蛋",
		AddresseeID: "fish-self", Kind: event.KindMessage, Text: "魔鱼今晚打算聊啥呀",
		Salience: 1, OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	// 2. 连续同窗涨粉事件（固定窗折叠）：验证 event_outbox 落库且非对话不进入影子决策
	for i, delta := range []int64{3, 4} {
		if err := shadow.Enqueue(runCtx, "直播间掌柜", event.Event{
			ID:            "evt-pg-follower-" + string(rune('a'+i)),
			Domain:        event.Account,
			Kind:          event.KindFollowerDelta,
			Scope:         event.ScopePublic,
			Channel:       event.ChannelLive,
			ThreadID:      "live:room:77665",
			Severity:      1,
			Delta:         delta,
			CoalesceKey:   "follower_5m",
			WindowSeconds: 1,
			OccurredAt:    now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		stats, ok := a.DryRunStats()
		var logCount int
		_ = pgStore.DB.WithContext(ctx).Raw("SELECT count(*) FROM gate_decision_log WHERE shadow_mode = true").Row().Scan(&logCount)
		if ok && stats.Sent >= 1 && logCount >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	cancel()
	if err := <-runErr; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("PG17 App.Run 退出报错: %v", err)
	}

	stats, ok := a.DryRunStats()
	if !ok || stats.Sent < 1 {
		t.Fatalf("PG17 ShadowMode=true 不应拦截既有 V2 发送，stats=%+v ok=%v", stats, ok)
	}
	var shadowRows, activeRows int
	shadowCheck(t, pgStore.DB.WithContext(ctx).Raw("SELECT count(*) FROM gate_decision_log WHERE shadow_mode = true").Row().Scan(&shadowRows))
	shadowCheck(t, pgStore.DB.WithContext(ctx).Raw("SELECT count(*) FROM gate_decision_log WHERE shadow_mode = false").Row().Scan(&activeRows))
	var nonConversation int
	shadowCheck(t, pgStore.DB.WithContext(ctx).Raw("SELECT count(*) FROM gate_decision_log WHERE shadow_mode AND domain <> 'conversation'").Row().Scan(&nonConversation))
	if nonConversation != 0 {
		t.Fatal("非对话进入影子决策")
	}
	if shadowRows < 1 || activeRows != 0 {
		t.Fatalf("PG17 gate_decision_log 影子记录异常: shadow=%d active=%d", shadowRows, activeRows)
	}
	var foldedCount int
	shadowCheck(t, pgStore.DB.WithContext(ctx).Raw("SELECT count(*) FROM event_outbox WHERE kind = ?", string(event.KindFollowerDelta)).Row().Scan(&foldedCount))
	if foldedCount != 2 {
		t.Fatalf("PG17 event_outbox 应完整保留 2 条涨粉入队记录，实际: %d", foldedCount)
	}
}

func writeM3TestPersonaDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"meta.yaml":       "name: moyu-test\nversion: \"1.0\"\nchannels:\n  - live\n  - comment\n  - dm\n  - qq_private\n  - qq_group\n",
		"constitution.md": "- 严禁泄露用户私密信息。\n- 不得编造未发生的离线经历。\n",
		"soul.md":         "你是一条温柔又有点俏皮的陪伴小鱼。",
		"rules.md":        "事实高于人格；私密不外泄；不知道就说不知道。",
		"samples.md":      "嗯，我在。",
		"context.md":      "## live\n直播间口径：短句轻快。\n\n## comment\n评论区口径：简洁友好。\n\n## dm\n私信口径：温柔细致。\n\n## qq_private\nQQ私聊口径：自然陪伴。\n\n## qq_group\nQQ群聊口径：轻松克制。\n",
	}
	for rel, body := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestQQGroupOrdinaryQuestionSilent(t *testing.T) {
	for _, shadow := range []bool{true, false} {
		t.Run(map[bool]string{true: "影子", false: "主动"}[shadow], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			sender := dryrun.New()
			var submits atomic.Int32
			demo, err := NewDemo(ctx, DemoOptions{SelfID: "fish", SelfName: "合成鱼", Sender: sender, SilenceGate: &configv2.SilenceGate{Enabled: true, ShadowMode: shadow},
				Script: func(r reasoner.Request) (reasoner.Response, error) {
					if r.Purpose == "gate_fast" {
						return reasoner.Response{Text: "{\"action\":\"SPEAK\",\"proposition\":\"看星星\",\"utility_score\":0.99}"}, nil
					}
					return reasoner.Response{Text: "不该发送"}, nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = demo.Close(context.WithoutCancel(ctx)) }()
			demo.SilenceSubmit = func(context.Context, event.Delivery, gatesilence.Result) error { submits.Add(1); return nil }
			done := make(chan error, 1)
			go func() { done <- demo.Run(ctx, 10*time.Millisecond) }()
			defer func() {
				cancel()
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			}()
			select {
			case <-demo.Started():
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			received := time.Now()
			if shadow {
				received = received.Add(-21 * time.Second)
			}
			if _, err = demo.Ingest(ctx, event.Event{ReceivedAt: received, ID: "ordinary", Channel: event.ChannelQQ, ThreadID: "qq:fish:group:synthetic", Kind: event.KindMessage, Scope: event.ScopeRoom, ActorID: "peer", Text: "大家今晚看星星吗？", Salience: 1, OccurredAt: time.Now()}); err != nil {
				t.Fatal(err)
			}
			for len(demo.SilenceAuditRecords()) == 0 && ctx.Err() == nil {
				time.Sleep(10 * time.Millisecond)
			}
			if err = demo.WaitIdle(ctx); err != nil {
				t.Fatal(err)
			}
			if submits.Load() != 0 || sender.Stats().Sent != 0 || len(demo.SilenceAuditRecords()) == 0 {
				t.Fatal("未点名问句误回复或未经过门控")
			}
		})
	}
}

func TestW1SerialBatch(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	var combined atomic.Bool
	a, err := NewDemo(ctx, DemoOptions{SelfID: "bot", SelfName: "魔鱼", SilenceGate: &configv2.SilenceGate{Enabled: true, ShadowMode: true}, Script: func(r reasoner.Request) (reasoner.Response, error) {
		if r.Purpose == "gate_fast" {
			calls.Add(1)
			combined.Store(strings.Contains(r.User, "今天放晴了") && strings.Contains(r.User, "适合去散步"))
		}
		return reasoner.Response{Text: `{"action":"SILENT","utility_score":0.1}`}, nil
	}})
	shadowCheck(t, err)
	defer func() { cancel(); a.background.Wait(); _ = a.Close(context.WithoutCancel(ctx)) }()
	shadowCheck(t, a.startSilenceGate(ctx))
	for i, text := range []string{"今天放晴了", "适合去散步"} {
		_, err := a.Ingest(ctx, event.Event{ID: []string{"evt-one", "evt-two"}[i], ActorID: []string{"peer-a", "peer-b"}[i], ThreadID: "qq:bot:group:test", Channel: event.ChannelQQ, Scope: event.ScopeRoom, Kind: event.KindMessage, Text: text})
		shadowCheck(t, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	seen := map[string]bool{}
	for time.Now().Before(deadline) {
		for _, v := range a.SilenceAuditRecords() {
			if v.Action == "stay_silent" {
				seen[v.ID] = true
			}
		}
		if len(seen) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(seen) != 2 || calls.Load() != 1 || !combined.Load() {
		t.Fatal(calls.Load(), combined.Load())
	}
}
