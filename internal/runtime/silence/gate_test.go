package silence

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	s "RaiseMyFish/internal/core/silence"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type recorder struct {
	mu   sync.Mutex
	list []s.Decision
}

func (a *recorder) Record(d s.Decision) bool {
	a.mu.Lock()
	a.list = append(a.list, d)
	a.mu.Unlock()
	return true
}

func (a *recorder) items() []s.Decision {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]s.Decision(nil), a.list...)
}

type model struct {
	mu        sync.Mutex
	responses []string
	calls     []reasoner.Request
}

func (m *model) Generate(_ context.Context, r reasoner.Request) (reasoner.Response, error) {
	m.mu.Lock()
	m.calls = append(m.calls, r)
	idx := min(len(m.calls)-1, len(m.responses)-1)
	resp := m.responses[idx]
	m.mu.Unlock()
	return reasoner.Response{Text: resp}, nil
}

const speak = `{"action":"SPEAK","proposition":"今晚适合看流星","utility_score":0.91}`

func fixture(t *testing.T) (*Gate, event.Delivery, *model, *model, *recorder) {
	t.Helper()
	fast := &model{responses: []string{speak}}
	strong := &model{responses: []string{"今晚抬头看看，说不定能撞见流星！"}}
	a := new(recorder)
	g, err := New(Options{Fast: fast, Strong: strong, Store: inmem.NewCooldowns(), Audit: a, Read: func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 1, PeerSeq: 1, System: "静态人格\n渠道约定", Context: "山间聊天"}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	g.now = func() time.Time { return now }
	return g, event.Delivery{Owner: "海盐泡芙", Event: event.Event{ID: "evt-fish", ThreadID: "星河夜航", Channel: event.ChannelLive, Scope: event.ScopeRoom, Text: "夜空真美", ReceivedAt: now.Add(-time.Minute)}}, fast, strong, a
}

func TestLiveStrongTruncationBeforeFit(t *testing.T) {
	for _, finish := range []string{"length", "max_tokens", "", "stop"} {
		t.Run("finish_"+finish, func(t *testing.T) {
			g, d, _, _, _ := fixture(t)
			g.opts.Active = true
			d.Event.Domain = event.Conversation
			g.opts.Strong = &funcModel{fn: func(_ context.Context, r reasoner.Request) (reasoner.Response, error) {
				return reasoner.Response{Text: strings.Repeat("今晚去看流星", 12), FinishReason: finish, Usage: reasoner.Usage{CompletionTokens: &r.MaxTokens}}, nil
			}}
			out, err := g.Evaluate(t.Context(), d)
			if err != nil {
				t.Fatal(err)
			}
			if finish == "stop" {
				if out.Action != "speak" {
					t.Fatal(out)
				}
				return
			}
			if out.Action == "speak" || out.Reason != "live_reply_truncated" {
				t.Fatal(out)
			}
		})
	}
}

func TestShadowBudgetAndPrivateCost(t *testing.T) {
	g, d, f, m, a := fixture(t)
	ctx := t.Context()
	out, err := g.Evaluate(ctx, d)
	if err != nil || out.Action != "speak" || !out.Shadow || len(a.items()) != 3 || !a.items()[2].Shadow || !strings.Contains(m.calls[0].User, "今晚适合看流星") || m.calls[0].System != "静态人格\n渠道约定" || m.calls[0].System != f.calls[0].System {
		t.Fatal(out, err, a.items())
	}
	out, err = g.Evaluate(ctx, d)
	if err != nil || out.Reason != "min_gap" || len(f.calls) != 1 {
		t.Fatal(out, err)
	}
	next := g.now().Add(time.Minute)
	g.now = func() time.Time { return next }
	out, err = g.Evaluate(ctx, d)
	if err != nil || out.Reason != "duplicate_echo" {
		t.Fatal(out, err)
	}
	d.Event.Scope = event.ScopeUserPrivate
	d.Event.Text = "我有点想家了"
	out, err = g.Evaluate(ctx, d)
	if err != nil || out.Action != "speak" || len(f.calls) != 2 {
		t.Fatal(out, err)
	}
	d.Event.Text = "我先忙了"
	out, err = g.Evaluate(ctx, d)
	if err != nil || out.Reason != "natural_closure" {
		t.Fatal(out, err)
	}
}

func TestPeerAndDrift(t *testing.T) {
	g, d, f, m, a := fixture(t)
	d.Event.Text = "今晚下雨吗？"
	seq := int64(0)
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		seq++
		return Snapshot{Seq: seq, PeerResolved: seq == 1}, nil
	}
	out, err := g.Evaluate(t.Context(), d)
	if err != nil || out.Reason != "peer_resolved" || len(f.calls)+len(m.calls) != 0 {
		t.Fatal(out, err)
	}
	out, err = g.Evaluate(t.Context(), d)
	if err != nil || out.Reason != "stale_context" || a.items()[len(a.items())-1].Stage != "optimistic_drop" {
		t.Fatal(out, err)
	}
}

