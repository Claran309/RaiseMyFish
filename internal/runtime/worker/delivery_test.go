package worker

import (
	"context"
	"testing"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/obs"
)

func TestFitLiveReplyPreservesLongRepliesWithoutSentenceEnd(t *testing.T) {
	cases := []struct {
		name      string
		in        string
		max       int
		wantEmpty bool
	}{
		{
			name: "40字内短句原样保留",
			in:   "今晚十一点左右风停了，一起看星星吧！",
			max:  40,
		},
		{
			name: "超40字含逗号无句末标点应平滑收口不丢弃",
			in:   "哈哈你这问题问得太突然啦，我刚才差点没反应过来，不过仔细想想其实还挺有意思的呢，待会咱们慢慢聊",
			max:  40,
		},
		{
			name: "超40字含柔尾波浪号应保留柔尾不丢弃",
			in:   "哎呀这个点子听起来真不错～虽然细节还要再打磨一下不过我觉得完全可以试一试顺便再聊点新梗呀",
			max:  40,
		},
		{
			name: "超40字完全无标点应按上限加省略号不丢弃",
			in:   "我觉得今天晚上这波操作其实完全可以再稳一点再等等队友把关键技能全都交出来之后咱们再一起上呀",
			max:  40,
		},
		{
			name: "超40字内有句末标点优先句末截断",
			in:   "收到啦！这个暗号咱们留着下次直播间对上再一起玩，顺便看看大家能不能猜出来是什么意思。",
			max:  40,
		},
		{
			name:      "纯空白或引号清空仍返回空",
			in:        `   "  "  `,
			max:       40,
			wantEmpty: true,
		},
		{
			name:      "含空字节非法输出仍返回空",
			in:        "正常回复\x00注入",
			max:       40,
			wantEmpty: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := fitLiveReply(tc.in, tc.max)
			if tc.wantEmpty {
				if got != "" {
					t.Fatalf("预期返回空，实际 %q", got)
				}
				return
			}
			if got == "" {
				t.Fatalf("合法超长弹幕不应被 fitLiveReply 误丢弃为空: in=%q", tc.in)
			}
			if n := utf8.RuneCountInString(got); n > tc.max {
				t.Fatalf("适配后弹幕超过上限 %d：len=%d text=%q", tc.max, n, got)
			}
		})
	}
}

type staticTriggerProvider struct{}

func (staticTriggerProvider) Section() corecontext.Section { return corecontext.SectionTrigger }
func (staticTriggerProvider) Provide(context.Context, corecontext.Request) (corecontext.SectionData, error) {
	return corecontext.SectionData{Section: corecontext.SectionTrigger, Text: "合成定向触发"}, nil
}

type noopIngest struct{}

func (noopIngest) Ingest(_ context.Context, e event.Event) (event.AppendResult, error) {
	return event.AppendResult{Event: e, Inserted: true}, nil
}

