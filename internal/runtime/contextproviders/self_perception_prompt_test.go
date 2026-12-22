package contextproviders

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/selfperception"
)

// TestSelfPerceptionPromptTier2OnlyAndPrefixByteInvariant 验证 Review Focus #5：
// 1. 自身感知 24h 摘要与时间节律只注入 PromptTier2Dynamic；
// 2. 跨渠道 Tier 0 静态前缀 100% 字节不变；
// 3. 同渠道 Tier 0 + Tier 1 静态前缀在注入各类 M3.5 事件前后 100% 字节不变；
// 4. Severity=3 系统告警与他线程静默提示严守受众与线程隔离。
func TestSelfPerceptionPromptTier2OnlyAndPrefixByteInvariant(t *testing.T) {
	ctx := t.Context()
	loc, err := selfperception.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 18, 30, 0, 0, loc).UTC()

	backend := inmem.New()
	backend.DB.SetNow(func() time.Time { return now })
	shadow := backend.Shadow()

	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: func() time.Time { return now }, TimeZone: "Asia/Shanghai"},
	})
	if err != nil {
		t.Fatal(err)
	}

	pack := persona.Pack{
		Meta:         persona.Meta{Name: "moyu", Version: "v4"},
		Constitution: "L0 宪法：绝不泄露私密，绝不编造事实。",
		Soul:         "你是一条清醒又可爱的鱼。",
		Rules:        "事实高于人格。",
		Samples:      "嗯，我在。",
		Contexts: map[string]string{
			"live": "直播间口径：短句轻松。",
			"dm":   "私信口径：温柔克制。",
		},
	}

	providers := All(Deps{
		Temporal:       shadow,
		Lessons:        shadow,
		LessonIdentity: shadow,
		Persona:        pack,
		SelfID:         "fish-self",
		Self:           backend.Self,
		SelfPerception: svc,
		Memory:         backend.Memory,
		Now:            func() time.Time { return now },
	})
	compiler, err := corecontext.NewCompiler(providers, nil, 8000, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	compileTiered := func(ch event.Channel, threadID, actorID string, priv bool, ownerIDs []string) corecontext.TieredPrompt {
		t.Helper()
		sc := scene.New(scene.Thread{ID: threadID, Kind: scene.KindRoom, Channel: ch, CreatedAt: now})
		req := corecontext.Request{
			ThreadID:    threadID,
			Scene:       sc,
			Audience:    event.Audience{Channel: ch, ThreadID: threadID, ActorID: actorID, Private: priv},
			OwnerIDs:    ownerIDs,
			ToolSchemas: "tool:live_status\ntool:recall_experiences",
			Now:         now,
		}
		snap, err := compiler.Compile(ctx, req)
		if err != nil {
			t.Fatalf("编译上下文失败: %v", err)
		}
		sections := make([]corecontext.SectionData, 0, len(providers))
		for _, p := range providers {
			sec, err := p.Provide(ctx, req)
			if err != nil {
				t.Fatalf("provider %s 失败: %v", p.Section(), err)
			}
			if sec.Section == "" {
				sec.Section = p.Section()
			}
			sections = append(sections, sec)
		}
		tiered := corecontext.RenderTiered(snap, sections)
		// 同时校验实际 Compiler.Compile 产物前缀与 RenderTiered 完全一致
		if !strings.HasPrefix(snap.Rendered, tiered.StaticPrefix) {
			t.Fatalf("Compiler.Compile 渲染前缀与 RenderTiered.StaticPrefix 不一致!\nrendered:\n%s\nprefix:\n%s", snap.Rendered, tiered.StaticPrefix)
		}
		return tiered
	}

	liveBefore := compileTiered(event.ChannelLive, "live:room:100", "viewer-1", false, []string{"owner-uid"})
	dmBefore := compileTiered(event.ChannelDM, "dm:fish:viewer-1", "viewer-1", true, []string{"owner-uid"})

	// 写入一批 M3.5 事件（时段切换、直播间静默 6h、能力新增、停机恢复、主人级风控告警）
	events := []event.Event{
		{
			ID: "m35-seg", DedupeKey: "m35-seg", Domain: event.Environment, Kind: event.KindEnvTimeSegmentChanged,
			Scope: event.ScopePublic, Channel: event.ChannelSystem, ThreadID: "environment:clock",
			Severity: 1, Delta: event.TimeSegmentEvening, OccurredAt: now,
		},
		{
			ID: "m35-idle-dm", DedupeKey: "m35-idle-dm", Domain: event.Environment, Kind: event.KindEnvChannelIdleMilestone,
			Scope: event.ScopeSystem, Channel: event.ChannelDM, ThreadID: "dm:fish:viewer-1",
			Severity: 1, Delta: 24, OccurredAt: now,
		},
		{
			ID: "m35-cap", DedupeKey: "m35-cap", Domain: event.System, Kind: event.KindSystemCapabilityChanged,
			Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:self",
			Severity: 2, Tags: []string{"+tool:web_search"}, OccurredAt: now,
		},
		{
			ID: "m35-profile", DedupeKey: "m35-profile", Domain: event.Account, Kind: event.KindAccountProfileChanged,
			Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:bilibili:self", Tags: []string{"face", "sign"}, Severity: 2, OccurredAt: now,
		},
		{
			ID: "m35-risk", DedupeKey: "m35-risk", Domain: event.Account, Kind: event.KindAccountRiskControlTriggered,
			Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:bilibili:self",
			Severity: 3, OccurredAt: now,
		},
	}
	for _, ev := range events {
		if _, err := backend.EventLog.AppendQueued(ctx, person.OwnerID, ev); err != nil {
			t.Fatal(err)
		}
	}
	for {
		_, err := svc.Ingestor.Step(ctx)
		if err == event.ErrNotFound {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	liveAfter := compileTiered(event.ChannelLive, "live:room:100", "viewer-1", false, []string{"owner-uid"})
	dmAfter := compileTiered(event.ChannelDM, "dm:fish:viewer-1", "viewer-1", true, []string{"owner-uid"})
	ownerDMAfter := compileTiered(event.ChannelDM, "dm:fish:owner-uid", "owner-uid", true, []string{"owner-uid"})

	if !strings.Contains(liveAfter.Tier2Dynamic, "头像") || !strings.Contains(dmAfter.Tier2Dynamic, "签名") {
		t.Fatal("账号变化未进入动态上下文")
	}
	// 1. 跨渠道 Tier 0 静态前缀 100% 字节不变
	if !bytes.Equal([]byte(liveBefore.Tier0Static), []byte(dmBefore.Tier0Static)) ||
		!bytes.Equal([]byte(liveAfter.Tier0Static), []byte(dmAfter.Tier0Static)) ||
		!bytes.Equal([]byte(liveBefore.Tier0Static), []byte(liveAfter.Tier0Static)) {
		t.Fatalf("跨渠道或注入 M3.5 后 Tier 0 静态前缀发生字节变化!\nbefore:\n%s\nafter:\n%s", liveBefore.Tier0Static, liveAfter.Tier0Static)
	}

	// 2. 同渠道 Tier 0 + Tier 1 静态前缀 100% 字节不变
	if !bytes.Equal([]byte(liveBefore.StaticPrefix), []byte(liveAfter.StaticPrefix)) {
		t.Fatalf("直播渠道注入 M3.5 后 Tier 0+1 静态前缀发生字节变化!\nbefore:\n%s\nafter:\n%s", liveBefore.StaticPrefix, liveAfter.StaticPrefix)
	}
	if !bytes.Equal([]byte(dmBefore.StaticPrefix), []byte(dmAfter.StaticPrefix)) {
		t.Fatalf("私信渠道注入 M3.5 后 Tier 0+1 静态前缀发生字节变化!\nbefore:\n%s\nafter:\n%s", dmBefore.StaticPrefix, dmAfter.StaticPrefix)
	}

	// 3. M3.5 动态摘要正确落在 Tier2Dynamic，且严守隐私与线程边界
	if !strings.Contains(liveAfter.Tier2Dynamic, "2026-12-22 傍晚") ||
		!strings.Contains(liveAfter.Tier2Dynamic, "今天新解锁了能力：联网资料搜索") {
		t.Fatalf("Tier2Dynamic 缺少时间节律或自身能力感知:\n%s", liveAfter.Tier2Dynamic)
	}
	if strings.Contains(liveAfter.Tier2Dynamic, "私信已经安静了约 24 小时") {
		t.Fatalf("直播间 Tier2Dynamic 绝不可泄露私信线程静默提示:\n%s", liveAfter.Tier2Dynamic)
	}
	if !strings.Contains(dmAfter.Tier2Dynamic, "私信已经安静了约 24 小时") {
		t.Fatalf("对应私信线程 Tier2Dynamic 应包含自身静默提示:\n%s", dmAfter.Tier2Dynamic)
	}
	if strings.Contains(liveAfter.Tier2Dynamic, "平台保护限制") || strings.Contains(dmAfter.Tier2Dynamic, "平台保护限制") {
		t.Fatalf("公开/普通私聊 Tier2Dynamic 绝不可泄露 Severity=3 风控告警")
	}
	if !strings.Contains(ownerDMAfter.Tier2Dynamic, "平台保护限制") {
		t.Fatalf("主人私聊 Tier2Dynamic 应可见 Severity=3 自身运维状态:\n%s", ownerDMAfter.Tier2Dynamic)
	}
	// 确认 SectionSelf 与 SectionTemporal 确属 Tier 2
	if corecontext.SectionTier(corecontext.SectionSelf) != corecontext.PromptTier2Dynamic ||
		corecontext.SectionTier(corecontext.SectionTemporal) != corecontext.PromptTier2Dynamic {
		t.Fatal("SectionSelf 与 SectionTemporal 必须归属 PromptTier2Dynamic")
	}
	_ = self.ErrNotFound
}