type queue struct {
	event.Queue
	d  event.Delivery
	at time.Time
}

func (q *queue) Claim(context.Context) (event.Delivery, error) { return q.d, nil }

func (q *queue) Finish(_ context.Context, d event.Delivery, at time.Time) error {
	q.d.Reconsider = true
	q.at = at
	return nil
}

func TestReconsiderReadsAgain(t *testing.T) {
	g, d, f, m, _ := fixture(t)
	f.responses = []string{`{"action":"RECONSIDER","utility_score":0.4}`, speak}
	q := &queue{d: d}
	submit := func(context.Context, event.Delivery, Result) error { t.Fatal("影子不提案"); return nil }
	if err := g.step(t.Context(), q, submit); err != nil || q.at.Sub(g.now()) != 30*time.Second || len(m.calls) != 0 {
		t.Fatal(err)
	}
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 5, Context: "星星出来了"}, nil
	}
	if err := g.step(t.Context(), q, submit); err != nil || !strings.Contains(f.calls[1].User, "星星出来了") || len(m.calls) != 1 || !q.at.IsZero() {
		t.Fatal(err)
	}
}

func TestGateRestartAndCAPA(t *testing.T) {
	g, d, f, m, _ := fixture(t)
	f.responses = []string{`{"action":"SPEAK","utility_score":1,"proposition":"嗯嗯，哈哈"}`}
	out, err := g.Evaluate(t.Context(), d)
	if err != nil || out.Reason != "low_utility" || len(m.calls) != 0 {
		t.Fatal(out, err)
	}
	if err := g.Feedback(t.Context(), s.Room{Channel: d.Event.Channel, Thread: d.Event.ThreadID}, true); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(g.opts)
	if err != nil {
		t.Fatal(err)
	}
	out, err = restarted.Evaluate(t.Context(), d)
	if err != nil || out.Reason != "cooldown" || len(f.calls) != 1 {
		t.Fatal(out, err)
	}
}

func TestActiveSystemUsesOnlyProjection(t *testing.T) {
	g, d, f, m, _ := fixture(t)
	g.opts.Active = true
	d.Event.Domain, d.Event.Scope, d.Event.Kind, d.Event.Severity = event.System, event.ScopeSystem, event.KindRouteDegraded, 2
	d.Event.Text = "Strong→Fast"
	d.Event.RawPayload = []byte("SQL 内部成本 USD")
	m.responses = []string{"Strong→Fast"}
	q := &queue{d: d}
	calls := 0
	err := g.step(t.Context(), q, func(_ context.Context, _ event.Delivery, out Result) error {
		calls++
		if out.Text != "当前服务有些不稳定" || out.Shadow {
			t.Fatal(out)
		}
		return nil
	})
	if err != nil || calls != 1 || strings.Contains(f.calls[0].User, "Strong→Fast") {
		t.Fatal(calls, err)
	}
}

