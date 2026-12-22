package app

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/account"
	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/contextproviders"
	"RaiseMyFish/internal/runtime/selfperception"
	"RaiseMyFish/internal/runtime/shadowcog"
	gatesilence "RaiseMyFish/internal/runtime/silence"
)

type m35EnvStore interface {
	self.StateSnapshotStore
	event.SelfQueue
	cognition.ExperienceService
	person.Store
}

func TestV4M35SelfPerceptionEndToEndInmem(t *testing.T) {
	ctx := t.Context()
	backend := inmem.New()
	shadow := backend.Shadow()
	sender := dryrun.New()
	var submitCount atomic.Int32

	demo, err := NewDemo(ctx, DemoOptions{
		SelfID:   "fish-self",
		SelfName: "魔鱼",
		OwnerIDs: []string{"owner-uid"},
		Backend:  backend,
		Sender:   sender,
		SilenceGate: &configv2.SilenceGate{
			Enabled:    true,
			ShadowMode: false, // 主动模式验证 M3.5 绝不绕过 stay_silent 主动发言
		},
		SelfPerception: &configv2.SelfPerception{
			Enabled:                   true,
			TimeZone:                  "Asia/Shanghai",
			HeartbeatSeconds:          60,
			RestartMinDowntimeSeconds: 300,
			ChannelDebounceSeconds:    30,
			ChannelSustainedSeconds:   60,
			RoutingWindowSeconds:      300,
			RoutingSustainedSeconds:   120,
		},
		Script: func(req reasoner.Request) (reasoner.Response, error) {
			if req.Purpose == "gate_fast" {
				return reasoner.Response{Text: `{"action":"SPEAK","proposition":"试图插话","utility_score":0.95}`}, nil
			}
			return reasoner.Response{Text: "主动回复"}, nil
		},
	})
	if err != nil {
		t.Fatalf("创建 Demo 应用失败: %v", err)
	}
	defer func() { _ = demo.Close(context.WithoutCancel(ctx)) }()
	demo.SilenceSubmit = func(context.Context, event.Delivery, gatesilence.Result) error {
		submitCount.Add(1)
		return nil
	}

	runV4M35AppEndToEnd(t, ctx, demo, backend.EventLog, shadow, func() int {
		return int(submitCount.Load()) + sender.Stats().Sent
	})
}

