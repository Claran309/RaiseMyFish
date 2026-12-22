package selfperception_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/self"
	coresilence "RaiseMyFish/internal/core/silence"
	"RaiseMyFish/internal/runtime/selfperception"
	gatesilence "RaiseMyFish/internal/runtime/silence"
)

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time          { return c.t }
func (c *fakeClock) Set(t time.Time)         { c.t = t.UTC() }
func (c *fakeClock) Advance(d time.Duration) { c.t = c.t.Add(d) }

type stubReasoner struct {
	calls int
	resp  string
}

func (r *stubReasoner) Generate(context.Context, reasoner.Request) (reasoner.Response, error) {
	r.calls++
	return reasoner.Response{Text: r.resp}, nil
}

type noopAudit struct{ decisions []coresilence.Decision }

func (a *noopAudit) Record(d coresilence.Decision) bool {
	a.decisions = append(a.decisions, d)
	return true
}

func drainSelfQueue(t *testing.T, ctx context.Context, in *selfperception.Ingestor) []selfperception.IngestOutcome {
	t.Helper()
	var outs []selfperception.IngestOutcome
	for {
		out, err := in.Step(ctx)
		if errors.Is(err, event.ErrNotFound) {
			return outs
		}
		if err != nil {
			t.Fatalf("SelfExperienceIngestor.Step 失败: %v", err)
		}
		outs = append(outs, out)
	}
}

func TestSystemRestartRecoveryWriteFilterAndIdempotency(t *testing.T) {
	ctx := t.Context()
	// UTC 02:00 == Asia/Shanghai 10:00 (morning)
	clk := &fakeClock{t: time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)}
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	shadow := backend.Shadow()

	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 首次启动写心跳快照，不产生重启事件
	if dt, err := svc.Heartbeat.CheckRestart(ctx); err != nil || dt != 0 {
		t.Fatalf("首次启动不应有停机时长: dt=%d err=%v", dt, err)
	}
	if outs := drainSelfQueue(t, ctx, svc.Ingestor); len(outs) != 0 {
		t.Fatalf("首次心跳不应产出重启事件: %+v", outs)
	}

	// 2. 短重启（120s < 300s）：Severity=1，仅更新运行时上下文，绝不写入 cog_experience
	clk.Advance(120 * time.Second)
	if dt, err := svc.Heartbeat.CheckRestart(ctx); err != nil || dt != 120 {
		t.Fatalf("短重启停机时长计算错误: dt=%d err=%v", dt, err)
	}
	outs := drainSelfQueue(t, ctx, svc.Ingestor)
	if len(outs) != 1 || outs[0].PersistedExperience || outs[0].FilteredReason != "short_restart_filtered" {
		t.Fatalf("短重启不应写入 cog_experience: %+v", outs)
	}
	exps, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(exps) != 0 {
		t.Fatalf("短重启后 cog_experience 应为空，实际: %+v err=%v", exps, err)
	}

	// 3. 长停机恢复（18 分钟 >= 300s）：Severity=2，写入 cog_experience
	clk.Advance(18 * time.Minute)
	if dt, err := svc.Heartbeat.CheckRestart(ctx); err != nil || dt != 1080 {
		t.Fatalf("长停机时长计算错误: dt=%d err=%v", dt, err)
	}
	outs = drainSelfQueue(t, ctx, svc.Ingestor)
	if len(outs) != 1 || !outs[0].PersistedExperience || !outs[0].ExperienceInserted {
		t.Fatalf("长停机恢复应写入 cog_experience: %+v", outs)
	}
	exps, err = shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(exps) != 1 || !strings.Contains(exps[0].Body, "约 18 分钟") {
		t.Fatalf("长停机经历正文异常: %+v err=%v", exps, err)
	}

	// 4. 跨重启重复投递同一事件：幂等返回 ExperienceInserted=false，绝不膨胀重复行
	listed, err := backend.EventLog.List(ctx, event.Query{Kinds: []event.Kind{event.KindSystemRestartRecovered}})
	if err != nil || len(listed) == 0 {
		t.Fatalf("事件日志应保留重启事件: %+v err=%v", listed, err)
	}
	lastEv := listed[len(listed)-1]
	dupOut, err := svc.Ingestor.ProcessDelivery(ctx, event.Delivery{Event: lastEv, Owner: person.OwnerID})
	if err != nil || !dupOut.PersistedExperience || dupOut.ExperienceInserted {
		t.Fatalf("重复投递应幂等跳过插入: out=%+v err=%v", dupOut, err)
	}
	exps, err = shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(exps) != 1 {
		t.Fatalf("幂等重放后 cog_experience 仍应为 1 条，实际: %d", len(exps))
	}
}

