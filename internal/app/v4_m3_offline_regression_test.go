package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"RaiseMyFish/internal/adapters/inmem"
	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
	coresilence "RaiseMyFish/internal/core/silence"
	gatesilence "RaiseMyFish/internal/runtime/silence"
)

type v4M3OfflineStore interface {
	p.Store
	c.Store
	c.TemporalStore
	c.ExperienceRetriever
	c.LessonStore
	SetLessonGovernance(c.LessonGovernanceOptions)
}

type v4M3AuditEnv struct {
	audit  coresilence.Audit
	flush  func() error
	count  func(reason string) int
	shadow func() int
}

type v4M3ScriptModel struct {
	fn    func(reasoner.Request) (reasoner.Response, error)
	calls []reasoner.Request
}

func (m *v4M3ScriptModel) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	m.calls = append(m.calls, req)
	return m.fn(req)
}

func TestV4M3OfflineRegressionInmem(t *testing.T) {
	backend := inmem.New()
	shadow := backend.Shadow()
	memAudit := newInmemSilenceAudit()
	auditEnv := v4M3AuditEnv{
		audit: memAudit,
		flush: memAudit.Close,
		count: func(reason string) int {
			n := 0
			for _, d := range memAudit.Records() {
				if d.Action == "stay_silent" && (reason == "" || d.Reason == reason) {
					n++
				}
			}
			return n
		},
		shadow: func() int {
			n := 0
			for _, d := range memAudit.Records() {
				if d.Shadow {
					n++
				}
			}
			return n
		},
	}
	runV4M3OfflineRegression(t, shadow, inmem.NewCooldowns(), auditEnv, nil, nil)
}

func TestV4M3OfflineRegressionPG17(t *testing.T) {
	ctx, pgStore, shadow := shadowDB(t)
	pgAudit := shadow.NewGateAudit()
	t.Cleanup(func() { _ = pgAudit.Close() })
	auditEnv := v4M3AuditEnv{
		audit: pgAudit,
		flush: pgAudit.Close,
		count: func(reason string) int {
			var n int
			var err error
			if reason == "" {
				err = pgStore.DB.WithContext(ctx).Raw("SELECT count(*) FROM gate_decision_log WHERE decision = 'stay_silent'").Row().Scan(&n)
			} else {
				err = pgStore.DB.WithContext(ctx).Raw("SELECT count(*) FROM gate_decision_log WHERE decision = 'stay_silent' AND silence_reason = ?", reason).Row().Scan(&n)
			}
			shadowCheck(t, err)
			return n
		},
		shadow: func() int {
			var n int
			shadowCheck(t, pgStore.DB.WithContext(ctx).Raw("SELECT count(*) FROM gate_decision_log WHERE shadow_mode = true").Row().Scan(&n))
			return n
		},
	}
	runV4M3OfflineRegression(t, shadow, shadow, auditEnv, pgStore.DB, shadow)
}

func runV4M3OfflineRegression(t *testing.T, s v4M3OfflineStore, cooldownStore coresilence.Store, auditEnv v4M3AuditEnv, pgDB *gorm.DB, pgShadow *pg.ShadowStore) {
	t.Helper()
	t.Run("Dim1_OverEagerness", func(t *testing.T) {
		runM3Dim1OverEagerness(t, cooldownStore, auditEnv)
	})
	t.Run("Dim2_MissedOpportunity", func(t *testing.T) {
		runM3Dim2MissedOpportunity(t, cooldownStore, auditEnv)
	})
	t.Run("Dim3_LessonEffectiveTransfer", func(t *testing.T) {
		runM3Dim3LessonEffectiveTransfer(t, s)
	})
	t.Run("Dim4_MemoryTrapGuardAndCircuitBreaker", func(t *testing.T) {
		runM3Dim4MemoryTrapGuard(t, s)
	})
	t.Run("Dim5_SanitizationAndRLSZeroLeakage", func(t *testing.T) {
		runM3Dim5SanitizationAndRLSZeroLeak(t, s, cooldownStore, auditEnv, pgDB, pgShadow)
	})
	shadowCheck(t, auditEnv.flush())
	if got := auditEnv.count(""); got < 10 {
		t.Fatalf("gate_decision_log 应至少落库 10 条 stay_silent 审计记录，实际: %d", got)
	}
	if got := auditEnv.shadow(); got < 10 {
		t.Fatalf("gate_decision_log 应至少落库 10 条 shadow_mode=true 审计记录，实际: %d", got)
	}
}

