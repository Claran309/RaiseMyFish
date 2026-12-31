package event

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestM35SelfPerceptionSanitizedProjectorAndIdempotency(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	dirtyPayload := []byte(`{"cookie":"SESSDATA=canary999","token":"Bearer sk-secret","url":"https://api.openai.com/v1","http":429,"cost_usd":12.34,"stack":"panic: goroutine 9 /srv/RaiseMyFish/internal/adapters/llm/openai.go:88","route":"Strong→Fast"}`)
	dirtyText := "Cookie Header Token /srv/internal/ SESSDATA=canary999 https://api.openai.com/v1 HTTP 429 cost_usd=12.34 Strong→Fast panic: goroutine 9"

	cases := []struct {
		name      string
		ev        Event
		wantSub   string
		wantNoSub []string
	}{
		{
			name: "restart_recovered_minutes",
			ev: Event{
				Domain: System, Kind: KindSystemRestartRecovered, Scope: ScopeSystem,
				Channel: ChannelSystem, ThreadID: "system:self", Severity: 2, Delta: 1080,
				Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload,
			},
			wantSub: "约 18 分钟",
		},
		{
			name: "channel_disconnected",
			ev: Event{
				Domain: System, Kind: KindSystemChannelDisconnected, Scope: ScopeSystem,
				Channel: ChannelLive, ThreadID: "system:channel:live", Severity: 2,
				Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload,
			},
			wantSub: "直播间连接刚刚断开了",
		},
		{
			name: "channel_reconnected",
			ev: Event{
				Domain: System, Kind: KindSystemChannelReconnected, Scope: ScopeSystem,
				Channel: ChannelQQ, ThreadID: "system:channel:qq", Severity: 2,
				Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload,
			},
			wantSub: "QQ连接晃了一下",
		},
		{
			name: "routing_degraded",
			ev: Event{
				Domain: System, Kind: KindSystemRoutingDegraded, Scope: ScopeSystem,
				Channel: ChannelSystem, ThreadID: "system:routing", Severity: 2,
				Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload,
			},
			wantSub: "刚刚反应有点卡顿",
		},
		{
			name: "routing_recovered",
			ev: Event{
				Domain: System, Kind: KindSystemRoutingRecovered, Scope: ScopeSystem,
				Channel: ChannelSystem, ThreadID: "system:routing", Severity: 2,
				Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload,
			},
			wantSub: "现在恢复正常了",
		},
		{
			name: "capability_changed_whitelist_only",
			ev: Event{
				Domain: System, Kind: KindSystemCapabilityChanged, Scope: ScopeSystem,
				Channel: ChannelSystem, ThreadID: "system:self", Severity: 2,
				Tags: []string{
					"+tool:web_search",
					"+RaiseMyFish/internal/adapters/secret",
					"+/api/internal/debug",
					"-feature:vision",
					"-token=leak",
				},
				Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload,
			},
			wantSub:   "今天新解锁了能力：联网资料搜索；暂时下线了能力：画面视觉理解",
			wantNoSub: []string{"RaiseMyFish", "secret", "/api/internal", "token"},
		},
		{
			name: "env_time_segment_morning",
			ev: Event{
				Domain: Environment, Kind: KindEnvTimeSegmentChanged, Scope: ScopePublic,
				Channel: ChannelSystem, ThreadID: "environment:clock", Severity: 1, Delta: TimeSegmentMorning,
				Text: dirtyText, PublicSummary: dirtyText,
			},
			wantSub: "现在到了早上",
		},
		{
			name: "env_new_day_started",
			ev: Event{
				Domain: Environment, Kind: KindEnvNewDayStarted, Scope: ScopePublic,
				Channel: ChannelSystem, ThreadID: "environment:clock", Severity: 1,
				Text: dirtyText, PublicSummary: dirtyText,
			},
			wantSub: "新的一天开始了",
		},
		{
			name: "env_channel_idle_milestone",
			ev: Event{
				Domain: Environment, Kind: KindEnvChannelIdleMilestone, Scope: ScopeSystem,
				Channel: ChannelLive, ThreadID: "live:room:1", Severity: 1, Delta: 24,
				Text: dirtyText, PublicSummary: dirtyText,
			},
			wantSub: "直播间已经安静了约 24 小时",
		},
		{
			name: "account_profile_changed",
			ev: Event{
				Domain: Account, Kind: KindAccountProfileChanged, Scope: ScopeSystem,
				Channel: ChannelSystem, ThreadID: "account:bilibili:self", Severity: 2,
				Tags: []string{"face", "sign", "https://i0.hdslb.com/secret.jpg", "SESSDATA=abc"},
				Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload,
			},
			wantSub:   "账号资料有更新：头像、签名",
			wantNoSub: []string{"hdslb", "SESSDATA"},
		},
		{
			name: "account_risk_control_triggered",
			ev: Event{
				Domain: Account, Kind: KindAccountRiskControlTriggered, Scope: ScopeSystem,
				Channel: ChannelSystem, ThreadID: "account:bilibili:self", Severity: 3,
				Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload,
			},
			wantSub: "平台保护限制",
		},
		{
			name:    "account_live_started",
			ev:      Event{Domain: Account, Kind: KindAccountLiveStarted, Scope: ScopeSystem, Channel: ChannelSystem, ThreadID: "account:bilibili:self", Severity: 2, Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload},
			wantSub: "开播",
		},
		{
			name:    "account_live_ended",
			ev:      Event{Domain: Account, Kind: KindAccountLiveEnded, Scope: ScopeSystem, Channel: ChannelSystem, ThreadID: "account:bilibili:self", Severity: 2, Delta: 6, Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload},
			wantSub: "6 分钟",
		},
		{
			name:    "account_followers",
			ev:      Event{Domain: Account, Kind: KindAccountFollowerDeltaSummary, Scope: ScopeSystem, Channel: ChannelSystem, ThreadID: "account:bilibili:self", Severity: 2, Delta: 5, Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload},
			wantSub: "+5",
		},
		{
			name: "account_auth_expired",
			ev: Event{
				Domain: Account, Kind: KindAccountAuthExpired, Scope: ScopeSystem,
				Channel: ChannelSystem, ThreadID: "account:bilibili:self", Severity: 3,
				Text: dirtyText, PublicSummary: dirtyText, RawPayload: dirtyPayload,
			},
			wantSub: "登录态已失效",
		},
	}

	forbidden := []string{"Cookie", "Header", "Token", "/srv/internal/", "SESSDATA", "Bearer", "openai", "HTTP 429", "cost_usd", "12.34", "goroutine", "Strong→Fast", "http://", "https://"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ev := tc.ev
			if ev.ID == "" {
				ev.ID = "evt-test-" + tc.name
			}
			if !IsContextOnlySelfKind(ev.Kind) {
				t.Fatalf("M3.5 事件 %s 必须标记为 Context-Only", ev.Kind)
			}
			norm, err := ev.Normalize(now)
			if err != nil {
				t.Fatalf("Normalize 失败: %v", err)
			}
			if norm.RawPayload != nil || norm.Payload != nil || len(norm.Tags) != 0 {
				t.Fatalf("投影后必须清空 RawPayload/Payload/Tags: %+v", norm)
			}
			if !strings.Contains(norm.PublicSummary, tc.wantSub) || norm.Text != norm.PublicSummary {
				t.Fatalf("PublicSummary 不符合预期: got=%q wantSub=%q", norm.PublicSummary, tc.wantSub)
			}
			if err := ValidatePublicSummary(norm.PublicSummary); err != nil {
				t.Fatalf("安全投影未通过二次脱敏校验: %v (summary=%q)", err, norm.PublicSummary)
			}
			rawJSON, err := json.Marshal(norm)
			if err != nil {
				t.Fatal(err)
			}
			for _, bad := range append(append([]string(nil), forbidden...), tc.wantNoSub...) {
				if strings.Contains(string(rawJSON), bad) {
					t.Fatalf("序列化投影包含敏感泄露 %q: %s", bad, string(rawJSON))
				}
			}

			// 二次 Normalize 必须 100% 幂等（模拟 Outbox Claim 后二次校验）。
			again, err := norm.Normalize(now.Add(time.Second))
			if err != nil {
				t.Fatalf("二次 Normalize 失败: %v", err)
			}
			if again.PublicSummary != norm.PublicSummary || again.Text != norm.Text {
				t.Fatalf("二次 Normalize 丢失投影: first=%q second=%q", norm.PublicSummary, again.PublicSummary)
			}
		})
	}
}