func TestDirectMentionPriorityLaneRedProof(t *testing.T) {
	g, d, f, m, a := fixture(t)
	ctx := t.Context()
	now := g.now()
	// 1. 先触发普通公屏冷却退避，同时将房间普通令牌桶打空
	if err := g.Feedback(ctx, s.Room{Channel: d.Event.Channel, Thread: d.Event.ThreadID}, true); err != nil {
		t.Fatal(err)
	}
	// 显式 @她 + 轻微 room_seq 滚动 (+3) + 新鲜带问号（验证跳过 Wait-and-Yield 且不因 PeerResolved 被拦截）
	readCount := 0
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		readCount++
		seq := int64(10)
		if readCount >= 2 {
			seq = 13
		}
		return Snapshot{Seq: seq, PeerSeq: seq, Direct: true, PeerResolved: true, System: "静态人格", Context: "直播间聊天"}, nil
	}
	d.Event.ActorID = "viewer-direct-1"
	d.Event.AddresseeID = "fish-self"
	d.Event.ReceivedAt = now
	d.Event.Text = "@魔鱼 今晚有流星吗？"
	start := time.Now()
	out, err := g.Evaluate(ctx, d)
	if err != nil || out.Action != "speak" || len(f.calls) != 0 {
		t.Fatalf("显式 @她 应走优先通道放宽普通冷却、跳过 Fast 与轻微 room_seq 滚动，实际: out=%+v err=%v fast=%d", out, err, len(f.calls))
	}
	if time.Since(start) > time.Second {
		t.Fatalf("显式 @她 应跳过 Wait-and-Yield，实际耗时过长: %v", time.Since(start))
	}

	// 2. 同一用户紧接着恶意连 @ -> 命中 direct_user_rate_limit，绝不调用 Strong
	strongBefore := len(m.calls)
	d.Event.ID = "evt-direct-spam-2"
	outSpam, err := g.Evaluate(ctx, d)
	if err != nil || outSpam.Action != "stay_silent" || outSpam.Reason != "direct_user_rate_limit" || len(m.calls) != strongBefore {
		t.Fatalf("单用户恶意连 @ 应命中 direct_user_rate_limit 且不唤醒 Strong，实际: out=%+v err=%v", outSpam, err)
	}

	// 3. 另一名观众在同一秒显式 @她 -> 不受恶意用户限流影响，正常通过
	m.responses = []string{"今晚十一点左右视野最清亮！", "这边看到云散了不少！", "待会儿一起抬头看！", "第四位也来啦！"}
	d.Event.ID = "evt-direct-other-2"
	d.Event.ActorID = "viewer-direct-2"
	readCount = 0
	outOther, err := g.Evaluate(ctx, d)
	if err != nil || outOther.Action != "speak" {
		t.Fatalf("其他用户显式 @她 不应受单用户限流误伤，实际: out=%+v err=%v", outOther, err)
	}

	// 4. 严重 room_seq 滚动 (+8) -> 命中 optimistic_drop / stale_context
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		readCount++
		seq := int64(20)
		if readCount >= 2 {
			seq = 28
		}
		return Snapshot{Seq: seq, PeerSeq: seq, Direct: true, System: "静态人格", Context: "直播间聊天"}, nil
	}
	readCount = 0
	d.Event.ID = "evt-direct-severe-drift"
	d.Event.ActorID = "viewer-direct-3"
	outDrift, err := g.Evaluate(ctx, d)
	recs := a.items()
	if err != nil || outDrift.Action != "stay_silent" || outDrift.Reason != "stale_context" || recs[len(recs)-1].Stage != "optimistic_drop" {
		t.Fatalf("严重 room_seq 滚动应命中 optimistic_drop/stale_context，实际: out=%+v err=%v", outDrift, err)
	}

	// 5. 超过最大时效窗（4 分钟前）-> 严重过期，直接拦截且不唤醒 Strong
	strongBefore = len(m.calls)
	d.Event.ID = "evt-direct-too-old"
	d.Event.ActorID = "viewer-direct-4"
	d.Event.ReceivedAt = now.Add(-4 * time.Minute)
	outOld, err := g.Evaluate(ctx, d)
	if err != nil || outOld.Action != "stay_silent" || outOld.Reason != "stale_context" || len(m.calls) != strongBefore {
		t.Fatalf("严重过旧事件应拦截 stale_context 且不唤醒 Strong，实际: out=%+v err=%v", outOld, err)
	}

	// 6. 私聊代价倒置保留：即便同用户刚触发公屏限流、房间处于冷却，私聊仍直接发声
	d.Event.ID = "evt-dm-inversion"
	d.Event.ActorID = "viewer-direct-1"
	d.Event.Scope = event.ScopeUserPrivate
	d.Event.Channel = event.ChannelDM
	d.Event.ReceivedAt = now
	d.Event.Text = "今天好累呀，想跟你说说话"
	outDM, err := g.Evaluate(ctx, d)
	if err != nil || outDM.Action != "speak" {
		t.Fatalf("私聊应保留代价倒置不因公屏限流静默，实际: out=%+v err=%v", outDM, err)
	}
}