func TestWorkerDeadAndRejectedOpportunitiesPersistReasonCode(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	t.Run("policy_rejected_persists_policy_code", func(t *testing.T) {
		backend := inmem.New()
		sender := dryrun.NewWithClock(func() time.Time { return now })
		rules := policy.DefaultActionPolicy()
		rules.BlockedWords = []string{"禁词测试"}
		dispatcher, err := action.NewDispatcher(backend.Actions, sender, rules, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		compiler, err := corecontext.NewCompiler([]corecontext.Provider{staticTriggerProvider{}}, nil, 4000, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		metrics := obs.NewMetrics(64)
		pool, err := New(ctx, Deps{
			Persona: persona.Pack{Soul: "合成测试鱼"}, Compiler: compiler, Contexts: backend.Contexts,
			Events: backend.EventLog, Attention: backend.Attention, Dispatcher: dispatcher,
			Ingest: noopIngest{}, Reasoner: llm.NewFake(func(reasoner.Request) (reasoner.Response, error) {
				return reasoner.Response{Text: "触发禁词测试内容。"}, nil
			}),
			SelfID: "fish", SelfName: "鱼", Workers: 1, Queue: 8, Metrics: metrics, Now: func() time.Time { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		op := attention.Opportunity{
			ID: "opp-blocked-word", ThreadID: "live:100", Channel: event.ChannelLive, Kind: attention.KindDirect,
			AddresseeID: "u1", Mode: action.ModeFast, Status: attention.StatusOpen, CreatedAt: now, Deadline: now.Add(time.Minute),
			Triggers: []attention.Trigger{{EventID: "ev-1", Text: "@鱼 你好", ActorID: "u1", OccurredAt: now}},
		}
		if err := backend.Attention.SaveOpportunity(ctx, op); err != nil {
			t.Fatal(err)
		}
		if err := pool.Submit(ctx, op, scene.Scene{ThreadID: "live:100", Channel: event.ChannelLive, Kind: scene.KindRoom, LastSeq: 1}); err != nil {
			t.Fatal(err)
		}
		if err := pool.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := backend.Attention.GetOpportunity(ctx, op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != attention.StatusDead || got.LastError != "blocked_word" {
			t.Fatalf("策略拒绝应落库结构化原因码 blocked_word，实际 status=%s last_error=%q", got.Status, got.LastError)
		}
		reasons, recent := metrics.NonDeliverySnapshot()
		if reasons["blocked_word"] != 1 || len(recent) != 1 || recent[0].Stage != "policy_rejected" || recent[0].OpportunityID != "" || recent[0].ThreadID != "" || recent[0].Channel != string(op.Channel) {
			t.Fatalf("策略拒绝应写入结构化未发送指标：reasons=%+v recent=%+v", reasons, recent)
		}
	})

	t.Run("permanent_llm_error_persists_reason_code", func(t *testing.T) {
		backend := inmem.New()
		sender := dryrun.NewWithClock(func() time.Time { return now })
		dispatcher, err := action.NewDispatcher(backend.Actions, sender, policy.DefaultActionPolicy(), func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		compiler, err := corecontext.NewCompiler([]corecontext.Provider{staticTriggerProvider{}}, nil, 4000, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		metrics := obs.NewMetrics(64)
		pool, err := New(ctx, Deps{
			Persona: persona.Pack{Soul: "合成测试鱼"}, Compiler: compiler, Contexts: backend.Contexts,
			Events: backend.EventLog, Attention: backend.Attention, Dispatcher: dispatcher,
			Ingest: noopIngest{}, Reasoner: llm.NewFake(func(reasoner.Request) (reasoner.Response, error) {
				return reasoner.Response{}, &reasoner.Error{Code: "http_400", Retryable: false}
			}),
			SelfID: "fish", SelfName: "鱼", Workers: 1, Queue: 8, Metrics: metrics, Now: func() time.Time { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		op := attention.Opportunity{
			ID: "opp-llm-perm", ThreadID: "live:100", Channel: event.ChannelLive, Kind: attention.KindDirect,
			AddresseeID: "u2", Mode: action.ModeFast, Status: attention.StatusOpen, CreatedAt: now, Deadline: now.Add(time.Minute),
			Triggers: []attention.Trigger{{EventID: "ev-2", Text: "@鱼 测试", ActorID: "u2", OccurredAt: now}},
		}
		if err := backend.Attention.SaveOpportunity(ctx, op); err != nil {
			t.Fatal(err)
		}
		if err := pool.Submit(ctx, op, scene.Scene{ThreadID: "live:100", Channel: event.ChannelLive, Kind: scene.KindRoom, LastSeq: 1}); err != nil {
			t.Fatal(err)
		}
		if err := pool.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := backend.Attention.GetOpportunity(ctx, op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != attention.StatusDead || got.LastError != "llm_permanent" {
			t.Fatalf("不可重试失败应落库原因码 llm_permanent，实际 status=%s last_error=%q", got.Status, got.LastError)
		}
		reasons, recent := metrics.NonDeliverySnapshot()
		if reasons["llm_permanent"] != 1 || len(recent) != 1 || recent[0].OpportunityID != "" || recent[0].ThreadID != "" || recent[0].Channel != string(op.Channel) {
			t.Fatalf("不可重试失败应写入未发送指标：reasons=%+v recent=%+v", reasons, recent)
		}
	})

	t.Run("invalid_reply_text_distinguished_from_empty_reply", func(t *testing.T) {
		backend := inmem.New()
		sender := dryrun.NewWithClock(func() time.Time { return now })
		dispatcher, err := action.NewDispatcher(backend.Actions, sender, policy.DefaultActionPolicy(), func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		compiler, err := corecontext.NewCompiler([]corecontext.Provider{staticTriggerProvider{}}, nil, 4000, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		metrics := obs.NewMetrics(64)
		pool, err := New(ctx, Deps{
			Persona: persona.Pack{Soul: "合成测试鱼"}, Compiler: compiler, Contexts: backend.Contexts,
			Events: backend.EventLog, Attention: backend.Attention, Dispatcher: dispatcher,
			Ingest: noopIngest{}, Reasoner: llm.NewFake(func(reasoner.Request) (reasoner.Response, error) {
				return reasoner.Response{Text: "异常\x00正文"}, nil
			}),
			SelfID: "fish", SelfName: "鱼", Workers: 1, Queue: 8, Metrics: metrics, Now: func() time.Time { return now },
		})
		if err != nil {
			t.Fatal(err)
		}
		defer pool.Close()

		op := attention.Opportunity{
			ID: "opp-invalid-text", ThreadID: "live:100", Channel: event.ChannelLive, Kind: attention.KindDirect,
			AddresseeID: "u3", Mode: action.ModeFast, Status: attention.StatusOpen, CreatedAt: now, Deadline: now.Add(time.Minute),
			Triggers: []attention.Trigger{{EventID: "ev-3", Text: "@鱼 测试", ActorID: "u3", OccurredAt: now}},
		}
		if err := backend.Attention.SaveOpportunity(ctx, op); err != nil {
			t.Fatal(err)
		}
		if err := pool.Submit(ctx, op, scene.Scene{ThreadID: "live:100", Channel: event.ChannelLive, Kind: scene.KindRoom, LastSeq: 1}); err != nil {
			t.Fatal(err)
		}
		if err := pool.Wait(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := backend.Attention.GetOpportunity(ctx, op.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != attention.StatusRetryWait || got.LastError != "invalid_reply_text" {
			t.Fatalf("非法正文应区分为 invalid_reply_text，实际 status=%s last_error=%q", got.Status, got.LastError)
		}
		reasons, _ := metrics.NonDeliverySnapshot()
		if reasons["invalid_reply_text"] != 1 {
			t.Fatalf("缺少 invalid_reply_text 指标：%+v", reasons)
		}
	})
}