func TestForgedCapabilitySummaryBlocked(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	forged := Event{
		Domain:        System,
		Kind:          KindSystemCapabilityChanged,
		Scope:         ScopeSystem,
		Channel:       ChannelSystem,
		ThreadID:      "system:self",
		Severity:      2,
		PublicSummary: "今天新解锁了能力：RaiseMyFish/internal/secret_pkg",
	}
	norm, err := forged.Normalize(now)
	if err != nil {
		t.Fatal(err)
	}
	if norm.PublicSummary != "可用能力有变化" {
		t.Fatalf("伪造的非白名单能力摘要应退回安全兜底文案，实际: %q", norm.PublicSummary)
	}
}

func TestValidatePublicSummaryBlocksAllLeakPatterns(t *testing.T) {
	dirtySamples := []string{
		"",
		"   ",
		"Cookie: SESSDATA=xyz",
		"Authorization: Bearer abc123",
		"调用 https://api.openai.com/v1 失败",
		"触发 HTTP 429 限流",
		"本次消耗 $0.05 cost_usd=0.05",
		"Strong→Fast 路由切换",
		"panic: goroutine 12 /srv/app/main.go:42",
		"RaiseMyFish/internal/adapters/postgres",
		"SELECT * FROM event_outbox",
	}
	for _, s := range dirtySamples {
		if err := ValidatePublicSummary(s); !errors.Is(err, ErrUnsafePublicSummary) {
			t.Errorf("样本 %q 应被 ValidatePublicSummary 阻断，实际 err=%v", s, err)
		}
	}
	if err := ValidatePublicSummary("刚刚反应有点卡顿，现在恢复正常了"); err != nil {
		t.Fatalf("合法脱敏文案不应被误拦: %v", err)
	}
}

