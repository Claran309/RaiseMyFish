package contextproviders

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/adapters/inmem"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/selfperception"
)

// TestPromptTier2SelfSummaryCappedAndPrefixByteInvariant 验证 BL-04：
// self_provider.go 与 temporal.go 的 PromptTier2Dynamic 自身摘要合计封顶 2–3 行固定超短槽位，
// 防多事件与长文本叠加，且跨渠道 Tier 0、同渠道 Tier 0+1 静态前缀字节 100% 不变。
func TestPromptTier2SelfSummaryCappedAndPrefixByteInvariant(t *testing.T) {
	ctx := t.Context()
	loc, err := selfperception.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 22, 21, 15, 0, 0, loc).UTC()
	end := now.Add(-30 * time.Minute)

	backend := inmem.New()
	backend.DB.SetNow(func() time.Time { return now })
	shadow := backend.Shadow()

	// 注入大量长文本状态：离线间隔、长自述、多条已确认动作、承诺，叠加多条 M3.5 自身感知与静默提示。
	if _, err := backend.Self.RecordGap(ctx, self.PresenceInterval{
		Online: false, StartedAt: now.Add(-6 * time.Hour), LastSeenAt: end, EndedAt: &end,
		ReasonCode: "maintenance", ReasonText: "SYNTH_OWNER_INTERNAL_CAP_CHECK_" + strings.Repeat("长内部说明", 30),
		PublicText: strings.Repeat("长公开原因说明", 30), Source: "test", Confidence: 1, CreatedAt: end,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := backend.Self.OpenPresence(ctx, self.PresenceInterval{
		Online: true, StartedAt: end, LastSeenAt: now, ReasonCode: "online", Source: "test", Confidence: 1, CreatedAt: end,
	}); err != nil {
		t.Fatal(err)
	}
	if err := backend.Self.SaveNarrative(ctx, self.Narrative{
		ID: "nar-long", PeriodKind: "daily", Version: self.SharedNarrativeVersion,
		Text: "第一行自述\n第二行超长自述：" + strings.Repeat("经历片段", 40), CreatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := backend.Self.SaveCommitments(ctx, []self.Commitment{{
		ID: "cmt-1", ThreadID: "live:room:cap", RecipientID: "viewer-1", Text: "明天提醒喝水", Status: self.CommitmentOpen, CreatedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}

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
		Soul:         "你是一条温柔又灵动的小鱼。",
		Rules:        "事实高于人格。",
		Samples:      "嗯，我在。",
		Contexts: map[string]string{
			"live": "直播间口径：短句轻松。",
			"dm":   "私信口径：温柔自然。",
		},
	}

	deps := Deps{
		Temporal:       shadow,
		Lessons:        shadow,
		LessonIdentity: shadow,
		Persona:        pack,
		SelfID:         "fish-self",
		Self:           backend.Self,
		SelfPerception: svc,
		Memory:         backend.Memory,
		Now:            func() time.Time { return now },
	}
	providers := All(deps)
	compiler, err := corecontext.NewCompiler(providers, nil, 8000, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}

	buildReq := func(ch event.Channel, threadID, actorID string, priv bool) corecontext.Request {
		sc := scene.New(scene.Thread{ID: threadID, Kind: scene.KindRoom, Channel: ch, CreatedAt: now})
		sc.RecentActions = []scene.SelfAction{
			{ActionID: "a1", Text: strings.Repeat("已确认动作一", 15), Verified: true, At: now.Add(-3 * time.Minute)},
			{ActionID: "a2", Text: strings.Repeat("已确认动作二", 15), Verified: true, At: now.Add(-2 * time.Minute)},
			{ActionID: "a3", Text: strings.Repeat("已确认动作三", 15), Verified: true, At: now.Add(-time.Minute)},
		}
		return corecontext.Request{
			ThreadID:    threadID,
			Scene:       sc,
			Audience:    event.Audience{Channel: ch, ThreadID: threadID, ActorID: actorID, Private: priv},
			OwnerIDs:    []string{"owner-uid"},
			ToolSchemas: "tool:live_status\ntool:recall_experiences",
			Now:         now,
		}
	}

	compileTiered := func(req corecontext.Request) (corecontext.TieredPrompt, corecontext.SectionData, corecontext.SectionData) {
		t.Helper()
		snap, err := compiler.Compile(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		var selfSec, tempSec corecontext.SectionData
		sections := make([]corecontext.SectionData, 0, len(providers))
		for _, p := range providers {
			sec, err := p.Provide(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if sec.Section == "" {
				sec.Section = p.Section()
			}
			if sec.Section == corecontext.SectionSelf {
				selfSec = sec
			}
			if sec.Section == corecontext.SectionTemporal {
				tempSec = sec
			}
			sections = append(sections, sec)
		}
		tiered := corecontext.RenderTiered(snap, sections)
		if !strings.HasPrefix(snap.Rendered, tiered.StaticPrefix) {
			t.Fatalf("StaticPrefix 与 Compile 渲染前缀不一致")
		}
		return tiered, selfSec, tempSec
	}

	liveBefore, _, _ := compileTiered(buildReq(event.ChannelLive, "live:room:cap", "viewer-1", false))
	dmBefore, _, _ := compileTiered(buildReq(event.ChannelDM, "dm:fish:viewer-1", "viewer-1", true))

	// 批量写入 8 条多类型 M3.5 自身与环境事件（叠加测试防膨胀）
	batch := []event.Event{
		{ID: "cap-seg", DedupeKey: "cap-seg", Domain: event.Environment, Kind: event.KindEnvTimeSegmentChanged, Scope: event.ScopePublic, Channel: event.ChannelSystem, ThreadID: "environment:clock", Severity: 1, Delta: event.TimeSegmentEvening, OccurredAt: now.Add(-10 * time.Minute)},
		{ID: "cap-idle-live", DedupeKey: "cap-idle-live", Domain: event.Environment, Kind: event.KindEnvChannelIdleMilestone, Scope: event.ScopeSystem, Channel: event.ChannelLive, ThreadID: "live:room:cap", Severity: 1, Delta: 6, OccurredAt: now.Add(-9 * time.Minute)},
		{ID: "cap-restart", DedupeKey: "cap-restart", Domain: event.System, Kind: event.KindSystemRestartRecovered, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:self", Severity: 2, Delta: 900, OccurredAt: now.Add(-8 * time.Minute)},
		{ID: "cap-reconn", DedupeKey: "cap-reconn", Domain: event.System, Kind: event.KindSystemChannelReconnected, Scope: event.ScopeSystem, Channel: event.ChannelLive, ThreadID: "live:room:cap", Severity: 2, OccurredAt: now.Add(-7 * time.Minute)},
		{ID: "cap-route", DedupeKey: "cap-route", Domain: event.System, Kind: event.KindSystemRoutingRecovered, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:self", Severity: 2, OccurredAt: now.Add(-6 * time.Minute)},
		{ID: "cap-cap", DedupeKey: "cap-cap", Domain: event.System, Kind: event.KindSystemCapabilityChanged, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:self", Severity: 2, Tags: []string{"+tool:web_search", "+feature:watch", "+feature:vision", "+feature:audio"}, OccurredAt: now.Add(-5 * time.Minute)},
		{ID: "cap-prof", DedupeKey: "cap-prof", Domain: event.Account, Kind: event.KindAccountProfileChanged, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:bilibili:self", Severity: 2, Tags: []string{"face", "uname", "sign"}, OccurredAt: now.Add(-4 * time.Minute)},
		{ID: "cap-follow", DedupeKey: "cap-follow", Domain: event.Account, Kind: event.KindAccountFollowerDeltaSummary, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:bilibili:self", Severity: 2, Delta: 18, OccurredAt: now.Add(-3 * time.Minute)},
		{ID: "cap-risk", DedupeKey: "cap-risk", Domain: event.Account, Kind: event.KindAccountRiskControlTriggered, Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:bilibili:self", Severity: 3, OccurredAt: now.Add(-2 * time.Minute)},
	}
	for _, ev := range batch {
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

	liveAfter, liveSelf, liveTemp := compileTiered(buildReq(event.ChannelLive, "live:room:cap", "viewer-1", false))
	dmAfter, dmSelf, dmTemp := compileTiered(buildReq(event.ChannelDM, "dm:fish:viewer-1", "viewer-1", true))
	ownerAfter, ownerSelf, ownerTemp := compileTiered(buildReq(event.ChannelDM, "dm:fish:owner-uid", "owner-uid", true))

	// 1. 跨渠道 Tier 0 与同渠道 Tier 0+1 字节 100% 不变
	if !bytes.Equal([]byte(liveBefore.Tier0Static), []byte(dmBefore.Tier0Static)) ||
		!bytes.Equal([]byte(liveBefore.Tier0Static), []byte(liveAfter.Tier0Static)) ||
		!bytes.Equal([]byte(liveAfter.Tier0Static), []byte(dmAfter.Tier0Static)) {
		t.Fatalf("跨渠道 Tier 0 静态前缀发生字节变化")
	}
	if !bytes.Equal([]byte(liveBefore.StaticPrefix), []byte(liveAfter.StaticPrefix)) ||
		!bytes.Equal([]byte(dmBefore.StaticPrefix), []byte(dmAfter.StaticPrefix)) {
		t.Fatalf("同渠道 Tier 0+1 静态前缀发生字节变化")
	}

	// 2. self_provider.go 与 temporal.go 运行时自身摘要合计封顶 2–3 行固定超短槽位
	checkCapped := func(label string, selfSec, tempSec corecontext.SectionData) {
		t.Helper()
		selfLines := nonEmptyLines(selfSec.Text)
		tempRuntimeLines := runtimeTimeLines(tempSec.Text)
		total := len(selfLines) + len(tempRuntimeLines)
		if total < 2 || total > 3 {
			t.Fatalf("%s 自身摘要合计行数须封顶在 2–3 行，实际 total=%d (self=%d, temporal_runtime=%d)\nself:\n%s\ntemporal:\n%s",
				label, total, len(selfLines), len(tempRuntimeLines), selfSec.Text, tempSec.Text)
		}
		for _, line := range append(append([]string(nil), selfLines...), tempRuntimeLines...) {
			if runes := utf8.RuneCountInString(line); runes > 100 {
				t.Fatalf("%s 单行槽位超过超短上限 100 runes (got %d): %q", label, runes, line)
			}
		}
	}
	checkCapped("public_live", liveSelf, liveTemp)
	checkCapped("normal_dm", dmSelf, dmTemp)
	checkCapped("owner_dm", ownerSelf, ownerTemp)

	// 3. 隐私边界不退化：非主人不可见 Severity=3 与内部离线原因，主人私聊可见
	if strings.Contains(liveAfter.Tier2Dynamic, "SYNTH_OWNER_INTERNAL_CAP_CHECK_") || strings.Contains(liveAfter.Tier2Dynamic, "平台保护限制") {
		t.Fatalf("公开场景泄露内部原因或 Severity=3 风控告警:\n%s", liveAfter.Tier2Dynamic)
	}
	if !strings.Contains(ownerAfter.Tier2Dynamic, "平台保护限制") {
		t.Fatalf("主人私聊应保留 Severity=3 告警槽位:\n%s", ownerAfter.Tier2Dynamic)
	}
}

func nonEmptyLines(text string) []string {
	var out []string
	for _, raw := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func runtimeTimeLines(text string) []string {
	var out []string
	for _, raw := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "[ACTIVE_TRUTH") || strings.HasPrefix(trimmed, "[HISTORICAL_EPISODES") {
			continue
		}
		out = append(out, trimmed)
	}
	return out
}