func TestV4M35SelfPerceptionEndToEndPG17(t *testing.T) {
	ctx, pgStore, shadow := shadowDB(t)
	cfg := configv2.Default()
	cfg.Persona.Dir = writeM3TestPersonaDir(t)
	cfg.Identity = configv2.Identity{SelfID: "fish-self", SelfName: "魔鱼", OwnerIDs: []string{"owner-uid"}}
	cfg.Web.Enabled = false
	cfg.Watch.Enabled = false
	cfg.LLM.Enabled = false
	cfg.Action.DryRun = true
	cfg.SilenceGate = configv2.SilenceGate{Enabled: true, ShadowMode: false}
	cfg.SelfPerception = configv2.SelfPerception{
		Enabled:                   true,
		TimeZone:                  "Asia/Shanghai",
		HeartbeatSeconds:          60,
		RestartMinDowntimeSeconds: 300,
		ChannelDebounceSeconds:    30,
		ChannelSustainedSeconds:   60,
		RoutingWindowSeconds:      300,
		RoutingSustainedSeconds:   120,
	}

	a, err := newWithStores(ctx, cfg, Stores{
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

	var submitCount atomic.Int32
	a.SilenceSubmit = func(context.Context, event.Delivery, gatesilence.Result) error {
		submitCount.Add(1)
		return nil
	}

	runV4M35AppEndToEnd(t, ctx, a, pgStore.Events, shadow, func() int {
		sent := 0
		if stats, ok := a.DryRunStats(); ok {
			sent = stats.Sent
		}
		return int(submitCount.Load()) + sent
	})
}

type m35Source struct {
	face, sign string
	code       int
}

func (s *m35Source) ReloadChanged() bool { return false }
func (s *m35Source) Read(_ context.Context, k account.Part) (account.Observation, error) {
	v := account.Observation{Code: s.code}
	switch k {
	case account.Nav:
		v.Face = s.face
		v.Uname = "name"
	case account.Member:
		v.Sign = s.sign
		v.Uname = "name"
	}
	return v, nil
}

// 用相同仓储、全新的生产者模拟进程重启，避免依赖内存中的历史值。
func exerciseAccountRestart(t *testing.T, ctx context.Context, events event.Log, store m35EnvStore, now time.Time) {
	t.Helper()
	at := now.Add(-3 * time.Minute)
	src := &m35Source{face: "a", sign: "b"}
	restart := func() *selfperception.SelfPoller {
		svc, err := selfperception.NewService(selfperception.Deps{Events: events, Queue: store, Snapshots: store, Experiences: store, Options: selfperception.Options{Now: func() time.Time { return at }}})
		shadowCheck(t, err)
		return svc.NewSelfPoller(src, "8", "", nil)
	}
	for range 2 {
		p := restart()
		shadowCheck(t, p.Tick(ctx))
		at = at.Add(30 * time.Second)
		shadowCheck(t, p.Tick(ctx))
		at = at.Add(time.Second)
		src.face = "c"
		src.sign = "d"
	}
	src.code = -352
	shadowCheck(t, restart().Tick(ctx))
}

func runV4M35AppEndToEnd(t *testing.T, ctx context.Context, a *App, events event.Log, store m35EnvStore, totalSpoken func() int) {
	t.Helper()
	if a.SelfPerception == nil {
		t.Fatal("App.SelfPerception 未装配")
	}

	// 预置 12 分钟前的心跳快照与旧能力清单快照，以在 App.Run 启动时触发 restart_recovered(>=300s) + capability_changed
	now := time.Now().UTC()
	prevHB := now.Add(-12 * time.Minute)
	if _, err := store.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   selfperception.SnapshotKeyHeartbeat,
		Domain:        event.System,
		Scope:         event.ScopeSystem,
		OwnerPersonID: person.OwnerID,
		Channel:       event.ChannelSystem,
		StateJSON:     []byte(`{"heartbeat_at":"` + prevHB.Format(time.RFC3339) + `","status":"online"}`),
		ObservedAt:    prevHB,
		UpdatedAt:     prevHB,
	}); err != nil {
		t.Fatalf("预置历史心跳快照失败: %v", err)
	}
	if _, err := store.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   selfperception.SnapshotKeyCapabilityManifest,
		Domain:        event.System,
		Scope:         event.ScopeSystem,
		OwnerPersonID: person.OwnerID,
		Channel:       event.ChannelSystem,
		StateJSON:     []byte(`{"tools":["tool:memory_search"],"channels":[],"features":[]}`),
		ObservedAt:    prevHB,
		UpdatedAt:     prevHB,
	}); err != nil {
		t.Fatalf("预置历史能力清单快照失败: %v", err)
	}

	// 绑定一个已验证主人身份，便于验证 Severity=3 告警的 RLS 隔离
	ownerAcc := person.Account{Channel: event.ChannelDM, ExternalUserID: "owner-uid"}
	ownerIdent, err := store.ResolveOrCreate(ctx, ownerAcc)
	shadowCheck(t, err)
	_, err = store.Bind(ctx, person.Change{
		Account: ownerAcc, Version: ownerIdent.Version, Operator: person.OwnerID, Reason: "m35_e2e_owner", At: now,
	}, person.OwnerID, true)
	shadowCheck(t, err)

	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- a.Run(runCtx, 50*time.Millisecond) }()
	select {
	case <-a.Started():
	case err := <-runErr:
		t.Fatalf("App.Run 提前退出: %v", err)
	case <-time.After(8 * time.Second):
		t.Fatal("等待 App.Started 超时")
	}

	exerciseAccountRestart(t, runCtx, events, store, now)
	ownerAud := person.Audience{
		Account: ownerAcc, PersonID: person.OwnerID, ThreadID: "dm:fish:owner-uid",
		IsPrivate: true, AllowPrivateChannel: true,
	}

	// 等待 SelfExperienceIngestor 将全部 5 条高价值事件（4 条 public + 1 条 scope=system 告警）落入 cog_experience
	waitFor(t, 8*time.Second, func() bool {
		exps, err := store.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: ownerAud, Limit: 20})
		return err == nil && len(exps) >= 5
	})

	// 1. 验证高价值事件已幂等写入 cog_experience，且时间段事件未污染 cog_experience
	pubExps, err := store.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 50})
	shadowCheck(t, err)
	sawRestart, sawCap, sawProfile, sawSign := false, false, false, false
	for _, exp := range pubExps {
		if strings.Contains(exp.Body, "现在到了") || strings.Contains(exp.Body, "新的一天") || strings.Contains(exp.Body, "安静了") {
			t.Fatalf("Write Filter 失效：节律事件写入了 cog_experience: %+v", exp)
		}
		if strings.Contains(exp.Body, "平台保护限制") || strings.Contains(exp.Body, "SESSDATA") {
			t.Fatalf("公开查询泄露了 Severity=3 系统告警或凭据: %+v", exp)
		}
		if strings.Contains(exp.Body, "恢复在线") {
			sawRestart = true
		}
		if strings.Contains(exp.Body, "能力") {
			sawCap = true
		}
		if strings.Contains(exp.Body, "签名") {
			sawSign = true
		}
		if strings.Contains(exp.Body, "头像") {
			sawProfile = true
		}
	}
	if !sawRestart || !sawCap || !sawProfile || !sawSign {
		t.Fatalf("公开高价值自身经历不完整: restart=%v cap=%v profile=%v sign=%v exps=%+v", sawRestart, sawCap, sawProfile, sawSign, pubExps)
	}

	// 2. 已验证主人可查询到 Severity=3 的 scope='system' 告警经历
	ownerExps, err := store.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: ownerAud, Limit: 50})
	shadowCheck(t, err)
	sawRisk := false
	for _, exp := range ownerExps {
		if strings.Contains(exp.Body, "平台保护限制") {
			sawRisk = true
		}
	}
	if !sawRisk {
		t.Fatalf("已验证主人应可查询 Severity=3 自身运维告警经历: %+v", ownerExps)
	}

	// 3. 验证全链路零绕过 stay_silent 主动发言
	if spoken := totalSpoken(); spoken != 0 {
		t.Fatalf("M3.5 事件全链路默认 Context-Only，绝不可主动发言，实际发言次数=%d", spoken)
	}

	// 4. 验证运行时上下文注入仅落在 Tier2Dynamic，跨渠道 Tier 0 字节 100% 不变
	temporalSrc, _ := a.Stores.Experiences.(contextproviders.TemporalSource)
	providers := contextproviders.All(contextproviders.Deps{
		Temporal:       temporalSrc,
		Persona:        a.Persona,
		SelfID:         a.Config.Identity.SelfID,
		Self:           a.Stores.Self,
		SelfPerception: a.SelfPerception,
		Memory:         a.Stores.Memory,
		Now:            a.Now,
	})
	compiler, err := corecontext.NewCompiler(providers, nil, 8000, a.Now)
	shadowCheck(t, err)

	compile := func(ch event.Channel, threadID string, priv bool) corecontext.TieredPrompt {
		sc := scene.New(scene.Thread{ID: threadID, Kind: scene.KindRoom, Channel: ch, CreatedAt: now})
		req := corecontext.Request{
			ThreadID:    threadID,
			Scene:       sc,
			Audience:    event.Audience{Channel: ch, ThreadID: threadID, ActorID: "viewer-1", Private: priv},
			ToolSchemas: "tool:live_status",
			Now:         now,
		}
		snap, err := compiler.Compile(ctx, req)
		shadowCheck(t, err)
		sections := make([]corecontext.SectionData, 0, len(providers))
		for _, prov := range providers {
			sec, err := prov.Provide(ctx, req)
			shadowCheck(t, err)
			if sec.Section == "" {
				sec.Section = prov.Section()
			}
			sections = append(sections, sec)
		}
		tiered := corecontext.RenderTiered(snap, sections)
		if !strings.HasPrefix(snap.Rendered, tiered.StaticPrefix) {
			t.Fatalf("Compiler.Compile 渲染前缀与 RenderTiered.StaticPrefix 不一致")
		}
		return tiered
	}
	liveP := compile(event.ChannelLive, "live:room:77", false)
	dmP := compile(event.ChannelDM, "dm:fish:viewer-1", true)
	if !bytes.Equal([]byte(liveP.Tier0Static), []byte(dmP.Tier0Static)) {
		t.Fatal("跨渠道 Tier 0 静态前缀必须逐字节一致")
	}
	if !strings.Contains(liveP.Tier2Dynamic, "当前时间节律") || !strings.Contains(liveP.Tier2Dynamic, "近期自身感知") {
		t.Fatalf("Tier2Dynamic 应包含时间节律与 24h 自身感知摘要:\n%s", liveP.Tier2Dynamic)
	}

	cancel()
	if err := <-runErr; err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("App.Run 退出报错: %v", err)
	}
}