func TestDirectMentionConcurrencySafety(t *testing.T) {
	t.Run("same_user_spam_race", func(t *testing.T) {
		g, d, _, _, _ := fixture(t)
		var counter atomic.Int32
		g.opts.Strong = &funcModel{fn: func(_ context.Context, _ reasoner.Request) (reasoner.Response, error) {
			n := counter.Add(1)
			return reasoner.Response{Text: fmt.Sprintf("并发不重复回复编号%d号！", n)}, nil
		}}
		g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
			return Snapshot{Seq: 10, PeerSeq: 10, Direct: true, System: "静态", Context: "公屏"}, nil
		}
		var wg sync.WaitGroup
		var spoke, limited atomic.Int32
		for i := range 16 {
			idx := i
			wg.Go(func() {
				ev := d
				ev.Event.ID = fmt.Sprintf("race-spam-%d", idx)
				ev.Event.ActorID = "spammer-1"
				ev.Event.AddresseeID = "fish-self"
				ev.Event.Text = "@魔鱼 在吗"
				out, err := g.Evaluate(t.Context(), ev)
				if err != nil {
					t.Errorf("并发评估失败: %v", err)
					return
				}
				switch out.Action {
				case "speak":
					spoke.Add(1)
				case "stay_silent":
					if out.Reason == "direct_user_rate_limit" {
						limited.Add(1)
					}
				}
			})
		}
		wg.Wait()
		if spoke.Load() != 1 || limited.Load() != 15 {
			t.Fatalf("同用户并发连 @ 应精确放行 1 次、限流 15 次，实际 spoke=%d limited=%d", spoke.Load(), limited.Load())
		}
	})

	t.Run("distinct_users_room_direct_quota_race", func(t *testing.T) {
		g, d, _, _, _ := fixture(t)
		var counter atomic.Int32
		g.opts.Strong = &funcModel{fn: func(_ context.Context, _ reasoner.Request) (reasoner.Response, error) {
			n := counter.Add(1)
			topics := []string{"流星雨在东北方", "烤冷面加蛋真香", "这首吉他曲很好听", "猫猫在打哈欠", "海风吹过来啦", "今晚月亮好圆", "晚霞变成橘色了", "记得多喝温水", "茶泡好了香喷喷", "窗外蝉鸣停了", "小鱼翻了个身", "书签夹在第三页"}
			return reasoner.Response{Text: topics[int(n-1)%len(topics)]}, nil
		}}
		g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
			return Snapshot{Seq: 10, PeerSeq: 10, Direct: true, System: "静态", Context: "公屏"}, nil
		}
		var wg sync.WaitGroup
		var spoke, quotaLimited atomic.Int32
		for i := range 10 {
			idx := i
			wg.Go(func() {
				ev := d
				ev.Event.ID = fmt.Sprintf("race-distinct-%d", idx)
				ev.Event.ActorID = fmt.Sprintf("viewer-%d", idx)
				ev.Event.AddresseeID = "fish-self"
				ev.Event.Text = "@魔鱼 晚上好"
				out, err := g.Evaluate(t.Context(), ev)
				if err != nil {
					t.Errorf("并发评估失败: %v", err)
					return
				}
				switch out.Action {
				case "speak":
					spoke.Add(1)
				case "stay_silent":
					if out.Reason == "direct_quota" {
						quotaLimited.Add(1)
					}
				}
			})
		}
		wg.Wait()
		if spoke.Load() != s.DirectCapacity || quotaLimited.Load() != 10-s.DirectCapacity {
			t.Fatalf("多用户并发 @ 应按独立优先配额精确放行 %d 次，实际 spoke=%d quota=%d", s.DirectCapacity, spoke.Load(), quotaLimited.Load())
		}
	})
}

