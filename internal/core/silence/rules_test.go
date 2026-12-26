package silence

import (
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestRules(t *testing.T) {
	for _, p := range []string{"", "  ", "确实！", "嗯嗯", "哈哈哈", "嗯嗯，确实哈哈。"} {
		v := Parse(`{"action":"SPEAK","utility_score":1,"proposition":"` + p + `"}`)
		if v.Action != "SILENT" || v.Reason != "low_utility" {
			t.Fatal(v)
		}
	}
	if Backoff(100) != 30*time.Minute {
		t.Fatal("冷却未封顶")
	}
	var h Echo
	now := time.Now()
	h.Remember("一起去海边看今天的日落吧", now)
	if !h.Duplicate("一起去海边看今天的日落吧！", now) || !h.Duplicate("一起去海边看今天的日落呀", now) {
		t.Fatal("重复漏过")
	}
	for range 5 {
		h.Remember("潮汐", now)
	}
	if !h.Duplicate("一起去海边看今天的日落吧", now) || h.Duplicate("一起去海边看今天的日落吧", now.Add(10*time.Minute)) {
		t.Fatal("哈希时窗")
	}
	for c, w := range map[event.Channel]time.Duration{event.ChannelQQ: 20 * time.Second, event.ChannelLive: 5 * time.Second} {
		e := event.Event{Channel: c, Text: "今晚看什么？"}
		if Yield(e, false) != w || Yield(e, true) != 0 {
			t.Fatal(c)
		}
	}
	var b Budget
	for i := range 5 {
		at := now.Add(time.Duration(i) * Gap)
		if b.Check(at, int64(i+1)) != "" {
			t.Fatal(i, b)
		}
		b = b.Spend(at, int64(i+1), int64(i+1))
	}
	if b.Check(now.Add(5*Gap), 6) != "" {
		t.Fatal("应补满第六次")
	}
	b = b.Spend(now.Add(5*Gap), 6, 6)
	if b.Check(now.Add(6*Gap), 7) != "budget" {
		t.Fatal("超额")
	}
}

func TestDirectPriorityQuotaLimiterAndStaleness(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)

	// 1. 独立优先配额：4 次突发，第 5 次命中 direct_quota，补充后恢复
	var db DirectBudget
	for i := range DirectCapacity {
		if reason := db.Check(now); reason != "" {
			t.Fatalf("第 %d 次独立优先配额不应拦截: %s", i, reason)
		}
		db = db.Spend(now)
	}
	if reason := db.Check(now); reason != "direct_quota" {
		t.Fatalf("耗尽独立优先配额应返回 direct_quota，实际: %q", reason)
	}
	if reason := db.Check(now.Add(DirectRefill)); reason != "" {
		t.Fatalf("补充一个周期后应恢复配额，实际: %q", reason)
	}

	// 2. 单用户恶意连 @ 独立限流，绝不影响其他用户
	var ul UserMentionLimiter
	if reason := ul.Check("spammer", now); reason != "" {
		t.Fatal(reason)
	}
	ul.Record("spammer", now)
	if reason := ul.Check("spammer", now.Add(2*time.Second)); reason != "direct_user_rate_limit" {
		t.Fatalf("短冷却内连续 @ 应命中 direct_user_rate_limit，实际: %q", reason)
	}
	if reason := ul.Check("other-user", now.Add(2*time.Second)); reason != "" {
		t.Fatalf("单用户限流不得误伤其他用户，实际: %q", reason)
	}
	ul.Record("spammer", now.Add(10*time.Second))
	ul.Record("spammer", now.Add(20*time.Second))
	if reason := ul.Check("spammer", now.Add(30*time.Second)); reason != "direct_user_rate_limit" {
		t.Fatalf("窗口内满 3 次后应触发 direct_user_rate_limit，实际: %q", reason)
	}
	if reason := ul.Check("spammer", now.Add(DirectUserWindow+time.Second)); reason != "" {
		t.Fatalf("滑窗过期后应恢复，实际: %q", reason)
	}

	// 3. 轻微 room_seq 滚动放行 vs 严重滚动/严重过期拦截
	if DirectStale(10, 10, now.Add(-time.Minute), now) {
		t.Fatal("零滚动不应判过期")
	}
	if DirectStale(10, 15, now.Add(-time.Minute), now) {
		t.Fatal("轻微滚动 (+5) 应放行")
	}
	if !DirectStale(10, 16, now.Add(-time.Minute), now) {
		t.Fatal("严重滚动 (+6) 应判过期")
	}
	if !DirectStale(10, 9, now.Add(-time.Minute), now) {
		t.Fatal("水位倒退应判过期")
	}
	if !DirectStale(10, 10, now.Add(-DirectMaxStaleAge-time.Second), now) {
		t.Fatal("超过最大时效窗应判严重过期")
	}

	// 4. SpendDirect 保留普通冷却与令牌桶，更新最近发言与水位并触发泛聊 RecentBurst
	ambient := Budget{Tokens: 0.4, UpdatedAt: now, CooldownUntil: now.Add(5 * time.Minute), ConsecutiveMisses: 2, RoomSeq: 10}
	after := ambient.SpendDirect(now.Add(time.Second), 12, 12)
	if !after.CooldownUntil.Equal(ambient.CooldownUntil) || after.RoomSeq != 12 || !after.RecentBurst(now.Add(5*time.Second)) {
		t.Fatalf("SpendDirect 状态异常: %+v", after)
	}
}