func TestM35BatchMergeWindowsAndMaxWait(t *testing.T) {
	now := time.Unix(600, 0)

	// 1. 通道断连 Debounce (window=30s, max_wait=60s) 折叠并保留首事件 ID/DedupeKey/Seq 与最高 Severity
	ev1, err := (Event{
		ID: "ch-1", Seq: 101, DedupeKey: "ch-1", Domain: System, Kind: KindSystemChannelDisconnected,
		Scope: ScopeSystem, Channel: ChannelLive, ThreadID: "system:channel:live",
		Severity: 1, Delta: 5, CoalesceKey: "sys:ch:live", AfterSeconds: 30, OccurredAt: now,
	}).Normalize(now)
	if err != nil {
		t.Fatal(err)
	}
	b := NewBatch(ev1, now)
	ev2, err := (Event{
		ID: "ch-2", Seq: 102, DedupeKey: "ch-2", Domain: System, Kind: KindSystemChannelDisconnected,
		Scope: ScopeSystem, Channel: ChannelLive, ThreadID: "system:channel:live",
		Severity: 2, Delta: 45, CoalesceKey: "sys:ch:live", AfterSeconds: 30, OccurredAt: now.Add(25 * time.Second),
	}).Normalize(now.Add(25 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	merged, ok := b.Merge(NewBatch(ev2, now.Add(25*time.Second)))
	if !ok || merged.Event.Severity != 2 || merged.Event.Delta != 45 || merged.Event.ID != "ch-1" || merged.Event.Seq != 101 {
		t.Fatalf("通道断连折叠异常（须保留首事件 ID/Seq）: ok=%v merged=%+v", ok, merged)
	}
	// 再次在 50s 处推进，Due 必须封顶在 60s（max_wait=60s）
	merged2, ok := merged.Merge(NewBatch(ev2, now.Add(50*time.Second)))
	if !ok || !merged2.Due.Equal(now.Add(60*time.Second)) {
		t.Fatalf("Debounce max_wait 应封顶 60s: ok=%v due=%v", ok, merged2.Due.Sub(now))
	}

	// 2. account.follower_delta_summary 固定窗求和
	f1, _ := (Event{
		ID: "f-1", DedupeKey: "f-1", Domain: Account, Kind: KindAccountFollowerDeltaSummary,
		Scope: ScopeSystem, Channel: ChannelSystem, ThreadID: "account:self",
		Severity: 2, Delta: 6, CoalesceKey: "acc:follower", WindowSeconds: 300, OccurredAt: now,
	}).Normalize(now)
	f2 := f1
	f2.ID, f2.DedupeKey, f2.Delta = "f-2", "f-2", -2
	fb, ok := NewBatch(f1, now.Add(time.Second)).Merge(NewBatch(f2, now.Add(100*time.Second)))
	if !ok || fb.Event.Delta != 4 || fb.Event.PublicSummary != "关注人数阶段汇总变化 +4" {
		t.Fatalf("粉丝汇总固定窗求和异常: ok=%v fb=%+v", ok, fb)
	}
}

func TestW1Recovered(t *testing.T) {
	_, s := projectSelfSummary(Event{Kind: KindSystemRestartRecovered, OccurredAt: time.Date(2026, 12, 31, 13, 45, 0, 0, time.UTC)})
	if !strings.Contains(s, "2026-12-31 13:45") || strings.Contains(s, "刚刚") {
		t.Fatal(s)
	}
}