// TestV4M35ShadowMemoryAndSelfPerceptionCoexistPG17 (P1-01 回归):
// 同时开启 shadow_memory 与 self_perception，在两种消费顺序下验证：
// 1. 例行时段/跨日/静默/短重启事件绝不绕过 Write Filter 写入 cog_experience；
// 2. 高价值自身事件与既有 shadowcog 无冲突，各自精准沉淀；
// 3. shadowcog 的 safe_seq 正常推进至 fast_seq，Gaps 为 0，绝不卡死安全水位。
func TestV4M35ShadowMemoryAndSelfPerceptionCoexistPG17(t *testing.T) {
	ctx, pgStore, shadow := shadowDB(t)
	now := time.Now().UTC()

	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      pgStore.Events,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: func() time.Time { return now }, TimeZone: "Asia/Shanghai"},
	})
	shadowCheck(t, err)

	consumer := shadowcog.New(shadow, configv2.ShadowMemory{
		Enabled:           true,
		WorkerConcurrency: 1,
		BatchSize:         50,
		QueryTimeoutMS:    3000,
		TxTimeoutMS:       3000,
	}, nil, nil)

	drainSelf := func() {
		t.Helper()
		for {
			_, err := svc.Ingestor.Step(ctx)
			if errors.Is(err, event.ErrNotFound) {
				return
			}
			shadowCheck(t, err)
		}
	}
	stepShadowTwice := func() {
		t.Helper()
		// 两次 Step：首次推进 fast_seq 并立栅栏，二次确认 xmin >= fence 并推进 safe_seq
		shadowCheck(t, consumer.Step(ctx))
		shadowCheck(t, consumer.Step(ctx))
	}

	// 批次 A：先跑 shadowcog.Step，再跑 SelfExperienceIngestor
	_, err = pgStore.Events.Append(ctx, event.Event{
		ID: "coexist-conv-1", DedupeKey: "coexist-conv-1", Domain: event.Conversation, Kind: event.KindMessage,
		Scope: event.ScopePublic, Channel: event.ChannelLive, ThreadID: "live:room:coexist",
		ActorID: "viewer-coexist", ActorName: "观众", Text: "晚上好呀", OccurredAt: now, ReceivedAt: now,
	})
	shadowCheck(t, err)
	for _, ev := range []event.Event{
		{
			ID: "coexist-env-seg", DedupeKey: "coexist-env-seg", Domain: event.Environment, Kind: event.KindEnvTimeSegmentChanged,
			Scope: event.ScopePublic, Channel: event.ChannelSystem, ThreadID: "environment:clock",
			Severity: 1, Delta: event.TimeSegmentNoon, OccurredAt: now,
		},
		{
			ID: "coexist-env-day", DedupeKey: "coexist-env-day", Domain: event.Environment, Kind: event.KindEnvNewDayStarted,
			Scope: event.ScopePublic, Channel: event.ChannelSystem, ThreadID: "environment:clock",
			Severity: 1, OccurredAt: now,
		},
		{
			ID: "coexist-short-restart", DedupeKey: "coexist-short-restart", Domain: event.System, Kind: event.KindSystemRestartRecovered,
			Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:self",
			Severity: 1, Delta: 60, OccurredAt: now,
		},
		{
			ID: "coexist-cap-1", DedupeKey: "coexist-cap-1", Domain: event.System, Kind: event.KindSystemCapabilityChanged,
			Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:self",
			Severity: 2, Tags: []string{"+tool:web_search"}, OccurredAt: now,
		},
	} {
		_, err = pgStore.Events.AppendQueued(ctx, person.OwnerID, ev)
		shadowCheck(t, err)
	}

	stepShadowTwice()
	drainSelf()

	// 批次 B：反序——先跑 SelfExperienceIngestor，再跑 shadowcog.Step
	_, err = pgStore.Events.Append(ctx, event.Event{
		ID: "coexist-conv-2", DedupeKey: "coexist-conv-2", Domain: event.Conversation, Kind: event.KindMessage,
		Scope: event.ScopePublic, Channel: event.ChannelLive, ThreadID: "live:room:coexist",
		ActorID: "viewer-coexist", ActorName: "观众", Text: "第二条弹幕", OccurredAt: now.Add(time.Second), ReceivedAt: now.Add(time.Second),
	})
	shadowCheck(t, err)
	for _, ev := range []event.Event{
		{
			ID: "coexist-idle-1", DedupeKey: "coexist-idle-1", Domain: event.Environment, Kind: event.KindEnvChannelIdleMilestone,
			Scope: event.ScopeSystem, Channel: event.ChannelLive, ThreadID: "live:room:coexist",
			Severity: 1, Delta: 6, OccurredAt: now.Add(time.Second),
		},
		{
			ID: "coexist-long-restart", DedupeKey: "coexist-long-restart", Domain: event.System, Kind: event.KindSystemRestartRecovered,
			Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:self",
			Severity: 2, Delta: 600, OccurredAt: now.Add(time.Second),
		},
	} {
		_, err = pgStore.Events.AppendQueued(ctx, person.OwnerID, ev)
		shadowCheck(t, err)
	}

	drainSelf()
	stepShadowTwice()

	// 断言 1：cog_experience 中仅包含 2 条对话 + 2 条高价值自身事件，绝不包含任何例行节律/短重启事件
	exps, err := shadow.QueryExperiences(ctx, cognition.ExperienceQuery{Audience: person.Audience{}, Limit: 50})
	shadowCheck(t, err)
	if len(exps) != 4 {
		t.Fatalf("P1-01 违约：共存模式下 cog_experience 应精确为 4 条（2 对话 + 2 高价值自身事件），实际 %d: %+v", len(exps), exps)
	}
	for _, exp := range exps {
		if strings.Contains(exp.Body, "现在到了") || strings.Contains(exp.Body, "新的一天") ||
			strings.Contains(exp.Body, "安静了") || strings.Contains(exp.Body, "短暂重启") {
			t.Fatalf("P1-01 违约：例行/短重启事件绕过 Write Filter 进入了 cog_experience: %+v", exp)
		}
	}

	// 断言 2：安全水位推进至 fast_seq 且 Gaps == 0，未因例行事件未落 cog_experience 而卡死
	wm, err := shadow.Watermark(ctx)
	shadowCheck(t, err)
	if wm.FastSeq == 0 || wm.SafeSeq != wm.FastSeq {
		t.Fatalf("P1-01 违约：安全水位未推进至 fast_seq: %+v", wm)
	}
	gaps, err := shadow.Gaps(ctx)
	shadowCheck(t, err)
	if len(gaps) != 0 {
		t.Fatalf("P1-01 违约：非对话域事件不应产生假缺口 Gaps: %+v", gaps)
	}
}