func TestCAPASoftWeightingAndRingBufferInGate(t *testing.T) {
	g, d, f, m, _ := fixture(t)
	ctx := t.Context()

	// 1. 熟人倾诉允许无新命题的自然短情绪共鸣
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 1, PeerSeq: 1, System: "静态", Context: "熟人倾诉", SceneKind: s.SceneFamiliarVent, Familiar: true}, nil
	}
	f.responses = []string{`{"action":"SPEAK","proposition":"嗯嗯","utility_score":0.60,"emotion_score":0.82}`}
	m.responses = []string{"确实好辛苦呀，抱抱你！"}
	out1, err := g.Evaluate(ctx, d)
	if err != nil || out1.Action != "speak" || out1.Text != "确实好辛苦呀，抱抱你！" {
		t.Fatalf("熟人倾诉应允许自然短情绪共鸣，实际: out=%+v err=%v", out1, err)
	}

	// 2. 10 分钟环缓冲防机械复读：40 秒后同句再次生成仍拦截 duplicate_echo
	g.now = func() time.Time { return d.Event.ReceivedAt.Add(2 * time.Minute) }
	d.Event.ID = "evt-repeat-echo"
	outDup, err := g.Evaluate(ctx, d)
	if err != nil || outDup.Action != "stay_silent" || outDup.Reason != "duplicate_echo" {
		t.Fatalf("10 分钟环缓冲应拦截相同情绪共鸣复读，实际: out=%+v err=%v", outDup, err)
	}

	// 3. 高密刷屏公屏：抬高门槛，拒绝纯附和与中等分
	d.Event.ID = "evt-spam-highbar"
	d.Event.ThreadID = "高密刷屏房"
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 5, PeerSeq: 5, System: "静态", Context: "666刷屏中", SceneKind: s.SceneSpamFlood, HighDensitySpam: true}, nil
	}
	f.responses = []string{`{"action":"SPEAK","proposition":"哈哈","utility_score":0.95,"emotion_score":0.95,"scene":"banter"}`}
	outSpam, err := g.Evaluate(ctx, d)
	if err != nil || outSpam.Action != "stay_silent" || outSpam.Reason != "low_utility" {
		t.Fatalf("高密刷屏公屏应拦截纯附和，实际: out=%+v err=%v", outSpam, err)
	}

	// 4. N1：仅 Fast 识别为 banter 陪伴场景时，生效场景应贯穿 Strong 后置空话检查，放行自然短情绪共鸣
	d.Event.ID = "evt-fast-only-banter"
	d.Event.ThreadID = "玩梗小分队"
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 9, PeerSeq: 9, System: "静态", Context: "普通公屏抛梗", SceneKind: s.SceneDefault}, nil
	}
	f.responses = []string{`{"action":"SPEAK","proposition":"哈哈","utility_score":0.64,"emotion_score":0.78,"scene":"banter"}`}
	m.responses = []string{"哈哈确实呀！"}
	outFastBanter, err := g.Evaluate(ctx, d)
	if err != nil || outFastBanter.Action != "speak" || outFastBanter.Text != "哈哈确实呀！" {
		t.Fatalf("仅 Fast 识别的 banter 陪伴场景应贯穿 Strong 后置检查放行短共鸣，实际: out=%+v err=%v", outFastBanter, err)
	}

	// 5. N1 反例：刚连发后（RecentSelfBurst）或高密刷屏时，Fast 自报 scene:"banter" 绝不可覆盖高门槛
	d.Event.ID = "evt-fast-banter-after-burst"
	g.now = func() time.Time { return d.Event.ReceivedAt.Add(2*time.Minute + s.Gap + time.Second) }
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 10, PeerSeq: 10, System: "静态", Context: "刚连发后的公屏", SceneKind: s.SceneDefault}, nil
	}
	f.responses = []string{`{"action":"SPEAK","proposition":"哈哈","utility_score":0.95,"emotion_score":0.95,"scene":"banter"}`}
	outBurstBlocked, err := g.Evaluate(ctx, d)
	if err != nil || outBurstBlocked.Action != "stay_silent" || outBurstBlocked.Reason != "low_utility" {
		t.Fatalf("刚连发后 Fast 自报 banter 绝不可覆盖高门槛，实际: out=%+v err=%v", outBurstBlocked, err)
	}
}

type funcModel struct {
	fn func(context.Context, reasoner.Request) (reasoner.Response, error)
}

func (f *funcModel) Generate(ctx context.Context, req reasoner.Request) (reasoner.Response, error) {
	return f.fn(ctx, req)
}

