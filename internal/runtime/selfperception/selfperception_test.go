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
	if err != nil || len(exps) != 1 || !strings.Contains(exps[0].Body, "约 18 分钟") || !strings.Contains(exps[0].Body, "2026-12-22 10:20") {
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

	// 2. 持续断连 >= 60s（先消费断连）+ 最终恢复（后消费恢复）+ 重复投递：
	// P1-05 严格断言：单次断连周期在 cog_experience 中最终恰好 1 条活跃经历。
	if err := svc.OnChannelDisconnected(ctx, event.ChannelLive, "network timeout https://live.internal/ws"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(65 * time.Second)
	if err := svc.Channels.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	// 先让持续断连事件到期并被消费，确认中期断连产生 1 条活跃经历
	clk.Advance(65 * time.Second)
	downOuts := drainSelfQueue(t, ctx, svc.Ingestor)
	if len(downOuts) == 0 {
		t.Fatal("持续断连事件未被消费")
	}
	expsMid, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(expsMid) != 1 || !strings.Contains(expsMid[0].Body, "断开") {
		t.Fatalf("持续断连中期 cog_experience 应恰好 1 条断连记录，实际: %+v err=%v", expsMid, err)
	}

	// 再触发重连恢复并消费：旧中期断连经历须被合并撤回，最终活跃经历严格 == 1 条（恢复摘要）
	if err := svc.OnChannelReconnected(ctx, event.ChannelLive); err != nil {
		t.Fatal(err)
	}
	clk.Advance(65 * time.Second)
	upOuts := drainSelfQueue(t, ctx, svc.Ingestor)
	for _, o := range append(downOuts, upOuts...) {
		if strings.Contains(o.PublicSummary, "https://") || strings.Contains(o.PublicSummary, "timeout") {
			t.Fatalf("断连摘要泄露原始故障详情: %q", o.PublicSummary)
		}
	}
	expsAfter, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(expsAfter) != 1 || !strings.Contains(expsAfter[0].Body, "重新连上") {
		t.Fatalf("P1-05 违约：单次断连+恢复后 cog_experience 必须恰好 1 条恢复经历，实际 %d 条: %+v err=%v", len(expsAfter), expsAfter, err)
	}

	// 重复投递旧断连事件与恢复事件，活跃经历仍严格 == 1 条
	allChEvs, err := backend.EventLog.List(ctx, event.Query{Kinds: []event.Kind{event.KindSystemChannelDisconnected, event.KindSystemChannelReconnected}})
	if err != nil || len(allChEvs) == 0 {
		t.Fatalf("读取通道事件日志失败: %+v err=%v", allChEvs, err)
	}
	for _, ev := range allChEvs {
		if _, err := svc.Ingestor.ProcessDelivery(ctx, event.Delivery{Event: ev, Owner: person.OwnerID}); err != nil {
			t.Fatalf("重复投递通道事件 %s 失败: %v", ev.Kind, err)
		}
	}
	expsReplay, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(expsReplay) != 1 {
		t.Fatalf("P1-05 重复投递后 cog_experience 仍必须严格 == 1 条，实际: %d %+v", len(expsReplay), expsReplay)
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
	for _, kind := range []event.Kind{event.KindAccountProfileChanged, event.KindAccountFollowerDeltaSummary, event.KindAccountLiveStarted, event.KindAccountLiveEnded, event.KindAccountAuthExpired, event.KindAccountRiskControlTriggered} {
		e := accPub
		e.Kind = kind
		if kind == event.KindAccountAuthExpired || kind == event.KindAccountRiskControlTriggered {
			e.Severity = 3
		}
		res, err := gate.Evaluate(ctx, event.Delivery{Owner: person.OwnerID, Event: e})
		if err != nil || res.Action != "stay_silent" || res.Reason != "context_only" || fast.calls != 0 || strong.calls != 0 {
			t.Fatalf("M3.5 Context-Only 事件绝不可绕过 stay_silent 主动发言: res=%+v fast=%d strong=%d err=%v", res, fast.calls, strong.calls, err)
		}

	}
	// 4. 校验 account 域隐私：profile_changed 对公开可见；risk_control_triggered (Severity=3) 仅主人可见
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

// TestTimeRhythmTwoDayTimelineAndMidnightRestart (P1-04 回归):
// 验证连续两天完整时间线（Day1 18:00/23:00 → Day2 00:00 仅发 new_day_started → 午夜重启 0 重复 →
// Day2 06/12/18/23:00 真实切换不被吞）。
func TestTimeRhythmTwoDayTimelineAndMidnightRestart(t *testing.T) {
	ctx := t.Context()
	loc, err := selfperception.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{t: time.Date(2026, 12, 22, 18, 5, 0, 0, loc).UTC()}
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	shadow := backend.Shadow()

	newSvc := func() *selfperception.Service {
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
		return svc
	}

	svc := newSvc()
	stepAt := func(s *selfperception.Service, local time.Time) []selfperception.IngestOutcome {
		t.Helper()
		clk.Set(local)
		if err := s.TimeRhythm.Check(ctx); err != nil {
			t.Fatalf("TimeRhythm.Check(%v) 失败: %v", local, err)
		}
		return drainSelfQueue(t, ctx, s.Ingestor)
	}

	// Day1 18:05 -> evening
	if outs := stepAt(svc, time.Date(2026, 12, 22, 18, 5, 0, 0, loc)); len(outs) != 1 || outs[0].PublicSummary != "现在到了傍晚" {
		t.Fatalf("Day1 18:05 应触发 evening: %+v", outs)
	}
	// Day1 23:05 -> late_night
	if outs := stepAt(svc, time.Date(2026, 12, 22, 23, 5, 0, 0, loc)); len(outs) != 1 || outs[0].PublicSummary != "现在到了深夜" {
		t.Fatalf("Day1 23:05 应触发 late_night: %+v", outs)
	}
	// Day2 00:05 -> 仅触发 new_day_started，绝不重复发 late_night
	outsMidnight := stepAt(svc, time.Date(2026, 12, 23, 0, 5, 0, 0, loc))
	if len(outsMidnight) != 1 || outsMidnight[0].Kind != event.KindEnvNewDayStarted {
		t.Fatalf("P1-04 违约：Day2 00:05 仅应发 new_day_started，不应重复发 late_night: %+v", outsMidnight)
	}
	// Day2 00:30 模拟午夜重启 -> 0 新事件
	restarted := newSvc()
	if outs := stepAt(restarted, time.Date(2026, 12, 23, 0, 30, 0, 0, loc)); len(outs) != 0 {
		t.Fatalf("P1-04 午夜重启不应重复发任何时间事件: %+v", outs)
	}
	// Day2 06/12/18/23:00 四个时段全部完整触发，特别是 23:05 的 late_night 绝不被去重吞掉
	want := []struct {
		hour int
		sub  string
	}{
		{6, "现在到了早上"},
		{12, "现在到了中午"},
		{18, "现在到了傍晚"},
		{23, "现在到了深夜"},
	}
	for _, w := range want {
		outs := stepAt(restarted, time.Date(2026, 12, 23, w.hour, 5, 0, 0, loc))
		if len(outs) != 1 || outs[0].Kind != event.KindEnvTimeSegmentChanged || outs[0].PublicSummary != w.sub {
			t.Fatalf("Day2 %02d:05 期望 %q，实际: %+v", w.hour, w.sub, outs)
		}
	}
}

type flakySelfQueue struct {
	event.SelfQueue
	failEnqueue bool
}

func (f *flakySelfQueue) Enqueue(ctx context.Context, owner string, ev event.Event) error {
	if f.failEnqueue {
		return errors.New("模拟 outbox 瞬时写入失败")
	}
	return f.SelfQueue.Enqueue(ctx, owner, ev)
}

// TestCapabilityRoundTripABABAndPublishFailureRecovery (P1-06 回归):
// 验证 A→B→A→B 往返能力变更均不被永久去重，且发布瞬时失败时不提前推进快照、重启可恢复。
func TestCapabilityRoundTripABABAndPublishFailureRecovery(t *testing.T) {
	ctx := t.Context()
	clk := &fakeClock{t: time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)}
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

	capA := selfperception.CapabilityManifest{Tools: []string{"memory_search"}}
	capB := selfperception.CapabilityManifest{Tools: []string{"memory_search", "web_search"}}
	capC := selfperception.CapabilityManifest{Tools: []string{"memory_search", "web_search", "live_status"}}

	// 基线 A -> A→B (#1) -> B→A (#2) -> A→B (#3)
	if _, _, err := svc.Capabilities.Check(ctx, capA); err != nil {
		t.Fatal(err)
	}
	for i, target := range []selfperception.CapabilityManifest{capB, capA, capB} {
		clk.Advance(time.Minute)
		added, removed, err := svc.Capabilities.Check(ctx, target)
		if err != nil || (len(added) == 0 && len(removed) == 0) {
			t.Fatalf("往返步骤 %d 失败: added=%v removed=%v err=%v", i+1, added, removed, err)
		}
		outs := drainSelfQueue(t, ctx, svc.Ingestor)
		if len(outs) != 1 || !outs[0].PersistedExperience || !outs[0].ExperienceInserted {
			t.Fatalf("P1-06 往返步骤 %d 应独立沉淀新经历（不被永久去重）: %+v", i+1, outs)
		}
	}
	exps, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(exps) != 3 {
		t.Fatalf("A→B→A→B 往返应产生 3 条独立经历，实际 %d: %+v err=%v", len(exps), exps, err)
	}

	// 注入发布瞬时失败（B→C）：必须返回错误且快照留在 B；故障恢复后重启再次 Check(C) 成功发布并落库 #4
	flaky := &flakySelfQueue{SelfQueue: shadow, failEnqueue: true}
	flakySvc, err := selfperception.NewService(selfperception.Deps{
		Events:      nil, // 走 flaky.Enqueue 直接测试发布失败分支
		Queue:       flaky,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	if _, _, err := flakySvc.Capabilities.Check(ctx, capC); err == nil {
		t.Fatal("发布失败时 Check 应返回错误")
	}
	// 恢复发布通道并模拟重启后再次 Check(C)
	flaky.failEnqueue = false
	recoveredSvc, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}
	added, _, err := recoveredSvc.Capabilities.Check(ctx, capC)
	if err != nil || len(added) != 1 {
		t.Fatalf("发布失败后重启应可恢复检测 B→C: added=%v err=%v", added, err)
	}
	outs := drainSelfQueue(t, ctx, recoveredSvc.Ingestor)
	if len(outs) != 1 || !outs[0].ExperienceInserted {
		t.Fatalf("恢复后 B→C 应成功落库: %+v", outs)
	}
	exps, err = shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(exps) != 4 {
		t.Fatalf("发布失败恢复后应累计 4 条能力变更经历，实际 %d: %+v", len(exps), exps)
	}
}

type casInterceptSnapshotStore struct {
	self.StateSnapshotStore
	targetKey string
	onCAS     func(ctx context.Context)
	triggered bool
}

func (c *casInterceptSnapshotStore) CompareAndSwapSnapshot(ctx context.Context, expectedHash string, snap self.StateSnapshot) (self.SnapshotSaveResult, bool, error) {
	if !c.triggered && snap.SnapshotKey == c.targetKey && c.onCAS != nil {
		c.triggered = true
		c.onCAS(ctx)
	}
	return c.StateSnapshotStore.CompareAndSwapSnapshot(ctx, expectedHash, snap)
}

// TestIdleMilestonePaginationMultiTierConcurrentResetAndNoWarmResurrection (P1-07 回归):
// 1. 超过 500 个线程时分页扫描不饿死最老静默线程；
// 2. 从 0h 跃迁至 80h 时按序推进 6h / 24h / 72h 全部三档不漏发；
// 3. Check 期间并发发生新互动 RecordInteraction 时 CAS 拒绝旧写覆写；
// 4. 新互动清空后重启 Warm 与迟到旧事件均绝不复燃静默提示。
func TestIdleMilestonePaginationMultiTierConcurrentResetAndNoWarmResurrection(t *testing.T) {
	ctx := t.Context()
	clk := &fakeClock{t: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)}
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

	// 1. 超过 500 个线程：最早互动的 room-0001（比后续 519 个更早更新），推进 7h 后必须被扫描触发
	if err := svc.RecordInteraction(ctx, event.ChannelLive, "live:room:0001", clk.Now()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Hour)
	for i := 2; i <= 520; i++ {
		tid := "live:room:" + string(rune('0'+(i/1000)%10)) + string(rune('0'+(i/100)%10)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10))
		if err := svc.RecordInteraction(ctx, event.ChannelLive, tid, clk.Now()); err != nil {
			t.Fatal(err)
		}
	}
	clk.Advance(5 * time.Hour) // room-0001 满 7h，其余 519 个仅 5h
	if err := svc.Idle.Check(ctx); err != nil {
		t.Fatal(err)
	}
	outs520 := drainSelfQueue(t, ctx, svc.Ingestor)
	if len(outs520) != 1 || !strings.Contains(outs520[0].PublicSummary, "6 小时") {
		t.Fatalf("P1-07 超过 500 线程时最老线程应被分页扫到并触发 6h: %+v", outs520)
	}

	// 2. 跨多阶梯不漏发：单一线程从 0h 直接跃迁至 80h，按序触发 6h / 24h / 72h 全部三档
	if err := svc.RecordInteraction(ctx, event.ChannelDM, "dm:fish:multi", clk.Now()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(80 * time.Hour)
	if err := svc.Idle.Check(ctx); err != nil {
		t.Fatal(err)
	}
	outsMulti := drainSelfQueue(t, ctx, svc.Ingestor)
	var multiHours []string
	for _, o := range outsMulti {
		if o.Kind == event.KindEnvChannelIdleMilestone && strings.Contains(o.PublicSummary, "私信已经安静了") {
			multiHours = append(multiHours, o.PublicSummary)
		}
	}
	if len(multiHours) != 3 ||
		!strings.Contains(multiHours[0], "6 小时") ||
		!strings.Contains(multiHours[1], "24 小时") ||
		!strings.Contains(multiHours[2], "72 小时") {
		t.Fatalf("P1-07 跨 80h 应按序产出 6h/24h/72h 三档，实际: %v", multiHours)
	}

	// 3. 并发新互动重置 CAS 保护：Check 写回前一瞬间插入新互动，旧 Check 不得覆写新互动时间
	b2 := inmem.New()
	b2.DB.SetNow(clk.Now)
	sh2 := b2.Shadow()
	baseTime := clk.Now()
	newInteractTime := baseTime.Add(7 * time.Hour)
	intercept := &casInterceptSnapshotStore{
		StateSnapshotStore: sh2,
		targetKey:          "env:idle:live:live:race",
	}
	svcRace, err := selfperception.NewService(selfperception.Deps{
		Events:      b2.EventLog,
		Queue:       sh2,
		Snapshots:   intercept,
		Experiences: sh2,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svcRace.RecordInteraction(ctx, event.ChannelLive, "live:race", baseTime); err != nil {
		t.Fatal(err)
	}
	intercept.onCAS = func(cbCtx context.Context) {
		_ = svcRace.RecordInteraction(cbCtx, event.ChannelLive, "live:race", newInteractTime)
	}
	clk.Advance(7 * time.Hour)
	if err := svcRace.Idle.Check(ctx); err != nil {
		t.Fatal(err)
	}
	snapAfter, err := sh2.GetSnapshot(ctx, "env:idle:live:live:race")
	if err != nil {
		t.Fatal(err)
	}
	var stAfter struct {
		LastInteractionAt  time.Time `json:"last_interaction_at"`
		LastMilestoneHours int       `json:"last_milestone_hours"`
	}
	if err := json.Unmarshal(snapAfter.StateJSON, &stAfter); err != nil {
		t.Fatal(err)
	}
	if !stAfter.LastInteractionAt.Equal(newInteractTime.Truncate(time.Microsecond)) || stAfter.LastMilestoneHours != 0 {
		t.Fatalf("P1-07 并发 Check 不得覆写新互动重置态: got=%+v wantTime=%v", stAfter, newInteractTime)
	}

	// 4. 重启 Warm 与迟到旧事件均绝不复燃静默提示
	b3 := inmem.New()
	b3.DB.SetNow(clk.Now)
	sh3 := b3.Shadow()
	svcWarm, err := selfperception.NewService(selfperception.Deps{
		Events:      b3.EventLog,
		Queue:       sh3,
		Snapshots:   sh3,
		Experiences: sh3,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}
	tStart := clk.Now()
	if err := svcWarm.RecordInteraction(ctx, event.ChannelLive, "live:warm", tStart); err != nil {
		t.Fatal(err)
	}
	clk.Advance(7 * time.Hour)
	if err := svcWarm.Idle.Check(ctx); err != nil {
		t.Fatal(err)
	}
	staleEvs := drainSelfQueue(t, ctx, svcWarm.Ingestor)
	if len(staleEvs) != 1 {
		t.Fatalf("预期触发 1 条 6h 静默事件: %+v", staleEvs)
	}
	// 新互动清空并持久化重置态
	clk.Advance(10 * time.Minute)
	if err := svcWarm.RecordInteraction(ctx, event.ChannelLive, "live:warm", clk.Now()); err != nil {
		t.Fatal(err)
	}
	// 模拟进程重启并 Warm
	restartedWarm, err := selfperception.NewService(selfperception.Deps{
		Events:      b3.EventLog,
		Queue:       sh3,
		Snapshots:   sh3,
		Experiences: sh3,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := restartedWarm.Ingestor.Warm(ctx); err != nil {
		t.Fatal(err)
	}
	if view := restartedWarm.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: clk.Now(), Channel: event.ChannelLive, ThreadID: "live:warm",
	}); view.ThreadIdleNote != "" {
		t.Fatalf("P1-07 违约：重启 Warm 复燃了已清空的静默提示: %q", view.ThreadIdleNote)
	}
	// 迟到旧静默事件再次投递到 Ingestor，也绝不可复燃
	oldList, err := b3.EventLog.List(ctx, event.Query{Kinds: []event.Kind{event.KindEnvChannelIdleMilestone}})
	if err != nil || len(oldList) == 0 {
		t.Fatalf("缺少历史静默事件: %+v err=%v", oldList, err)
	}
	if _, err := restartedWarm.Ingestor.ProcessDelivery(ctx, event.Delivery{Event: oldList[0], Owner: person.OwnerID}); err != nil {
		t.Fatal(err)
	}
	if view := restartedWarm.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: clk.Now(), Channel: event.ChannelLive, ThreadID: "live:warm",
	}); view.ThreadIdleNote != "" {
		t.Fatalf("P1-07 违约：迟到旧静默事件复燃了静默提示: %q", view.ThreadIdleNote)
	}
}

// TestIdleMilestoneOpaqueIDAndPublishTimeoutRetry (P1-R2-01 & P1-R2-04 回归):
// 1. 静默事件 ID 必须为不透明短摘要（绝不编码私聊 ThreadID/账号/UID），且保持 006h < 024h < 072h 升序；
// 2. 发布超时/失败时快照绝不提前推进，下轮重试自然恢复；
// 3. 发布后、CAS 前并发新互动重置时，新互动不被覆写且迟到旧事件被 Ingestor 忽略。
func TestIdleMilestoneOpaqueIDAndPublishTimeoutRetry(t *testing.T) {
	ctx := t.Context()
	clk := &fakeClock{t: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)}
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	shadow := backend.Shadow()

	flaky := &flakySelfQueue{SelfQueue: shadow, failEnqueue: true}
	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      nil, // 走 flaky.Enqueue 直接注入发布超时
		Queue:       flaky,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}

	const privateThread = "dm:fish:synth-alice-uid99"
	if err := svc.RecordInteraction(ctx, event.ChannelDM, privateThread, clk.Now()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(7 * time.Hour)

	// 1. 发布失败/超时：必须报错且快照 LastMilestoneHours 保持 0（绝不提前推进导致漏发）
	if err := svc.Idle.Check(ctx); err == nil {
		t.Fatal("发布失败时 Idle.Check 应返回错误")
	}
	snapFail, err := shadow.GetSnapshot(ctx, "env:idle:dm:"+privateThread)
	if err != nil {
		t.Fatal(err)
	}
	var stFail struct {
		LastMilestoneHours int `json:"last_milestone_hours"`
	}
	if err := json.Unmarshal(snapFail.StateJSON, &stFail); err != nil {
		t.Fatal(err)
	}
	if stFail.LastMilestoneHours != 0 {
		t.Fatalf("P1-R2-04 违约：发布失败后快照不得推进，实际 LastMilestoneHours=%d", stFail.LastMilestoneHours)
	}

	// 2. 故障恢复后下轮重试成功，且事件 ID 严格不透明（不含私聊 ThreadID/账号/UID）
	flaky.failEnqueue = false
	if err := svc.Idle.Check(ctx); err != nil {
		t.Fatalf("故障恢复后重试 Idle.Check 应成功: %v", err)
	}
	outs := drainSelfQueue(t, ctx, svc.Ingestor)
	if len(outs) != 1 || !strings.Contains(outs[0].PublicSummary, "6 小时") {
		t.Fatalf("重试后应成功发出 6h 静默事件: %+v", outs)
	}
	idStr := outs[0].EventID
	if !strings.HasPrefix(idStr, "evt:idle:") || !strings.HasSuffix(idStr, ":006h") {
		t.Fatalf("静默事件 ID 应为不透明短摘要格式 evt:idle:<hex>:006h，实际: %q", idStr)
	}
	for _, forbidden := range []string{"dm:fish", "synth-alice", "uid99", privateThread} {
		if strings.Contains(idStr, forbidden) {
			t.Fatalf("P1-R2-01 违约：静默事件 ID 泄露私聊线程/账号 %q: %q", forbidden, idStr)
		}
	}

	// 3. 发布成功与 CAS 推进之间并发发生 RecordInteraction：新互动不被覆写且滞留旧事件被 Ingestor 忽略
	b2 := inmem.New()
	b2.DB.SetNow(clk.Now)
	sh2 := b2.Shadow()
	baseT := clk.Now()
	resetT := baseT.Add(7 * time.Hour)
	intercept := &casInterceptSnapshotStore{
		StateSnapshotStore: sh2,
		targetKey:          "env:idle:dm:" + privateThread,
	}
	svcRace, err := selfperception.NewService(selfperception.Deps{
		Events:      b2.EventLog,
		Queue:       sh2,
		Snapshots:   intercept,
		Experiences: sh2,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svcRace.RecordInteraction(ctx, event.ChannelDM, privateThread, baseT); err != nil {
		t.Fatal(err)
	}
	intercept.onCAS = func(cbCtx context.Context) {
		_ = svcRace.RecordInteraction(cbCtx, event.ChannelDM, privateThread, resetT)
	}
	clk.Advance(7 * time.Hour)
	if err := svcRace.Idle.Check(ctx); err != nil {
		t.Fatal(err)
	}
	// 消费刚发布在 outbox 中的旧周期静默事件：Ingestor 须按新互动周期忽略，不污染 RuntimeView
	_ = drainSelfQueue(t, ctx, svcRace.Ingestor)
	if view := svcRace.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: clk.Now(), Channel: event.ChannelDM, ThreadID: privateThread,
	}); view.ThreadIdleNote != "" {
		t.Fatalf("P1-R2-04 违约：并发新互动后滞留旧静默事件不应污染 RuntimeView: %q", view.ThreadIdleNote)
	}
}

// TestIdleMilestoneInterleavedConsumeBeforeCASNotDropped (P1-R3-01 回归):
// 验证先 Publish 后 CAS 交错窗口内：
//  1. 无新互动时，Ingestor 抢在 CAS 推进 LastMilestoneHours 前调用 Step 消费，绝不误判为过期丢弃，
//     必须返回 UpdatedRuntime=true 且 RuntimeView.ThreadIdleNote 包含 6 小时提示；
//  2. 同窗口内若并发发生了新互动 RecordInteraction，则旧周期事件仍被精确忽略（UpdatedRuntime=false）。
func TestIdleMilestoneInterleavedConsumeBeforeCASNotDropped(t *testing.T) {
	ctx := t.Context()
	clk := &fakeClock{t: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)}
	const privateThread = "dm:fish:interleave-cas"
	const snapKey = "env:idle:dm:" + privateThread

	// 场景 1：Publish 成功、CAS 执行前 Ingestor 提前 Step（无新互动）
	b1 := inmem.New()
	b1.DB.SetNow(clk.Now)
	sh1 := b1.Shadow()
	intercept1 := &casInterceptSnapshotStore{
		StateSnapshotStore: sh1,
		targetKey:          snapKey,
	}
	svc1, err := selfperception.NewService(selfperception.Deps{
		Events:      b1.EventLog,
		Queue:       sh1,
		Snapshots:   intercept1,
		Experiences: sh1,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc1.RecordInteraction(ctx, event.ChannelDM, privateThread, clk.Now()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(7 * time.Hour)

	var (
		interleavedRan   bool
		preCASMilestone  int
		interleavedOut   selfperception.IngestOutcome
		interleavedErr   error
		viewDuringPreCAS self.RuntimePerceptionView
	)
	intercept1.onCAS = func(cbCtx context.Context) {
		interleavedRan = true
		snap, serr := sh1.GetSnapshot(cbCtx, snapKey)
		if serr == nil {
			var st struct {
				LastMilestoneHours int `json:"last_milestone_hours"`
			}
			_ = json.Unmarshal(snap.StateJSON, &st)
			preCASMilestone = st.LastMilestoneHours
		}
		interleavedOut, interleavedErr = svc1.Ingestor.Step(cbCtx)
		viewDuringPreCAS = svc1.RuntimeView(cbCtx, self.RuntimePerceptionQuery{
			Now: clk.Now(), Channel: event.ChannelDM, ThreadID: privateThread,
		})
	}
	if err := svc1.Idle.Check(ctx); err != nil {
		t.Fatalf("交错场景 Idle.Check 失败: %v", err)
	}
	if !interleavedRan {
		t.Fatal("测试夹具未触发 Publish 后 / CAS 前交错拦截")
	}
	if preCASMilestone != 0 {
		t.Fatalf("交错拦截时 CAS 尚未执行，预期 LastMilestoneHours=0，实际=%d", preCASMilestone)
	}
	if interleavedErr != nil {
		t.Fatalf("P1-R3-01 交错 Step 应成功消费刚发布的 6h 事件: err=%v", interleavedErr)
	}
	if !interleavedOut.UpdatedRuntime {
		t.Fatalf("P1-R3-01 违约：CAS 前提前消费有效 6h 静默事件不得被误判过期丢弃: %+v", interleavedOut)
	}
	if !strings.Contains(viewDuringPreCAS.ThreadIdleNote, "6 小时") {
		t.Fatalf("P1-R3-01 违约：交错消费后 RuntimeView.ThreadIdleNote 应包含 6 小时提示，实际: %q", viewDuringPreCAS.ThreadIdleNote)
	}
	if viewAfter := svc1.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: clk.Now(), Channel: event.ChannelDM, ThreadID: privateThread,
	}); !strings.Contains(viewAfter.ThreadIdleNote, "6 小时") {
		t.Fatalf("Check 完成后 RuntimeView.ThreadIdleNote 应保持包含 6 小时提示，实际: %q", viewAfter.ThreadIdleNote)
	}

	// 场景 2：Publish 后、CAS 前发生并发新互动，再立即 Step 消费旧事件 -> 必须忽略
	b2 := inmem.New()
	b2.DB.SetNow(clk.Now)
	sh2 := b2.Shadow()
	intercept2 := &casInterceptSnapshotStore{
		StateSnapshotStore: sh2,
		targetKey:          snapKey,
	}
	svc2, err := selfperception.NewService(selfperception.Deps{
		Events:      b2.EventLog,
		Queue:       sh2,
		Snapshots:   intercept2,
		Experiences: sh2,
		Options:     selfperception.Options{Now: clk.Now},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc2.RecordInteraction(ctx, event.ChannelDM, privateThread, clk.Now()); err != nil {
		t.Fatal(err)
	}
	clk.Advance(7 * time.Hour)

	var (
		resetOut selfperception.IngestOutcome
		resetErr error
	)
	intercept2.onCAS = func(cbCtx context.Context) {
		_ = svc2.RecordInteraction(cbCtx, event.ChannelDM, privateThread, clk.Now())
		resetOut, resetErr = svc2.Ingestor.Step(cbCtx)
	}
	if err := svc2.Idle.Check(ctx); err != nil {
		t.Fatalf("并发重置交错场景 Idle.Check 失败: %v", err)
	}
	if resetErr != nil {
		t.Fatalf("并发重置交错 Step 应认领滞留旧事件: err=%v", resetErr)
	}
	if resetOut.UpdatedRuntime {
		t.Fatalf("并发新互动后旧周期静默事件必须被精确忽略 (UpdatedRuntime=false): %+v", resetOut)
	}
	if view := svc2.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: clk.Now(), Channel: event.ChannelDM, ThreadID: privateThread,
	}); view.ThreadIdleNote != "" {
		t.Fatalf("并发新互动后 RuntimeView.ThreadIdleNote 必须为空，实际: %q", view.ThreadIdleNote)
	}
}

// TestChannelDisconnectSurvivesEightDaysAndMergesToOne (P1-R2-02 回归):
// 验证未恢复（Resolved=false）的断连周期在超过 7 天 TTL（8 天）并触发清理与 Warm 后仍保留映射，
// 最终恢复到达及重复投递后 cog_experience 中活跃经历严格 == 1 条。
func TestChannelDisconnectSurvivesEightDaysAndMergesToOne(t *testing.T) {
	ctx := t.Context()
	clk := &fakeClock{t: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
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

	// Day 0：持续断连 >= 60s 并先被消费落库（Resolved=false）
	if err := svc.OnChannelDisconnected(ctx, event.ChannelLive, "long outage"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(65 * time.Second)
	if err := svc.Channels.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	clk.Advance(65 * time.Second)
	_ = drainSelfQueue(t, ctx, svc.Ingestor)

	expsMid, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(expsMid) != 1 || !strings.Contains(expsMid[0].Body, "断开") {
		t.Fatalf("持续断连中期应恰好 1 条断连经历: %+v err=%v", expsMid, err)
	}

	// 推进 8 天（> 7 天 TTL），并触发其他事件清理与 Warm
	clk.Advance(8 * 24 * time.Hour)
	if err := svc.TimeRhythm.Check(ctx); err != nil {
		t.Fatal(err)
	}
	_ = drainSelfQueue(t, ctx, svc.Ingestor)
	if err := svc.Ingestor.Warm(ctx); err != nil {
		t.Fatal(err)
	}

	// Day 8：通道恢复 -> 必须仍能找到未恢复周期记录并合并撤回旧断连经历，最终严格 == 1 条
	if err := svc.OnChannelReconnected(ctx, event.ChannelLive); err != nil {
		t.Fatal(err)
	}
	clk.Advance(65 * time.Second)
	_ = drainSelfQueue(t, ctx, svc.Ingestor)

	expsFinal, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(expsFinal) != 1 || !strings.Contains(expsFinal[0].Body, "重新连上") {
		t.Fatalf("P1-R2-02 违约：8 天超长断连恢复后活跃经历必须严格 == 1 条，实际 %d: %+v err=%v", len(expsFinal), expsFinal, err)
	}

	// 重复投递旧断连与恢复事件，活跃经历仍严格 == 1 条
	evs, err := backend.EventLog.List(ctx, event.Query{Kinds: []event.Kind{event.KindSystemChannelDisconnected, event.KindSystemChannelReconnected}})
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range evs {
		if _, err := svc.Ingestor.ProcessDelivery(ctx, event.Delivery{Event: ev, Owner: person.OwnerID}); err != nil {
			t.Fatal(err)
		}
	}
	expsReplay, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 20})
	if err != nil || len(expsReplay) != 1 {
		t.Fatalf("8 天恢复后重复投递活跃经历仍须严格 == 1 条，实际 %d: %+v", len(expsReplay), expsReplay)
	}
}

func TestS4BCommentOutage(t *testing.T) {
	ctx := t.Context()
	clk := &fakeClock{t: time.Now()}
	b := inmem.New()
	b.DB.SetNow(clk.Now)
	s := b.Shadow()
	svc, err := selfperception.NewService(selfperception.Deps{Events: b.EventLog, Queue: s, Snapshots: s, Experiences: s, Options: selfperception.Options{Now: clk.Now, ChannelDebounce: 30 * time.Second}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(down, up int) {
		t.Helper()
		for k, n := range map[event.Kind]int{event.KindSystemChannelDisconnected: down, event.KindSystemChannelReconnected: up} {
			rows, err := b.EventLog.List(ctx, event.Query{Kinds: []event.Kind{k}})
			if err != nil || len(rows) != n {
				t.Fatalf("%s got=%d want=%d err=%v", k, len(rows), n, err)
			}
		}
	}
	observe := func(healthy bool, n int) {
		t.Helper()
		for range n {
			if healthy {
				err = svc.OnChannelReconnected(ctx, event.ChannelComment)
			} else {
				err = svc.OnChannelDisconnected(ctx, event.ChannelComment, "health_degraded")
			}
			if err != nil {
				t.Fatal(err)
			}
			clk.Advance(time.Second)
			if err := svc.Channels.Tick(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	observe(false, 29)
	check(0, 0)
	observe(false, 31)
	check(1, 0)
	observe(true, 3)
	observe(false, 10)
	check(1, 0)
	observe(true, 40)
	check(1, 1)
	observe(false, 60)
	check(2, 1)
}
