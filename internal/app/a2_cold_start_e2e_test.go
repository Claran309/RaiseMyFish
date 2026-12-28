package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	adapterqq "RaiseMyFish/internal/adapters/qq"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/viewer"
	"RaiseMyFish/internal/runtime/contextproviders"
	gatesilence "RaiseMyFish/internal/runtime/silence"
	"RaiseMyFish/internal/webtools"
)

const a2SamplesMarker = "SAMPLE_DIALOGUE_MARKER_A2_15_VERIFIED"

func writeLargeSyntheticPersona(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "persona")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	// 构造超过 3500 tokens 的 soul + rules + samples，验证 A2-02 不再在 3000 tokens 处切光 samples.md。
	longSoul := "你是合成测试主体小鱼。\n" + strings.Repeat("性格设定：真诚克制、有一说一、保留幽默感，不编造离线经历，记住长期对话脉络。\n", 95)
	longRules := "核心规则：事实高于人格，不泄露私密内容，不虚构未确认动作。\n" + strings.Repeat("表达细则：先回应重点，避免模板化客套，保持自然口语节奏。\n", 95)
	samples := "示例一：在呢，刚才那句我听到了。\n" + a2SamplesMarker + "\n示例二：这个我不确定，我查一下再告诉你。\n"
	files := map[string]string{
		"meta.yaml":  "name: a2-cold-start\nversion: v1\nchannels: [live, comment, dm]\n",
		"soul.md":    longSoul,
		"rules.md":   longRules,
		"samples.md": samples,
		"context.md": "## live\n直播短句。\n## comment\n评论简洁。\n## dm\n私信自然展开。\n",
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

type a2RecordedLLMCall struct {
	Purpose     string
	Temperature float64
	Messages    []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
}

func startA2MockOpenAI(t *testing.T, handler func(call a2RecordedLLMCall, n int) string) (*httptest.Server, *[]a2RecordedLLMCall, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var calls []a2RecordedLLMCall
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Temperature float64 `json:"temperature"`
			Messages    []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		rec := a2RecordedLLMCall{
			Temperature: body.Temperature,
			Messages:    body.Messages,
		}
		mu.Lock()
		calls = append(calls, rec)
		idx := len(calls)
		mu.Unlock()
		content := handler(rec, idx)
		resp := map[string]any{
			"id":    fmt.Sprintf("chatcmpl-a2-%d", idx),
			"model": "mock-a2",
			"choices": []map[string]any{{
				"index": 0,
				"message": map[string]any{
					"role":    "assistant",
					"content": content,
				},
				"finish_reason": "stop",
			}},
			"usage": map[string]any{
				"prompt_tokens":     120,
				"completion_tokens": 30,
				"total_tokens":      150,
			},
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls, &mu
}

func freeLocalAddr(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	return addr
}

func assertNoThinkOrToolJSONLeak(t *testing.T, label, text string) {
	t.Helper()
	lower := strings.ToLower(text)
	for _, forbidden := range []string{"<think>", "</think>", `"action"`, `"tool_call"`, `"tool_calls"`} {
		if strings.Contains(lower, forbidden) {
			t.Fatalf("%s 泄露内部推理或残缺工具 JSON (%s): %q", label, forbidden, text)
		}
	}
}

type a2CaptureIngestor struct {
	mu     sync.Mutex
	events []event.Event
}

func (c *a2CaptureIngestor) Ingest(_ context.Context, e event.Event) (event.AppendResult, error) {
	c.mu.Lock()
	c.events = append(c.events, e)
	c.mu.Unlock()
	return event.AppendResult{Event: e, Inserted: true}, nil
}

func TestA2ColdStartDefaultConfigEndToEnd(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	personaDir := writeLargeSyntheticPersona(t)
	pack, err := persona.Load(ctx, personaDir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 验证默认配置下无必空工具注册，开启 growth 后自动联动 shadow_memory 才注册 4 个认知工具。
	defaultCfg := configv2.Default()
	defaultCfg.Persona.Dir = personaDir
	defaultCfg.Identity.SelfID = "bili-self"
	defaultCfg.Identity.OwnerIDs = []string{"owner-1"}
	defaultCfg.Channels.QQ.Enabled = true
	defaultCfg.Channels.QQ.SelfID = "qq-self"
	defaultCfg.Channels.DM.Enabled = true
	defaultCfg.Channels.DM.SelfID = "bili-self"

	backend := inmem.New()
	backend.DB.SetNow(func() time.Time { return now })
	backend.Now = func() time.Time { return now }
	stores := Stores{
		Events: backend.EventLog, Scenes: backend.Scenes, Contexts: backend.Contexts,
		Actions: backend.Actions, Attention: backend.Attention, Self: backend.Self,
		Memory: backend.Memory, Viewer: backend.Viewer, Operator: backend.Operator,
		Audit: backend.Audit, Perception: backend.Perception, Experiences: backend.Shadow(),
	}
	baseTools := buildTools(toolDeps{
		Config: &defaultCfg, Stores: stores, WebSearch: &webtools.HTTP{}, Now: func() time.Time { return now },
	})
	baseToolNames := map[string]bool{}
	for _, tool := range baseTools {
		baseToolNames[tool.Name] = true
	}
	for _, forbidden := range []string{"perception_recent", "web_search", "recall_experiences", "get_person_context", "get_recent_timeline", "search_commitments"} {
		if baseToolNames[forbidden] {
			t.Fatalf("默认未启用对应能力时不应注册必空工具 %s", forbidden)
		}
	}
	growthCfg := defaultCfg
	growthCfg.Growth.Enabled = true
	if !growthCfg.EffectiveShadowMemoryEnabled() {
		t.Fatal("开启 [growth].enabled=true 时应自动联动 shadow_memory")
	}
	growthTools := buildTools(toolDeps{
		Config: &growthCfg, Stores: stores, WebSearch: &webtools.HTTP{}, Now: func() time.Time { return now },
	})
	growthToolNames := map[string]bool{}
	for _, tool := range growthTools {
		growthToolNames[tool.Name] = true
	}
	for _, forbidden := range []string{"perception_recent", "web_search"} {
		if growthToolNames[forbidden] {
			t.Fatalf("未开 watch / 未配 web_search_url 时不应注册 %s", forbidden)
		}
	}
	for _, expected := range []string{"recall_experiences", "get_person_context", "get_recent_timeline", "search_commitments"} {
		if !growthToolNames[expected] {
			t.Fatalf("开启 growth 联动 shadow_memory 后应注册认知工具 %s", expected)
		}
	}

	// 2. 验证 QQ OneBot 入站丢弃自发消息（含字符串与数字 user_id）并清洗 CQ 码。
	webhookAddr := freeLocalAddr(t)
	qqCh, err := adapterqq.New(adapterqq.Options{
		Endpoint: "http://127.0.0.1:5700", WebhookAddr: webhookAddr, SelfID: "qq-self", SelfName: "小鱼",
	})
	if err != nil {
		t.Fatal(err)
	}
	qqCapture := &a2CaptureIngestor{}
	qqCtx, qqCancel := context.WithCancel(ctx)
	qqDone := make(chan struct{})
	go func() {
		defer close(qqDone)
		_ = qqCh.Start(qqCtx, qqCapture)
	}()
	defer func() {
		qqCancel()
		_ = qqCh.Close()
		<-qqDone
	}()
	// 等待 OneBot webhook 监听就绪。
	deadline := time.Now().Add(3 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", webhookAddr, 100*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("OneBot webhook 未就绪：%v", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	httpClient := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	postWebhook := func(payload string) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+webhookAddr+"/onebot/event", bytes.NewBufferString(payload))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("OneBot webhook 返回状态异常：%d", resp.StatusCode)
		}
	}
	postWebhook(`{"post_type":"message","message_type":"group","self_id":"qq-self","user_id":"qq-self","group_id":"grpA","message_id":"m-self","raw_message":"自己说的话","time":1798430400}`)
	postWebhook(`{"post_type":"message","message_type":"group","self_id":"qq-self","user_id":"u-peer","group_id":"grpA","message_id":"m-peer","raw_message":"[CQ:at,qq=qq-self][CQ:image,url=http://x] 在吗？","time":1798430401}`)
	qqCapture.mu.Lock()
	gotQQ := append([]event.Event(nil), qqCapture.events...)
	qqCapture.mu.Unlock()
	if len(gotQQ) != 1 || gotQQ[0].ActorID != "u-peer" || strings.Contains(gotQQ[0].Text, "CQ:") {
		t.Fatalf("QQ 自发消息过滤或 CQ 清洗失败：%+v", gotQQ)
	}

	// 3. 端到端冷启动：QQ 私聊、B 站 DM、QQ 群 A/B 隔离、persona 不截断、Opportunity.Reason、<think>/残缺工具 JSON 零泄露、温度透传。
	var recordedTemps []float64
	var tempMu sync.Mutex
	var stepCount int
	script := func(req reasoner.Request) (reasoner.Response, error) {
		tempMu.Lock()
		stepCount++
		n := stepCount
		if req.Purpose == "reply" || req.Purpose == "tool_final" {
			recordedTemps = append(recordedTemps, req.Temperature)
		}
		tempMu.Unlock()
		switch req.Purpose {
		case "tool_react":
			if n == 1 {
				// 验证带前缀残缺工具 JSON 绝不直发用户，触发降级。
				return reasoner.Response{
					Text:  `前缀杂讯 {"action":"memory_search","args":"残缺`,
					Model: "fake-a2",
				}, nil
			}
			return reasoner.Response{
				Text:  `<think>规划一下</think>{"action":"final","final":"<think>内嵌思考</think>冷启动收到啦。"}`,
				Model: "fake-a2",
			}, nil
		case "reflection":
			return reasoner.Response{Text: "<think>反思中</think>冷启动回复正常。", Model: "fake-a2"}, nil
		default:
			return reasoner.Response{Text: "<think>内部思考</think>冷启动收到啦。", Model: "fake-a2"}, nil
		}
	}
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "bili-self", SelfName: "小鱼", OwnerIDs: []string{"owner-1"},
		Persona: pack, Backend: backend, Sender: sender, Script: script,
		MaxTokens: defaultCfg.Context.MaxPromptTokens, ReplyTemperature: 0.77,
		AutoApproveDM: true, Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	a.Config = defaultCfg
	a.Config.LLM.Temperature = 0.77
	if a.ToolLoop != nil {
		a.ToolLoop.SetReplyTemperature(a.Config.LLM.Temperature)
	}

	// 预置两条同线程私聊历史 + 一条新消息：覆盖 QQ 私聊未授权冷启动与 B 站 DM 冷启动。
	qqDMThread := "qq:qq-self:private:u-qq-cold"
	ingest(t, ctx, a, event.Event{
		ID: "qq-dm-1", ThreadID: qqDMThread, Channel: event.ChannelQQ, Source: "onebot",
		ActorID: "u-qq-cold", ActorName: "冷启动用户", AddresseeID: "qq-self",
		Kind: event.KindMessage, Text: "我刚才提到想喝热奶茶", Scope: event.ScopeUserPrivate,
		Salience: 0.9, OccurredAt: now.Add(-20 * time.Second), ReceivedAt: now.Add(-20 * time.Second),
	})
	ingest(t, ctx, a, event.Event{
		ID: "qq-dm-2", ThreadID: qqDMThread, Channel: event.ChannelQQ, Source: "onebot",
		ActorID: "u-qq-cold", ActorName: "冷启动用户", AddresseeID: "qq-self",
		Kind: event.KindMessage, Text: "你记得我刚才说想喝什么吗？", Scope: event.ScopeUserPrivate,
		Salience: 0.9, OccurredAt: now, ReceivedAt: now,
	})

	biliDMThread := "dm:bili-self:u-bili-cold"
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "bili-dm-1", ThreadID: biliDMThread, Channel: event.ChannelDM, Source: "bilibili-dm",
		ActorID: "u-bili-cold", ActorName: "私信用户", AddresseeID: "bili-self",
		Kind: event.KindMessage, Text: "今天去公园散步了", Scope: event.ScopeUserPrivate,
		Salience: 0.9, OccurredAt: now.Add(-15 * time.Second), ReceivedAt: now.Add(-15 * time.Second),
	}, "bili-self", "u-bili-cold", "bili-dm-1"))
	ingest(t, ctx, a, event.MarkDMInboundEligible(event.Event{
		ID: "bili-dm-2", ThreadID: biliDMThread, Channel: event.ChannelDM, Source: "bilibili-dm",
		ActorID: "u-bili-cold", ActorName: "私信用户", AddresseeID: "bili-self",
		Kind: event.KindMessage, Text: "我刚才说去哪儿散步来着？", Scope: event.ScopeUserPrivate,
		Salience: 0.9, OccurredAt: now, ReceivedAt: now,
	}, "bili-self", "u-bili-cold", "bili-dm-2"))

	// 群 A 写入 scope='room' 记忆与观众档案，随后在群 B 触发对话，强断言跨群零串漏。
	groupAThread := "qq:qq-self:group:grpA"
	groupBThread := "qq:qq-self:group:grpB"
	ingest(t, ctx, a, event.Event{
		ID: "grpA-pref-1", ThreadID: groupAThread, Channel: event.ChannelQQ, Source: "onebot",
		ActorID: "u-cross", ActorName: "串群测试者",
		Kind: event.KindMessage, Text: "我喜欢榴莲披萨GROUP_A_SECRET", Scope: event.ScopeRoom,
		Salience: 0.5, OccurredAt: now.Add(-30 * time.Second), ReceivedAt: now.Add(-30 * time.Second),
	})
	if err := a.extractMemoryBatch(ctx, 50); err != nil {
		t.Fatal(err)
	}
	ingest(t, ctx, a, event.Event{
		ID: "grpB-ask-1", ThreadID: groupBThread, Channel: event.ChannelQQ, Source: "onebot",
		ActorID: "u-cross", ActorName: "串群测试者", AddresseeID: "bili-self",
		Kind: event.KindMessage, Text: "小鱼，我喜欢吃什么？", Scope: event.ScopeRoom,
		Salience: 1.0, OccurredAt: now, ReceivedAt: now,
	})

	for _, th := range []string{qqDMThread, biliDMThread, groupAThread, groupBThread} {
		if err := a.Room.Wait(ctx, th); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}

	// 验证所有快照：persona.truncated=false 且含 samples.md、Opportunity.Reason 进入上下文、同线程私聊历史非空、跨群零串漏。
	for _, tc := range []struct {
		name        string
		threadID    string
		mustContain []string
		mustAbsent  []string
	}{
		{
			name:        "QQ私聊冷启动",
			threadID:    qqDMThread,
			mustContain: []string{a2SamplesMarker, "热奶茶", "触发原因："},
		},
		{
			name:        "B站DM冷启动",
			threadID:    biliDMThread,
			mustContain: []string{a2SamplesMarker, "公园散步", "触发原因："},
		},
		{
			name:        "QQ群B隔离",
			threadID:    groupBThread,
			mustContain: []string{a2SamplesMarker, "触发原因："},
			mustAbsent:  []string{"GROUP_A_SECRET", "榴莲披萨"},
		},
	} {
		snaps, err := backend.Contexts.ListSnapshots(ctx, tc.threadID, 5)
		if err != nil || len(snaps) == 0 {
			t.Fatalf("%s 未生成上下文快照：%v", tc.name, err)
		}
		snap := snaps[0]
		for _, sec := range snap.Budget.Sections {
			if sec.Section == corecontext.SectionPersona && sec.Truncated {
				t.Fatalf("%s persona.truncated 应为 false：%#v", tc.name, sec)
			}
		}
		for _, want := range tc.mustContain {
			if !strings.Contains(snap.Rendered, want) {
				t.Fatalf("%s 上下文缺少 %q：\n%s", tc.name, want, snap.Rendered)
			}
		}
		for _, forbid := range tc.mustAbsent {
			if strings.Contains(snap.Rendered, forbid) {
				t.Fatalf("%s 发生跨群 room-to-room 串漏 (%q)：\n%s", tc.name, forbid, snap.Rendered)
			}
		}
	}

	// 验证所有已发送文本中 <think> 与残缺工具 JSON 零泄露。
	if stats := sender.Stats(); stats.Sent < 3 {
		t.Fatalf("应产生至少 3 条端到端回复，实际 %+v", stats)
	}
	sentEvents, err := backend.EventLog.List(ctx, event.Query{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	checkedSent := 0
	for _, ev := range sentEvents {
		if ev.Kind == event.KindActionSent {
			checkedSent++
			assertNoThinkOrToolJSONLeak(t, "冷启动外发("+ev.ThreadID+")", ev.Text)
		}
	}
	if checkedSent < 3 {
		t.Fatalf("应有至少 3 条已确认外发事件，实际 %d", checkedSent)
	}

	// 4. 验证 dm_owner 不被 dmSendGuard 误杀（B 站 DM 与 QQ 私聊双路由）。
	g := newDMSendGuard(nil, nil, nil, "bili-self", func() time.Time { return now })
	g.ownerIDs = []string{"owner-1"}
	g.qqSelfID = "qq-self"
	a.Config.Channels.DM.Enabled = true
	a.Config.Channels.QQ.Enabled = true
	ch, th, owner, err := a.ownerRoute()
	if err != nil || ch != event.ChannelDM || owner != "owner-1" {
		t.Fatalf("dm_owner B站私信路由异常：%v %s %s %v", ch, th, owner, err)
	}
	if err := g.prepareAndAdmit(ctx, action.Action{Proposal: action.Proposal{
		Channel: ch, ThreadID: th, AddresseeID: owner, IdempotencyKey: "silence:dm_owner:e-bili",
	}}); err != nil {
		t.Fatalf("dm_owner 不应被 dmSendGuard 误杀(DM)：%v", err)
	}
	a.Config.Channels.DM.Enabled = false
	ch, th, owner, err = a.ownerRoute()
	if err != nil || ch != event.ChannelQQ || owner != "owner-1" {
		t.Fatalf("dm_owner QQ 私聊路由异常：%v %s %s %v", ch, th, owner, err)
	}
	if err := g.prepareAndAdmit(ctx, action.Action{Proposal: action.Proposal{
		Channel: ch, ThreadID: th, AddresseeID: owner, IdempotencyKey: "silence:dm_owner:e-qq",
	}}); err != nil {
		t.Fatalf("dm_owner 不应被 dmSendGuard 误杀(QQ)：%v", err)
	}

	// 5. 单独确认 Persona 超过 3000 tokens 且完整保留 samples.md，确保与 provider 预算一致。
	providers := contextproviders.All(contextproviders.Deps{Persona: pack, Self: backend.Self, Now: func() time.Time { return now }})
	comp, err := corecontext.NewCompiler(providers, nil, defaultCfg.Context.MaxPromptTokens, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	compiled, err := comp.Compile(ctx, corecontext.Request{
		SnapshotID: "a2-persona-check", ThreadID: qqDMThread,
		Scene:    scene.New(scene.Thread{ID: qqDMThread, Channel: event.ChannelQQ, Kind: scene.KindDM, PeerID: "u-qq-cold"}),
		Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: qqDMThread, ActorID: "u-qq-cold", Private: true},
		Now:      now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(compiled.Rendered, a2SamplesMarker) {
		t.Fatal("Compiler 编译后未包含完整 samples.md")
	}
	// 6. 强断言终态回复透传配置温度 0.77（非硬编码 0.3 或 0.8）。
	tempMu.Lock()
	gotTemps := append([]float64(nil), recordedTemps...)
	tempMu.Unlock()
	sawCustomTemp := false
	for _, temp := range gotTemps {
		if temp >= 0.76 && temp <= 0.78 {
			sawCustomTemp = true
			break
		}
	}
	if !sawCustomTemp {
		t.Fatalf("终态回复未透传自定义配置温度 0.77，观测温度：%v", gotTemps)
	}
}

func TestA2DualChannelSilenceSubmitUpdatesQQScene(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 28, 12, 30, 0, 0, time.UTC)
	backend := inmem.New()
	backend.DB.SetNow(func() time.Time { return now })
	backend.Now = func() time.Time { return now }
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: "bili-self", SelfName: "小鱼", OwnerIDs: []string{"owner-1"},
		Backend: backend, Sender: sender, AutoApproveDM: true,
		Now: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	a.Config.Identity.SelfID = "bili-self"
	a.Config.Channels.QQ.Enabled = true
	a.Config.Channels.QQ.SelfID = "qq-self"
	a.Config.SilenceGate.Enabled = true
	a.Config.SilenceGate.ShadowMode = false

	threadID := "qq:qq-self:group:dual-1"
	inEv := event.Event{
		ID: "qq-m1", ThreadID: threadID, Channel: event.ChannelQQ, Source: "onebot",
		ActorID: "u-peer", ActorName: "群友", AddresseeID: "qq-self",
		Kind: event.KindMessage, Text: "小鱼在吗？", Scope: event.ScopeRoom,
		Salience: 1.0, OccurredAt: now, ReceivedAt: now,
	}
	if err := a.SubmitSilenceDecision(ctx, event.Delivery{Event: inEv}, gatesilence.Result{
		Action: "speak", Text: "在呢！", Direct: true,
	}); err != nil {
		t.Fatalf("SubmitSilenceDecision 失败：%v", err)
	}
	act, err := backend.Actions.GetByKey(ctx, "reply:"+threadID+":"+inEv.ID)
	if err != nil {
		t.Fatalf("未查到沉默门控动作记录：%v", err)
	}
	if act.ActorID != "qq-self" {
		t.Fatalf("双通道 QQ 沉默门控动作 ActorID 应为 qq-self，实际 %q", act.ActorID)
	}
	acked, ok := act.AckedEvent("小鱼")
	if !ok {
		t.Fatal("已确认动作应产出 AckedEvent")
	}
	sc := scene.New(scene.Thread{ID: threadID, Kind: scene.KindRoom, Channel: event.ChannelQQ, CreatedAt: now})
	sc = scene.Apply(sc, inEv, "qq-self")
	sc = scene.Apply(sc, acked, "qq-self")
	if len(sc.RecentActions) != 1 || !sc.RecentActions[0].Verified {
		t.Fatalf("双通道 QQ 沉默门控回执应写入 RecentActions 且 Verified=true：%+v", sc.RecentActions)
	}
	if len(scene.OpenMentionsFor(sc)) != 0 {
		t.Fatalf("双通道 QQ 沉默门控回执应结清直接点名：%+v", sc.Mentions)
	}
	if strings.Contains(scene.Digest(sc, now.Add(time.Second)), inEv.ID) {
		t.Fatalf("已确认回复的事件不应仍出现在静默状态中：%s", scene.Digest(sc, now.Add(time.Second)))
	}
}

func TestA2PostgresColdStartDefaultConfigEndToEnd(t *testing.T) {
	dsn := os.Getenv("FISH_REFACTOR_DSN")
	if dsn == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PG17 生产默认配置冷启动回归")
	}
	t.Setenv("FISH_REFACTOR_DSN", dsn)
	t.Setenv("FISH_LLM_KEY", "test-a2-key")
	ctx := context.Background()
	personaDir := writeLargeSyntheticPersona(t)

	llmSrv, llmCalls, llmMu := startA2MockOpenAI(t, func(call a2RecordedLLMCall, n int) string {
		// 模拟模型同时返回 <think> 块与终态回复，验证 openai.go + worker + toolruntime 清洗与温度透传。
		var userMsg string
		for _, m := range call.Messages {
			if m.Role == "user" {
				userMsg += m.Content
			}
		}
		if strings.Contains(userMsg, "请检查并润色") || strings.Contains(userMsg, "审查") {
			return "<think>审查中</think>好的，我都记着呢。"
		}
		if strings.Contains(userMsg, "工具") || strings.Contains(userMsg, `"action"`) {
			return `<think>规划中</think>{"action":"final","final":"<think>内嵌思考</think>PG冷启动收到啦！"}`
		}
		return "<think>思考一下</think>PG冷启动收到啦！"
	})

	cfg := configv2.Default()
	cfg.Persona.Dir = personaDir
	cfg.Identity.SelfID = "bili-pg-self"
	cfg.Identity.SelfName = "小鱼"
	cfg.Identity.OwnerIDs = []string{"owner-pg-1"}
	cfg.Channels.QQ.Enabled = true
	cfg.Channels.QQ.SelfID = "qq-pg-self"
	cfg.Channels.QQ.Endpoint = "http://127.0.0.1:5700"
	cfg.Channels.QQ.WebhookAddr = freeLocalAddr(t)
	cfg.Channels.DM.Enabled = false
	cfg.Channels.Live.Enabled = false
	cfg.Channels.Comment.Enabled = false
	cfg.Growth.Enabled = true
	cfg.Web.Enabled = false
	cfg.LLM.Enabled = true
	cfg.LLM.BaseURL = llmSrv.URL
	cfg.LLM.Model = "mock-a2"
	cfg.LLM.Temperature = 0.85
	cfg.Action.DryRun = true
	cfg.Action.AutoApproveDM = true
	cfg.Action.AutoApproveLive = true

	a, err := New(ctx, cfg)
	if err != nil {
		t.Fatalf("PG17 生产默认配置冷启动装配失败：%v", err)
	}
	defer a.Close(ctx)

	// 1. 验证启动时已为配置 owner_ids 初始化私聊信任（allow_private_channel=true）。
	if reader, ok := a.Stores.Experiences.(cognition.IdentityReader); ok {
		ident, found, err := reader.LookupIdentity(ctx, person.Account{Channel: event.ChannelQQ, ExternalUserID: "owner-pg-1"})
		if err != nil || !found || !ident.AllowPrivateChannel {
			t.Fatalf("启动初始化未赋予 owner QQ 私聊信任：found=%v %+v %v", found, ident, err)
		}
	}

	// 2. 验证装配后的工具目录无必空工具（Watch 未开无 perception_recent，WebSearchURL 为空无 web_search）。
	if a.StrongToolLoop != nil {
		schema := a.StrongToolLoop.SchemaText()
		for _, forbidden := range []string{"perception_recent", "web_search"} {
			if strings.Contains(schema, forbidden) {
				t.Fatalf("生产装配不应注册未启用能力的必空工具 %s：%s", forbidden, schema)
			}
		}
		if !strings.Contains(schema, "recall_experiences") {
			t.Fatalf("开启 growth 联动 shadow_memory 后生产工具目录应包含 recall_experiences：%s", schema)
		}
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := now.Format("20060102150405.000000")
	qqDMThread := "qq:qq-pg-self:private:owner-pg-1"
	groupAThread := "qq:qq-pg-self:group:pgA-" + suffix
	groupBThread := "qq:qq-pg-self:group:pgB-" + suffix

	// 3. 主人 QQ 私聊冷启动两轮消息，验证同线程历史非空、samples.md 完整、Opportunity.Reason 可见。
	if _, err := a.Ingest(ctx, event.Event{
		ID: "pg-qqdm-1-" + suffix, ThreadID: qqDMThread, Channel: event.ChannelQQ, Source: "onebot",
		ActorID: "owner-pg-1", ActorName: "主人", AddresseeID: "qq-pg-self",
		Kind: event.KindMessage, Text: "今天刚泡了一杯乌龙茶", Scope: event.ScopeUserPrivate,
		Salience: 0.9, OccurredAt: now.Add(-10 * time.Second), ReceivedAt: now.Add(-10 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Ingest(ctx, event.Event{
		ID: "pg-qqdm-2-" + suffix, ThreadID: qqDMThread, Channel: event.ChannelQQ, Source: "onebot",
		ActorID: "owner-pg-1", ActorName: "主人", AddresseeID: "qq-pg-self",
		Kind: event.KindMessage, Text: "我刚才喝的什么茶？", Scope: event.ScopeUserPrivate,
		Salience: 0.9, OccurredAt: now, ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// 4. 群 A 记忆提炼 -> 群 B 检索与上下文编译，验证 PG17 上 scope='room' 零串漏。
	if _, err := a.Ingest(ctx, event.Event{
		ID: "pg-grpA-1-" + suffix, ThreadID: groupAThread, Channel: event.ChannelQQ, Source: "onebot",
		ActorID: "u-pg-cross", ActorName: "跨群用户",
		Kind: event.KindMessage, Text: "我喜欢抹茶蛋糕PG_GROUP_A_ONLY", Scope: event.ScopeRoom,
		Salience: 0.5, OccurredAt: now.Add(-20 * time.Second), ReceivedAt: now.Add(-20 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.extractMemoryBatch(ctx, 200); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Ingest(ctx, event.Event{
		ID: "pg-grpB-1-" + suffix, ThreadID: groupBThread, Channel: event.ChannelQQ, Source: "onebot",
		ActorID: "u-pg-cross", ActorName: "跨群用户", AddresseeID: "qq-pg-self",
		Kind: event.KindMessage, Text: "我喜欢吃什么甜点？", Scope: event.ScopeRoom,
		Salience: 1.0, OccurredAt: now, ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	for _, th := range []string{qqDMThread, groupAThread, groupBThread} {
		if err := a.Room.Wait(ctx, th); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}

	// 检查 PG17 快照断言。
	dmSnaps, err := a.Stores.Contexts.ListSnapshots(ctx, qqDMThread, 3)
	if err != nil || len(dmSnaps) == 0 {
		t.Fatalf("PG17 QQ 私聊未产生上下文快照：%v", err)
	}
	for _, sec := range dmSnaps[0].Budget.Sections {
		if sec.Section == corecontext.SectionPersona && sec.Truncated {
			t.Fatalf("PG17 persona.truncated 应为 false：%#v", sec)
		}
	}
	for _, want := range []string{a2SamplesMarker, "乌龙茶", "触发原因："} {
		if !strings.Contains(dmSnaps[0].Rendered, want) {
			t.Fatalf("PG17 QQ 私聊快照缺少 %q", want)
		}
	}

	grpBSnaps, err := a.Stores.Contexts.ListSnapshots(ctx, groupBThread, 3)
	if err != nil || len(grpBSnaps) == 0 {
		t.Fatalf("PG17 QQ 群 B 未产生上下文快照：%v", err)
	}
	if strings.Contains(grpBSnaps[0].Rendered, "PG_GROUP_A_ONLY") || strings.Contains(grpBSnaps[0].Rendered, "抹茶蛋糕") {
		t.Fatalf("PG17 群 A scope='room' 记忆串漏到群 B：%s", grpBSnaps[0].Rendered)
	}
	if res, err := a.Stores.Memory.Search(ctx, memory.Query{
		Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: groupBThread, ActorID: "u-pg-cross"},
		ThreadID: groupBThread, OwnerID: "u-pg-cross", Text: "抹茶蛋糕", Now: now, Limit: 5,
	}); err != nil {
		t.Fatal(err)
	} else if len(res) != 0 {
		t.Fatalf("PG17 Memory.Search 发生群 A -> 群 B 串漏：%+v", res)
	}
	if _, err := a.Stores.Viewer.GetProfile(ctx, event.ScopeRoom, groupBThread, "u-pg-cross"); err != viewer.ErrNotFound {
		t.Fatalf("PG17 Viewer.GetProfile 发生群 A -> 群 B 串漏：%v", err)
	}

	// 验证真实 HTTP OpenAI 链路收到了配置的温度 0.85 且所有发出消息零 <think>/JSON 泄露。
	llmMu.Lock()
	callsCopy := append([]a2RecordedLLMCall(nil), (*llmCalls)...)
	llmMu.Unlock()
	sawConfiguredTemp := false
	for _, c := range callsCopy {
		if c.Temperature >= 0.84 && c.Temperature <= 0.86 {
			sawConfiguredTemp = true
			break
		}
	}
	if !sawConfiguredTemp {
		t.Fatalf("终态正文生成未透传配置温度 0.85，观测调用：%+v", callsCopy)
	}
	pgSentEvents, err := a.Stores.Events.List(ctx, event.Query{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	pgCheckedSent := 0
	for _, ev := range pgSentEvents {
		if ev.Kind == event.KindActionSent && (ev.ThreadID == qqDMThread || ev.ThreadID == groupBThread) {
			pgCheckedSent++
			assertNoThinkOrToolJSONLeak(t, "PG17外发("+ev.ThreadID+")", ev.Text)
		}
	}
	if pgCheckedSent < 2 {
		t.Fatalf("PG17 应产生至少 2 条已确认外发事件，实际 %d", pgCheckedSent)
	}
	_ = dryrun.New

	// 验证 SubmitSilenceDecision 的 dm_owner 在生产装配下不被 dmSendGuard 误杀。
	if err := a.SubmitSilenceDecision(ctx, event.Delivery{
		Event: event.Event{ID: "pg-silence-evt-" + suffix, Channel: event.ChannelQQ, ThreadID: groupAThread},
	}, gatesilence.Result{Action: "dm_owner", Text: "给主人的测试提醒"}); err != nil {
		t.Fatalf("PG17 SubmitSilenceDecision(dm_owner) 被误杀或失败：%v", err)
	}
}