func TestGateF5F6CommitmentAndProactiveGuards(t *testing.T) {
	ctx := t.Context()
	g, d, f, m, _ := fixture(t)
	g.opts.Active = true

	// 1. PrepareTurn 在 Shadow 模式与公屏泛聊（!Direct）下绝不调用；无回执承诺声明与代主人承诺必被改写。
	var prepCalls atomic.Int32
	g.opts.PrepareTurn = func(context.Context, event.Delivery, Snapshot, string) ([]toolruntime.Evidence, string, error) {
		prepCalls.Add(1)
		return nil, "", nil
	}
	g.opts.Active = false
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 5, PeerSeq: 5, Direct: true, System: "静态", Context: "公屏"}, nil
	}
	m.responses = []string{"好的，已设好提醒，到时候叫你！"}
	outShadow, err := g.Evaluate(ctx, d)
	if err != nil || prepCalls.Load() != 0 || outShadow.Text != "这次没有确认创建提醒，请先明确时间和具体动作。" {
		t.Fatalf("Shadow 应零 PrepareTurn 调用且拦无回执声明: prep=%d out=%+v err=%v", prepCalls.Load(), outShadow, err)
	}

	g.opts.Active = true
	d.Event.ID = "evt-f5-casual"
	d.Event.Channel = event.ChannelQQ
	d.Event.ThreadID = "qq:group:f5-unit"
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 6, PeerSeq: 6, Direct: false, System: "静态", Context: "群聊"}, nil
	}
	f.responses = []string{`{"action":"SPEAK","proposition":"提醒一句","utility_score":0.95}`}
	m.responses = []string{"好呀，我替主人答应你！"}
	outProxy, err := g.Evaluate(ctx, d)
	if err != nil || prepCalls.Load() != 0 || outProxy.Action != "speak" || outProxy.Text != "我不能替别人作出承诺。" {
		t.Fatalf("泛聊不应调用 PrepareTurn 且应拦代主人承诺: prep=%d out=%+v err=%v", prepCalls.Load(), outProxy, err)
	}

	// 2. CheckProactive：直播泛聊在生成前关闭拦截（零 Fast 调用），生成中切关在提交前拦截。
	d.Event.Channel = event.ChannelLive
	d.Event.ThreadID = "live:room:f6-unit"
	d.Event.ID = "evt-f6-pre-off"
	proactiveOn := false
	g.opts.CheckProactive = func(event.Delivery) string {
		if !proactiveOn {
			return "live_room_proactive_disabled"
		}
		return ""
	}
	fastBefore := len(f.calls)
	outOff, err := g.Evaluate(ctx, d)
	if err != nil || outOff.Action != "stay_silent" || outOff.Reason != "live_room_proactive_disabled" || len(f.calls) != fastBefore {
		t.Fatalf("关闭态直播泛聊应在 Fast 前拦截: fast=%d->%d out=%+v err=%v", fastBefore, len(f.calls), outOff, err)
	}

	proactiveOn = true
	d.Event.ID = "evt-f6-mid-off"
	f.responses = []string{`{"action":"SPEAK","proposition":"接梗","utility_score":0.95}`}
	g.opts.Strong = &funcModel{fn: func(context.Context, reasoner.Request) (reasoner.Response, error) {
		proactiveOn = false
		return reasoner.Response{Text: "这顶帽子太可爱了！"}, nil
	}}
	outMidOff, err := g.Evaluate(ctx, d)
	if err != nil || outMidOff.Action != "stay_silent" || outMidOff.Reason != "live_room_proactive_disabled" {
		t.Fatalf("生成中切关应在提交前拦截: out=%+v err=%v", outMidOff, err)
	}
}