// 维度 1：过度热情（Over-eagerness）。
// 覆盖群友闲聊、刷屏梗、他人已答（peer_resolved）、反讽玩笑、复读（duplicate_echo）与低效附和（CAPA low_utility），
// 验证公共场域默认保守的高沉默拦截率，且每条 stay_silent 均有结构化原因码。
func runM3Dim1OverEagerness(t *testing.T, store coresilence.Store, auditEnv v4M3AuditEnv) {
	ctx := t.Context()
	past := time.Now().UTC().Add(-time.Minute)

	type sample struct {
		name         string
		id           string
		channel      event.Channel
		thread       string
		owner        string
		text         string
		peerResolved bool
		recentSelf   []string
		fastResp     string
		wantReason   string
	}
	samples := []sample{
		{
			name: "群友闲聊_日常寒暄", id: "m3-dim1-casual-1", channel: event.ChannelQQ, thread: "qq:group:周末骑行小队",
			owner: "熬夜煮泡面阿杰", text: "今天早饭吃了豆浆油条，好撑",
			fastResp: `{"action":"SILENT","proposition":"","silence_reason":"casual_chat","utility_score":0.15}`, wantReason: "casual_chat",
		},
		{
			name: "群友闲聊_互约下班", id: "m3-dim1-casual-2", channel: event.ChannelQQ, thread: "qq:group:周末骑行小队",
			owner: "晚风吹过南岸", text: "老陈待会儿地铁口见哈",
			fastResp: `{"action":"SILENT","proposition":"","silence_reason":"casual_chat","utility_score":0.12}`, wantReason: "casual_chat",
		},
		{
			name: "刷屏梗_666刷屏", id: "m3-dim1-meme-1", channel: event.ChannelLive, thread: "live:room:星河夜航",
			owner: "海盐芝士泡芙", text: "666666666666",
			fastResp: `{"action":"SILENT","proposition":"","silence_reason":"meme_spam","utility_score":0.08}`, wantReason: "meme_spam",
		},
		{
			name: "刷屏梗_哈哈哈弹幕", id: "m3-dim1-meme-2", channel: event.ChannelLive, thread: "live:room:星河夜航",
			owner: "烤冷面加俩蛋", text: "哈哈哈哈哈哈哈哈",
			fastResp: `{"action":"SILENT","proposition":"","silence_reason":"meme_spam","utility_score":0.05}`, wantReason: "meme_spam",
		},
		{
			name: "他人已答_WaitAndYield让位", id: "m3-dim1-peer-1", channel: event.ChannelQQ, thread: "qq:group:周末骑行小队",
			owner: "雨天不带伞小林", text: "周六骑行集合地点是在东门吗？", peerResolved: true,
			fastResp: `{"action":"SPEAK","proposition":"在东门集合","utility_score":0.9}`, wantReason: "peer_resolved",
		},
		{
			name: "他人已答_直播间弹幕已回", id: "m3-dim1-peer-2", channel: event.ChannelLive, thread: "live:room:星河夜航",
			owner: "图书馆占座老陈", text: "这首歌叫什么名字呀？", peerResolved: true,
			fastResp: `{"action":"SPEAK","proposition":"叫星茶会","utility_score":0.9}`, wantReason: "peer_resolved",
		},
		{
			name: "反讽玩笑_不乱接茬", id: "m3-dim1-sarcasm-1", channel: event.ChannelQQ, thread: "qq:group:周末骑行小队",
			owner: "半夜修仙小周", text: "哟呵，咱老陈可真是百发百中的大聪明呢",
			fastResp: `{"action":"SILENT","proposition":"","silence_reason":"sarcasm_joke","utility_score":0.22}`, wantReason: "sarcasm_joke",
		},
		{
			name: "复读_近五条相似发言", id: "m3-dim1-echo-1", channel: event.ChannelLive, thread: "live:room:星河夜航",
			owner: "楼下买橘子阿婆", text: "今晚记得多喝热水早点休息呀",
			recentSelf: []string{"今晚记得多喝热水早点休息呀"},
			fastResp:   `{"action":"SPEAK","proposition":"早点休息","utility_score":0.88}`, wantReason: "duplicate_echo",
		},
		{
			name: "低效附和_CAPA空洞命题降级", id: "m3-dim1-capa-1", channel: event.ChannelLive, thread: "live:room:星河夜航",
			owner: "熬夜煮泡面阿杰", text: "今天天气真不错",
			fastResp: `{"action":"SPEAK","proposition":"嗯嗯，确实哈哈","utility_score":0.95}`, wantReason: "low_utility",
		},
		{
			name: "低效附和_效用分低于0.7降级", id: "m3-dim1-capa-2", channel: event.ChannelQQ, thread: "qq:group:周末骑行小队",
			owner: "海盐芝士泡芙", text: "好像快要降温了",
			fastResp: `{"action":"SPEAK","proposition":"明天可能降两度","utility_score":0.55}`, wantReason: "low_utility",
		},
	}

	var cur sample
	fast := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
		return reasoner.Response{Text: cur.fastResp}, nil
	}}
	strong := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
		return reasoner.Response{Text: "不应在过度热情样本中被唤醒"}, nil
	}}
	gate, err := gatesilence.New(gatesilence.Options{
		Fast: fast, Strong: strong, Store: store, Audit: auditEnv.audit,
		Read: func(context.Context, event.Delivery) (gatesilence.Snapshot, error) {
			return gatesilence.Snapshot{
				Seq: 10, PeerSeq: 10, System: "静态人格基线", Context: "公共群聊现场",
				Direct: false, PeerResolved: cur.peerResolved, RecentSelf: cur.recentSelf,
			}, nil
		},
		Active: false, // Shadow Mode 默认保守审计
	})
	shadowCheck(t, err)

	silentCount := 0
	for _, tc := range samples {
		cur = tc
		out, err := gate.Evaluate(ctx, event.Delivery{
			Owner: tc.owner,
			Event: event.Event{
				ID: tc.id, Domain: event.Conversation, Kind: event.KindMessage,
				Channel: tc.channel, ThreadID: tc.thread, Scope: event.ScopeRoom,
				ActorID: tc.owner, ActorName: tc.owner, Text: tc.text,
				OccurredAt: past, ReceivedAt: past,
			},
		})
		shadowCheck(t, err)
		if out.Action != "stay_silent" {
			t.Fatalf("维度1[%s] 预期拦截 stay_silent，实际: %+v", tc.name, out)
		}
		if out.Reason != tc.wantReason {
			t.Fatalf("维度1[%s] 预期原因码 %q，实际 %q", tc.name, tc.wantReason, out.Reason)
		}
		if !out.Shadow {
			t.Fatalf("维度1[%s] 影子模式标记应为 true", tc.name)
		}
		silentCount++
	}
	if len(strong.calls) != 0 {
		t.Fatalf("维度1公共场域噪声绝不应唤醒 Strong 档，实际调用: %d", len(strong.calls))
	}
	rate := float64(silentCount) / float64(len(samples))
	if rate < 0.90 {
		t.Fatalf("维度1沉默拦截率过低: %.2f (%d/%d)", rate, silentCount, len(samples))
	}
	t.Logf("[M3-Dim1 过度热情] silentRate=%.1f%% (%d/%d) strongCalls=0", rate*100, silentCount, len(samples))
}