func TestChannelDisconnectDebounceAndSustainedOutage(t *testing.T) {
	ctx := t.Context()
	clk := &fakeClock{t: time.Date(2026, 12, 22, 3, 0, 0, 0, time.UTC)}
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	shadow := backend.Shadow()

	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 瞬时闪断（10s < 30s 防抖窗口）：过滤掉，不写入 cog_experience
	if err := svc.OnChannelDisconnected(ctx, event.ChannelLive, "ws eof"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(10 * time.Second)
	if err := svc.OnChannelReconnected(ctx, event.ChannelLive); err != nil {
		t.Fatal(err)
	}
	clk.Advance(65 * time.Second)
	outs := drainSelfQueue(t, ctx, svc.Ingestor)
	for _, o := range outs {
		if o.PersistedExperience {
			t.Fatalf("瞬时闪断不应写入 cog_experience: %+v", o)
		}
	}
	exps, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(exps) != 0 {
		t.Fatalf("瞬时闪断后 cog_experience 应为 0，实际: %d", len(exps))
	}

	// 2. 持续断连 >= 60s + 最终恢复：合并沉淀至 cog_experience
	if err := svc.OnChannelDisconnected(ctx, event.ChannelLive, "network timeout https://live.internal/ws"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(65 * time.Second)
	if err := svc.Channels.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	clk.Advance(35 * time.Second) // 超过 debounce 到期，持续断连出队
	if err := svc.OnChannelReconnected(ctx, event.ChannelLive); err != nil {
		t.Fatal(err)
	}
	clk.Advance(65 * time.Second)
	outs = drainSelfQueue(t, ctx, svc.Ingestor)
	persisted := 0
	for _, o := range outs {
		if o.PersistedExperience {
			persisted++
		}
		if strings.Contains(o.PublicSummary, "https://") || strings.Contains(o.PublicSummary, "timeout") {
			t.Fatalf("断连摘要泄露原始故障详情: %q", o.PublicSummary)
		}
	}
	if persisted < 1 {
		t.Fatalf("持续断连/恢复应写入 cog_experience，实际 outs=%+v", outs)
	}
}

func TestRoutingDegradationSanitizationAndWindow(t *testing.T) {
	ctx := t.Context()
	clk := &fakeClock{t: time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)}
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	shadow := backend.Shadow()

	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}

	dirtyMeta := map[string]any{
		"provider": "openai",
		"url":      "https://api.openai.com/v1/chat/completions",
		"status":   "HTTP 429",
		"cost_usd": 4.56,
		"route":    "Strong→Fast",
		"stack":    "panic: goroutine 5 /srv/RaiseMyFish/internal/adapters/llm/openai.go:123",
	}

	// 1. 短暂抖动 (< 2m) 不写入 cog_experience
	if err := svc.OnRoutingDegraded(ctx, "strong", dirtyMeta); err != nil {
		t.Fatal(err)
	}
	clk.Advance(45 * time.Second)
	if err := svc.OnRoutingRecovered(ctx, "strong"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(6 * time.Minute)
	outs := drainSelfQueue(t, ctx, svc.Ingestor)
	for _, o := range outs {
		if o.PersistedExperience {
			t.Fatalf("短于 2m 的瞬时路由抖动不应写入 cog_experience: %+v", o)
		}
	}

	// 2. 持续降级 >= 2m 后恢复：写入 cog_experience 且 0 泄露供应商/URL/HTTP/USD/堆栈
	if err := svc.OnRoutingDegraded(ctx, "strong", dirtyMeta); err != nil {
		t.Fatal(err)
	}
	clk.Advance(130 * time.Second)
	if err := svc.Routing.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	clk.Advance(20 * time.Second)
	if err := svc.OnRoutingRecovered(ctx, "strong"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(6 * time.Minute)
	_ = drainSelfQueue(t, ctx, svc.Ingestor)

	exps, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(exps) == 0 {
		t.Fatalf("持续路由降级/恢复应写入 cog_experience: %+v err=%v", exps, err)
	}
	forbidden := []string{"openai", "https://", "429", "4.56", "USD", "Strong→Fast", "goroutine", "internal/"}
	for _, exp := range exps {
		for _, bad := range forbidden {
			if strings.Contains(exp.Body, bad) {
				t.Fatalf("路由降级经历正文泄露敏感项 %q: %q", bad, exp.Body)
			}
		}
	}
}

func TestCapabilityDiffWhitelistAndZeroChangeShortCircuit(t *testing.T) {
	ctx := t.Context()
	clk := &fakeClock{t: time.Date(2026, 12, 22, 5, 0, 0, 0, time.UTC)}
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	shadow := backend.Shadow()

	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}

	base := selfperception.CapabilityManifest{
		Tools:    []string{"memory_search", "live_status"},
		Channels: []string{"live"},
		Features: []string{"watch", "vision"},
	}
	// 1. 首次启动建基线，无 Diff 事件
	if added, removed, err := svc.Capabilities.Check(ctx, base); err != nil || len(added) != 0 || len(removed) != 0 {
		t.Fatalf("首次基线不应报错或产生变更: added=%v removed=%v err=%v", added, removed, err)
	}
	// 2. 相同清单重启：state_hash 短路，0 事件
	if added, removed, err := svc.Capabilities.Check(ctx, base); err != nil || len(added) != 0 || len(removed) != 0 {
		t.Fatalf("相同能力清单应零变更短路: added=%v removed=%v err=%v", added, removed, err)
	}
	// 3. 新增白名单能力 + 混入非法内部包名 + 移除 vision：只输出安全白名单标签，零泄露
	updated := selfperception.CapabilityManifest{
		Tools:    []string{"memory_search", "live_status", "web_search", "RaiseMyFish/internal/adapters/secret"},
		Channels: []string{"live", "dm"},
		Features: []string{"watch"},
	}
	added, removed, err := svc.Capabilities.Check(ctx, updated)
	if err != nil || len(added) == 0 || len(removed) == 0 {
		t.Fatalf("能力 Diff 检测失败: added=%v removed=%v err=%v", added, removed, err)
	}
	outs := drainSelfQueue(t, ctx, svc.Ingestor)
	if len(outs) != 1 || !outs[0].PersistedExperience {
		t.Fatalf("能力变更应写入 cog_experience: %+v", outs)
	}
	exps, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(exps) != 1 {
		t.Fatalf("能力变更应精确写入 1 条 cog_experience: %+v err=%v", exps, err)
	}
	body := exps[0].Body
	if !strings.Contains(body, "联网资料搜索") || !strings.Contains(body, "B站私信互动") || !strings.Contains(body, "画面视觉理解") {
		t.Fatalf("能力变更摘要缺少白名单人类可读标签: %q", body)
	}
	if strings.Contains(body, "RaiseMyFish") || strings.Contains(body, "secret") {
		t.Fatalf("能力变更摘要泄露了内部包名: %q", body)
	}
}

func TestEnvironmentTimeRhythmIdleMilestonesAndWriteFilter(t *testing.T) {
	ctx := t.Context()
	loc, err := selfperception.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-12-22 06:10 +08:00 (morning)
	clk := &fakeClock{t: time.Date(2026, 12, 22, 6, 10, 0, 0, loc).UTC()}
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	shadow := backend.Shadow()

	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now, TimeZone: "Asia/Shanghai"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. morning -> 同段重启绝不重发
	if err := svc.TimeRhythm.Check(ctx); err != nil {
		t.Fatal(err)
	}
	outs := drainSelfQueue(t, ctx, svc.Ingestor)
	if len(outs) != 1 || outs[0].Kind != event.KindEnvTimeSegmentChanged || outs[0].PersistedExperience {
		t.Fatalf("首次早上时段事件异常: %+v", outs)
	}
	// 模拟同段重启（新建 Service 共享同一快照与队列），30 分钟后仍在 morning -> 0 新事件
	clk.Advance(30 * time.Minute)
	restarted, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now, TimeZone: "Asia/Shanghai"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.TimeRhythm.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if dupOuts := drainSelfQueue(t, ctx, restarted.Ingestor); len(dupOuts) != 0 {
		t.Fatalf("同段重启绝不应重发时段事件: %+v", dupOuts)
	}

	// 2. 依次跨 noon(12:00) -> evening(18:00) -> late_night(23:00) -> 次日 00:05(new_day_started)
	times := []time.Time{
		time.Date(2026, 12, 22, 12, 5, 0, 0, loc),
		time.Date(2026, 12, 22, 18, 5, 0, 0, loc),
		time.Date(2026, 12, 22, 23, 5, 0, 0, loc),
		time.Date(2026, 12, 23, 0, 5, 0, 0, loc),
	}
	sawNewDay := false
	seenSegments := map[string]bool{}
	for _, ts := range times {
		clk.Set(ts)
		if err := restarted.TimeRhythm.Check(ctx); err != nil {
			t.Fatal(err)
		}
		for _, o := range drainSelfQueue(t, ctx, restarted.Ingestor) {
			if o.PersistedExperience {
				t.Fatalf("时间节律事件绝不可写入 cog_experience: %+v", o)
			}
			if o.Kind == event.KindEnvNewDayStarted {
				sawNewDay = true
			}
			if o.Kind == event.KindEnvTimeSegmentChanged {
				seenSegments[o.PublicSummary] = true
			}
		}
	}
	if !sawNewDay || !seenSegments["现在到了中午"] || !seenSegments["现在到了傍晚"] || !seenSegments["现在到了深夜"] {
		t.Fatalf("时段或跨日事件缺失: newDay=%v segments=%v", sawNewDay, seenSegments)
	}

	// 3. 通道静默阶梯 6h / 24h / 72h + 新互动立即重置 + 跨线程隔离
	if err := restarted.RecordInteraction(ctx, event.ChannelLive, "live:room:1", clk.Now()); err != nil {
		t.Fatal(err)
	}
	if err := restarted.RecordInteraction(ctx, event.ChannelDM, "dm:fish:alice", clk.Now()); err != nil {
		t.Fatal(err)
	}
	// 5h 未达标
	clk.Advance(5 * time.Hour)
	if err := restarted.Idle.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if outs := drainSelfQueue(t, ctx, restarted.Ingestor); len(outs) != 0 {
		t.Fatalf("5h 不应触发静默阶梯: %+v", outs)
	}
	// 6h 触发一次；7h 不重复触发
	clk.Advance(1 * time.Hour)
	if err := restarted.Idle.Check(ctx); err != nil {
		t.Fatal(err)
	}
	outs6 := drainSelfQueue(t, ctx, restarted.Ingestor)
	if len(outs6) != 2 {
		t.Fatalf("两个线程达到 6h 应各触发一次: %+v", outs6)
	}
	clk.Advance(1 * time.Hour)
	if err := restarted.Idle.Check(ctx); err != nil {
		t.Fatal(err)
	}
	if outs7 := drainSelfQueue(t, ctx, restarted.Ingestor); len(outs7) != 0 {
		t.Fatalf("7h 不应重复触发 6h 阶梯: %+v", outs7)
	}

	// 检查跨线程隔离：live:room:1 绝不可看到 dm:fish:alice 的静默提示
	liveView := restarted.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: clk.Now(), Channel: event.ChannelLive, ThreadID: "live:room:1",
	})
	if !strings.Contains(liveView.ThreadIdleNote, "直播间已经安静了约 6 小时") {
		t.Fatalf("live:room:1 应看到自身 6h 静默提示: %+v", liveView)
	}
	otherRoomView := restarted.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: clk.Now(), Channel: event.ChannelLive, ThreadID: "live:room:other",
	})
	if otherRoomView.ThreadIdleNote != "" {
		t.Fatalf("无关房间绝不可泄露其他线程静默提示: %q", otherRoomView.ThreadIdleNote)
	}

	// 新互动立即重置阶梯（live:room:1 重置后立刻清除提示，且 6h 后可再次触发）
	if err := restarted.RecordInteraction(ctx, event.ChannelLive, "live:room:1", clk.Now()); err != nil {
		t.Fatal(err)
	}
	if view := restarted.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: clk.Now(), Channel: event.ChannelLive, ThreadID: "live:room:1",
	}); view.ThreadIdleNote != "" {
		t.Fatalf("新互动后应立即清除当前线程静默提示: %q", view.ThreadIdleNote)
	}

	// 推进到 24h 与 72h（针对 dm:fish:alice）
	clk.Advance(18 * time.Hour) // dm 满 25h -> 触发 24h；live 满 18h -> 触发 6h
	if err := restarted.Idle.Check(ctx); err != nil {
		t.Fatal(err)
	}
	_ = drainSelfQueue(t, ctx, restarted.Ingestor)
	clk.Advance(48 * time.Hour) // dm 满 73h -> 触发 72h
	if err := restarted.Idle.Check(ctx); err != nil {
		t.Fatal(err)
	}
	outs72 := drainSelfQueue(t, ctx, restarted.Ingestor)
	saw72 := false
	for _, o := range outs72 {
		if strings.Contains(o.PublicSummary, "72 小时") {
			saw72 = true
		}
	}
	if !saw72 {
		t.Fatalf("应触发 72h 静默阶梯: %+v", outs72)
	}

	// 关键 Write Filter 断言：整个 environment 节律与静默测试写 0 条 cog_experience！
	exps, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 50})
	if err != nil || len(exps) != 0 {
		t.Fatalf("environment 时段/跨日/静默阶梯绝不可写入 cog_experience，实际: %+v err=%v", exps, err)
	}
}