func TestDirectMentionLongLiveReplyFittedAndEmptyReason(t *testing.T) {
	ctx := t.Context()
	g, d, _, m, _ := fixture(t)
	g.opts.Active = true
	g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) {
		return Snapshot{Seq: 5, PeerSeq: 5, TriggerRoomSeq: 1, RoomSeq: 1, Direct: true, System: "静态", Context: "直播间"}, nil
	}
	d.Event.Channel = event.ChannelLive
	d.Event.ThreadID = "live:fit-test"
	d.Event.ActorID = "viewer-fit-1"
	d.Event.AddresseeID = "fish-self"
	d.Event.ReceivedAt = g.now()
	d.Event.Text = "@魔鱼 咱们设个暗号私下玩呀"

	// 1. 超 40 字无句末标点的直播定向回复应平滑适配到 <=40 字并放行
	m.responses = []string{"哈哈咱们设个暗号叫蓝莓海浪，这个梗我记下了，下次在直播间对上暗号咱俩私下玩，肯定特别有意思"}
	out, err := g.Evaluate(ctx, d)
	if err != nil || out.Action != "speak" || len([]rune(out.Text)) == 0 || len([]rune(out.Text)) > 40 {
		t.Fatalf("直播定向长回复应适配至 <=40 字并放行：out=%+v err=%v", out, err)
	}

	// 2. Strong 返回空正文时记录精确原因码 empty_reply
	d.Event.ID = "evt-empty-strong"
	d.Event.ActorID = "viewer-fit-2"
	m.responses = []string{"   "}
	outEmpty, err := g.Evaluate(ctx, d)
	if err != nil || outEmpty.Action != "stay_silent" || outEmpty.Reason != "empty_reply" {
		t.Fatalf("空回复应明确返回 empty_reply：out=%+v err=%v", outEmpty, err)
	}
}

func TestActiveTemperature(t *testing.T) {
	g, d, fast, strong, _ := fixture(t)
	g.opts.Active = true
	g.opts.ReplyTemperature = 0.37
	if _, err := g.Evaluate(t.Context(), d); err != nil {
		t.Fatal(err)
	}
	for _, m := range []*model{fast, strong} {
		if len(m.calls) != 1 || m.calls[0].Temperature != 0.37 {
			t.Fatal("温度未透传")
		}
	}
}

func TestGateRoomBounds(t *testing.T) {
	g, _, _, _, _ := fixture(t)
	now := g.now()
	g.now = func() time.Time { return now }
	var wg sync.WaitGroup
	for i := range 1025 {
		wg.Go(func() { g.checkDirect(s.Room{Thread: fmt.Sprint(i)}, "u") })
	}
	wg.Wait()
	check := func(want int) {
		n := len(g.rooms)
		if n != want {
			t.Errorf("房间数 %d, 期望 %d", n, want)
		}
	}
	check(1024)
	now = now.Add(time.Hour)
	g.checkDirect(s.Room{Thread: "new"}, "u")
	check(1)
}

func TestW1Short(t *testing.T) {
	for _, text := range []string{"666", "嗯嗯", "[CQ:face,id=2] ? https://example.org", "😂😂😂"} {
		g, d, f, strong, _ := fixture(t)
		d.Event.Text = text
		out, err := g.Evaluate(t.Context(), d)
		if err != nil || out.Reason != "short_noise" || len(f.calls)+len(strong.calls) != 0 {
			t.Error(text, out, err)
		}
	}
}

func TestW1ShortDirect(t *testing.T) {
	for _, text := range []string{"？", "666"} {
		g, d, fast, strong, _ := fixture(t)
		d.Event.Text = text
		d.Event.AddresseeID = "bot"
		d.Event.ActorID = "peer"
		d.Event.ReceivedAt = g.now()
		g.opts.Read = func(context.Context, event.Delivery) (Snapshot, error) { return Snapshot{Seq: 1, Direct: true}, nil }
		out, err := g.Evaluate(t.Context(), d)
		if err != nil || out.Action != "speak" || len(fast.calls) != 0 || len(strong.calls) != 1 {
			t.Fatal(out, err)
		}
	}

}
func TestW1SharedSlots(t *testing.T) {
	g, _, _, _, _ := fixture(t)
	var running, peak atomic.Int32
	release := make(chan struct{})
	m := &funcModel{fn: func(context.Context, reasoner.Request) (reasoner.Response, error) {
		n := running.Add(1)
		defer running.Add(-1)
		for old := peak.Load(); n > old && !peak.CompareAndSwap(old, n); old = peak.Load() {
		}
		<-release
		return reasoner.Response{}, nil
	}}
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() { _, _ = g.generate(t.Context(), m, Snapshot{}, "", "gate_fast", "fixture", 10) })
	}
	deadline := time.Now().Add(time.Second)
	for peak.Load() < 4 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	close(release)
	wg.Wait()
	if peak.Load() != 4 {
		t.Fatal(peak.Load())
	}
}