func TestCAPASoftWeightingByScene(t *testing.T) {
	// 1. 熟人倾诉 / 抛梗玩梗 / 冷场暖场 / 私聊：允许无新命题的自然短情绪共鸣
	for _, tc := range []struct {
		name string
		ctx  CAPAContext
		raw  string
	}{
		{
			name: "familiar_vent_resonance",
			ctx:  CAPAContext{Scene: SceneFamiliarVent, Familiar: true},
			raw:  `{"action":"SPEAK","proposition":"抱抱，确实太累了","utility_score":0.50,"emotion_score":0.82}`,
		},
		{
			name: "banter_empty_echo",
			ctx:  CAPAContext{Scene: SceneBanter},
			raw:  `{"action":"SPEAK","proposition":"哈哈哈确实","utility_score":0.66,"emotion_score":0.74}`,
		},
		{
			name: "cold_warmup_short",
			ctx:  CAPAContext{Scene: SceneColdWarmup, ColdRoom: true},
			raw:  `{"action":"SPEAK","proposition":"","utility_score":0.64}`,
		},
		{
			name: "private_companion_short",
			ctx:  CAPAContext{Private: true, Scene: ScenePrivateCompanion},
			raw:  `{"action":"SPEAK","proposition":"嗯嗯","utility_score":0.45}`,
		},
	} {
		v := ParseWithContext(tc.raw, tc.ctx)
		if v.Action != "SPEAK" {
			t.Fatalf("%s 应允许自然短情绪共鸣，实际: %+v", tc.name, v)
		}
	}

	// 2. 温暖场景下极低分噪声仍被拦截
	lowWarm := ParseWithContext(`{"action":"SPEAK","proposition":"","utility_score":0.20,"emotion_score":0.25}`, CAPAContext{Scene: SceneBanter})
	if lowWarm.Action != "SILENT" || lowWarm.Reason != "low_utility" {
		t.Fatalf("极低分噪声在玩梗场景下也应拦截: %+v", lowWarm)
	}

	// 3. 高密刷屏公屏或刚连发后抬高门槛，且客观信号压倒模型自报的 scene:"banter"
	for _, tc := range []struct {
		name string
		ctx  CAPAContext
		raw  string
	}{
		{
			name: "high_density_spam_blocks_echo",
			ctx:  CAPAContext{HighDensitySpam: true},
			raw:  `{"action":"SPEAK","proposition":"哈哈哈","utility_score":0.99,"emotion_score":0.99,"scene":"banter"}`,
		},
		{
			name: "high_density_spam_raises_bar",
			ctx:  CAPAContext{HighDensitySpam: true},
			raw:  `{"action":"SPEAK","proposition":"明天会降温两度","utility_score":0.78}`,
		},
		{
			name: "recent_self_burst_raises_bar",
			ctx:  CAPAContext{RecentSelfBurst: true, ConsecutiveSelf: 1},
			raw:  `{"action":"SPEAK","proposition":"今晚风有点大","utility_score":0.80}`,
		},
	} {
		v := ParseWithContext(tc.raw, tc.ctx)
		if v.Action != "SILENT" || v.Reason != "low_utility" {
			t.Fatalf("%s 高门槛应拦截，实际: %+v", tc.name, v)
		}
	}

	// 4. 高密刷屏公屏中超高价值新命题（>=0.85）仍可放行
	highVal := ParseWithContext(`{"action":"SPEAK","proposition":"直播间声音卡顿已切线路","utility_score":0.92}`, CAPAContext{HighDensitySpam: true})
	if highVal.Action != "SPEAK" {
		t.Fatalf("高门槛下高价值新命题应放行: %+v", highVal)
	}
}