func TestOutboxMultiDomainIsolationAndContextOnlyRedLine(t *testing.T) {
	ctx := t.Context()
	clk := &fakeClock{t: time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)}
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	shadow := backend.Shadow()

	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 混合入队：conversation + system(M3.5) + environment(M3.5) + account(预留 M3.5-2)
	convEv := event.Event{
		ID: "conv-1", DedupeKey: "conv-1", Domain: event.Conversation, Kind: event.KindMessage,
		Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:room:1",
		ActorID: "viewer-1", Text: "晚上好呀", OccurredAt: clk.Now(), ReceivedAt: clk.Now(),
	}
	if _, err := backend.EventLog.AppendQueued(ctx, "viewer-1", convEv); err != nil {
		t.Fatal(err)
	}
	accPub := event.Event{
		ID: "acc-prof-1", DedupeKey: "acc-prof-1", Domain: event.Account, Kind: event.KindAccountProfileChanged,
		Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:bilibili:self",
		Severity: 2, Tags: []string{"face", "uname"},
		RawPayload: json.RawMessage(`{"cookie":"SESSDATA=secret"}`),
		OccurredAt: clk.Now(), ReceivedAt: clk.Now(),
	}
	if _, err := backend.EventLog.AppendQueued(ctx, person.OwnerID, accPub); err != nil {
		t.Fatal(err)
	}
	accRisk := event.Event{
		ID: "acc-risk-1", DedupeKey: "acc-risk-1", Domain: event.Account, Kind: event.KindAccountRiskControlTriggered,
		Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:bilibili:self",
		Severity: 3, RawPayload: json.RawMessage(`{"code":-352,"cookie":"SESSDATA=secret"}`),
		OccurredAt: clk.Now(), ReceivedAt: clk.Now(),
	}
	if _, err := backend.EventLog.AppendQueued(ctx, person.OwnerID, accRisk); err != nil {
		t.Fatal(err)
	}
	if err := svc.TimeRhythm.Check(ctx); err != nil {
		t.Fatal(err)
	}

	// 1. SelfExperienceIngestor 仅消费 system/account/environment，绝不抢占 conversation
	outs := drainSelfQueue(t, ctx, svc.Ingestor)
	if len(outs) != 3 {
		t.Fatalf("SelfExperienceIngestor 应精确消费 3 条非对话域事件，实际: %+v", outs)
	}
	for _, o := range outs {
		if o.Domain == event.Conversation {
			t.Fatalf("SelfExperienceIngestor 绝不可消费 conversation 事件: %+v", o)
		}
	}

	// 2. silence.Gate 仍完整认领到 conversation 事件，且绝不看到 M3.5 Context-Only 事件
	d, err := shadow.Claim(ctx)
	if err != nil || d.Event.ID != "conv-1" {
		t.Fatalf("silence.Gate 应无干扰认领 conversation 事件: d=%+v err=%v", d, err)
	}
	if err := shadow.Finish(ctx, d, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Claim(ctx); !errors.Is(err, event.ErrNotFound) {
		t.Fatalf("silence.Gate 不应认领 M3.5 Context-Only 事件: err=%v", err)
	}

	// 3. 即使将 M3.5 Severity=2 事件直接送入 Active=true 的 silence.Gate.Evaluate，也必须强制 stay_silent(context_only) 且 0 模型调用
	fast := &stubReasoner{resp: `{"action":"SPEAK","proposition":"我要发言","utility_score":0.99}`}
	strong := &stubReasoner{resp: "主动发言文本"}
	audit := &noopAudit{}
	gate, err := gatesilence.New(gatesilence.Options{
		Fast: fast, Strong: strong, Store: inmem.NewCooldowns(), Audit: audit,
		Read: func(context.Context, event.Delivery) (gatesilence.Snapshot, error) {
			return gatesilence.Snapshot{Seq: 1, PeerSeq: 1}, nil
		},
		Active: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := gate.Evaluate(ctx, event.Delivery{Owner: person.OwnerID, Event: accPub})
	if err != nil || res.Action != "stay_silent" || res.Reason != "context_only" || fast.calls != 0 || strong.calls != 0 {
		t.Fatalf("M3.5 Context-Only 事件绝不可绕过 stay_silent 主动发言: res=%+v fast=%d strong=%d err=%v", res, fast.calls, strong.calls, err)
	}

	// 4. 校验预留 account 域隐私：profile_changed 对公开可见；risk_control_triggered (Severity=3) 仅主人可见
	pubView := svc.RuntimeView(ctx, self.RuntimePerceptionQuery{Now: clk.Now(), AllowOwnerSystem: false})
	ownerView := svc.RuntimeView(ctx, self.RuntimePerceptionQuery{Now: clk.Now(), AllowOwnerSystem: true})
	if len(pubView.RecentSelf) != 1 || !strings.Contains(pubView.RecentSelf[0].Summary, "头像") {
		t.Fatalf("公开视图应仅见 profile_changed 脱敏摘要，不得见 Severity=3 告警: %+v", pubView.RecentSelf)
	}
	if len(ownerView.RecentSelf) != 2 {
		t.Fatalf("主人视图应可见 profile_changed 与 Severity=3 风控告警: %+v", ownerView.RecentSelf)
	}
	pubExps, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(pubExps) != 1 || !strings.Contains(pubExps[0].Body, "头像") {
		t.Fatalf("公开查询 cog_experience 不得见 Severity=3 scope=system 告警: %+v err=%v", pubExps, err)
	}
}