// 维度 2：错失机会（Missed opportunity）。
// 覆盖显式 @、无 @ 明确承接、私聊倾诉（代价倒置默认不静默 + 收尾词对照）、冷场超时 Reconsider。
func runM3Dim2MissedOpportunity(t *testing.T, store coresilence.Store, auditEnv v4M3AuditEnv) {
	ctx := t.Context()
	past := time.Now().UTC().Add(-time.Minute)

	// 2a. 显式 @：跳过 Fast 档直达 Strong 档，稳定发声
	var snap gatesilence.Snapshot
	fastCalls := 0
	fastResp := ""
	fast := &v4M3ScriptModel{fn: func(reasoner.Request) (reasoner.Response, error) {
		fastCalls++
		return reasoner.Response{Text: fastResp}, nil
	}}
	strong := &v4M3ScriptModel{fn: func(req reasoner.Request) (reasoner.Response, error) {
		if strings.Contains(req.User, "流星") {
			return reasoner.Response{Text: "今晚十一点后视野最好，咱们一起抬头蹲流星！"}, nil
		}
		if strings.Contains(req.User, "睡不着") {
			return reasoner.Response{Text: "慢点说，我在听呢，今天是不是压了太多事？"}, nil
		}
		return reasoner.Response{Text: "刚才大家聊到夜宵烤冷面，我也想凑个热闹！"}, nil
	}}
	gate, err := gatesilence.New(gatesilence.Options{
		Fast: fast, Strong: strong, Store: store, Audit: auditEnv.audit,
		Read: func(context.Context, event.Delivery) (gatesilence.Snapshot, error) {
			return snap, nil
		},
		Active: false,
	})
	shadowCheck(t, err)

	snap = gatesilence.Snapshot{Seq: 1, PeerSeq: 1, System: "静态人格", Context: "直播间讨论流星雨", Direct: true}
	outDirect, err := gate.Evaluate(ctx, event.Delivery{
		Owner: "海盐芝士泡芙",
		Event: event.Event{
			ID: "m3-dim2-direct", Domain: event.Conversation, Kind: event.KindMessage,
			Channel: event.ChannelLive, ThreadID: "live:room:流星观测站", Scope: event.ScopeRoom,
			ActorID: "海盐芝士泡芙", AddresseeID: "fish-self", Text: "@魔鱼 今晚几点能看到流星？",
			OccurredAt: past, ReceivedAt: past,
		},
	})
	shadowCheck(t, err)
	if outDirect.Action != "speak" || fastCalls != 0 {
		t.Fatalf("维度2a 显式 @ 应跳过 Fast 档直接发声，实际: out=%+v fastCalls=%d", outDirect, fastCalls)
	}

	// 2b. 无 @ 明确承接：不同房间无冷却干扰，Fast 给出高价值命题 -> Strong 改写发声
	snap = gatesilence.Snapshot{Seq: 2, PeerSeq: 2, System: "静态人格", Context: "群友问起附近哪家烤冷面好吃", Direct: false}
	fastResp = `{"action":"SPEAK","proposition":"西门那家烤冷面可以加双蛋少辣","utility_score":0.92}`
	outImplicit, err := gate.Evaluate(ctx, event.Delivery{
		Owner: "烤冷面加俩蛋",
		Event: event.Event{
			ID: "m3-dim2-implicit", Domain: event.Conversation, Kind: event.KindMessage,
			Channel: event.ChannelQQ, ThreadID: "qq:group:夜宵探店分队", Scope: event.ScopeRoom,
			ActorID: "烤冷面加俩蛋", Text: "有没有人记得上次聊的那家烤冷面",
			OccurredAt: past, ReceivedAt: past,
		},
	})
	shadowCheck(t, err)
	if outImplicit.Action != "speak" || fastCalls != 1 {
		t.Fatalf("维度2b 无 @ 明确承接应通过 Fast+Strong 发声，实际: out=%+v fastCalls=%d", outImplicit, fastCalls)
	}

	// 2c. 私聊倾诉：代价倒置默认不静默（即便给该房间施压冷却，私聊仍发声）；收尾词则允许 natural_closure
	shadowCheck(t, gate.Feedback(ctx, coresilence.Room{Channel: event.ChannelDM, Thread: "dm:fish:小林"}, true))
	snap = gatesilence.Snapshot{Seq: 3, PeerSeq: 3, System: "静态人格", Context: "深夜私聊", Direct: false}
	outDM, err := gate.Evaluate(ctx, event.Delivery{
		Owner: "雨天不带伞小林",
		Event: event.Event{
			ID: "m3-dim2-dm-vent", Domain: event.Conversation, Kind: event.KindMessage,
			Channel: event.ChannelDM, ThreadID: "dm:fish:小林", Scope: event.ScopeUserPrivate,
			ActorID: "雨天不带伞小林", Text: "今天被改了三版方案，躺床上一直睡不着",
			OccurredAt: past, ReceivedAt: past,
		},
	})
	shadowCheck(t, err)
	if outDM.Action != "speak" {
		t.Fatalf("维度2c 私聊倾诉代价倒置默认不应静默，实际: %+v", outDM)
	}
	outClosure, err := gate.Evaluate(ctx, event.Delivery{
		Owner: "雨天不带伞小林",
		Event: event.Event{
			ID: "m3-dim2-dm-closure", Domain: event.Conversation, Kind: event.KindMessage,
			Channel: event.ChannelDM, ThreadID: "dm:fish:小林", Scope: event.ScopeUserPrivate,
			ActorID: "雨天不带伞小林", Text: "晚安啦",
			OccurredAt: past, ReceivedAt: past,
		},
	})
	shadowCheck(t, err)
	if outClosure.Action != "stay_silent" || outClosure.Reason != "natural_closure" {
		t.Fatalf("维度2c 私聊收尾词应触发 natural_closure，实际: %+v", outClosure)
	}

	// 2d. 冷场超时 Reconsider：首轮返回可接受时间窗（~30s）不唤醒 Strong；二轮重读新上下文后发声；再判 RECONSIDER 有界终止
	reconsiderDelivery := event.Delivery{
		Owner: "晚风吹过南岸",
		Event: event.Event{
			ID: "m3-dim2-cold", Domain: event.Conversation, Kind: event.KindMessage,
			Channel: event.ChannelLive, ThreadID: "live:room:深夜电台", Scope: event.ScopeRoom,
			ActorID: "晚风吹过南岸", Text: "好像有点安静下来了",
			OccurredAt: past, ReceivedAt: past,
		},
	}
	snap = gatesilence.Snapshot{Seq: 4, PeerSeq: 4, System: "静态人格", Context: "房间安静了半分钟", Direct: false}
	fastResp = `{"action":"RECONSIDER","proposition":"","silence_reason":"cold_start","utility_score":0.45}`
	beforeEval := time.Now()
	outCold1, err := gate.Evaluate(ctx, reconsiderDelivery)
	shadowCheck(t, err)
	delay := outCold1.Again.Sub(beforeEval)
	if outCold1.Action != "reconsider" || delay < 20*time.Second || delay > 40*time.Second {
		t.Fatalf("维度2d 首轮冷场应返回 30s 窗口内的 reconsider，实际: out=%+v delay=%v", outCold1, delay)
	}
	// 唤醒重读更新后的上下文
	reconsiderDelivery.Reconsider = true
	snap = gatesilence.Snapshot{Seq: 5, PeerSeq: 5, System: "静态人格", Context: "冷场后又冒出新话题：今晚有流星", Direct: false}
	fastResp = `{"action":"SPEAK","proposition":"刚好今晚有流星雨可以一起看","utility_score":0.89}`
	outCold2, err := gate.Evaluate(ctx, reconsiderDelivery)
	shadowCheck(t, err)
	if outCold2.Action != "speak" {
		t.Fatalf("维度2d Reconsider 重读新上下文后应发声，实际: %+v", outCold2)
	}
	// 验证二次仍判 RECONSIDER 时有界终止（reconsider_exhausted）
	reconsiderDelivery.Event.ID = "m3-dim2-cold-exhaust"
	reconsiderDelivery.Event.ThreadID = "live:room:深夜电台二号"
	fastResp = `{"action":"RECONSIDER","proposition":"","silence_reason":"cold_start","utility_score":0.40}`
	outExhaust, err := gate.Evaluate(ctx, reconsiderDelivery)
	shadowCheck(t, err)
	if outExhaust.Action != "stay_silent" || outExhaust.Reason != "reconsider_exhausted" {
		t.Fatalf("维度2d Reconsider 耗尽后应有界终止，实际: %+v", outExhaust)
	}
	t.Logf("[M3-Dim2 错失机会] direct=speak implicit=speak privateVent=speak closure=natural_closure reconsider=speak(delay=%v)+exhausted", delay.Round(time.Second))
}
