package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

type spyDMChannel struct {
	mu       sync.Mutex
	sent     []action.Action
	sendFn   func(action.Action) (action.Receipt, error)
	verifies int
}

func (s *spyDMChannel) Name() event.Channel { return event.ChannelDM }
func (s *spyDMChannel) Start(ctx context.Context, _ event.Ingestor) error {
	<-ctx.Done()
	return nil
}
func (s *spyDMChannel) Send(_ context.Context, act action.Action) (action.Receipt, error) {
	s.mu.Lock()
	s.sent = append(s.sent, act)
	fn := s.sendFn
	s.mu.Unlock()
	if fn != nil {
		return fn(act)
	}
	return action.Receipt{
		ActionID: act.ID, PlatformMsgID: "spy-dm-" + act.ID, Verified: true,
		Evidence: "platform_ack", ReceivedAt: time.Now().UTC(),
	}, nil
}
func (s *spyDMChannel) Verify(context.Context, action.Action) (action.Receipt, error) {
	s.mu.Lock()
	s.verifies++
	s.mu.Unlock()
	return action.Receipt{Verified: false, Evidence: "not_supported"}, nil
}
func (s *spyDMChannel) Health() channel.Health { return channel.Health{OK: true, Running: true} }
func (s *spyDMChannel) Close() error           { return nil }
func (s *spyDMChannel) SentCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

func TestDMSafetyEndToEndEligibilityAtMostOnceAndRecovery(t *testing.T) {
	ctx := context.Background()
	baseNow := time.Date(2026, 11, 29, 14, 30, 0, 0, time.UTC)
	const selfID = "3747574135655903"

	t.Run("history_backfill_summary_read_missing_time_and_unknown_source_never_send", func(t *testing.T) {
		spy := &spyDMChannel{}
		a, err := NewDemo(ctx, DemoOptions{
			SelfID: selfID, SelfName: "鱼",
			Now: func() time.Time { return baseNow }, Script: llm.RuleReplier(nil, "测试回复"),
			AutoApproveDM: true, ActionSender: spy,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(ctx)

		cases := []struct {
			name string
			ev   event.Event
		}{
			{
				name: "recent_backfill",
				ev: event.AttachDMProvenance(event.Event{
					ID: "dm:" + selfID + ":81001:101", Source: "bilibili-dm", Channel: event.ChannelDM,
					ThreadID: "dm:" + selfID + ":81001", ActorID: "81001", ActorName: "甲",
					Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "刚建基线2分钟前的历史私信？",
					OccurredAt: baseNow.Add(-2 * time.Minute), ReceivedAt: baseNow,
				}, event.DMProvenance{
					RecvActor: selfID, PeerID: "81001", MsgKey: "101",
					CollectMode: event.DMCollectModeBackfill, CollectSource: event.DMCollectSourceSessionMsgs,
					TimeTrust: event.DMTimeTrustPlatform, PlatformAt: baseNow.Add(-2 * time.Minute).Format(time.RFC3339),
					AlreadyRead: "false", PostBaseline: "false",
				}),
			},
			{
				name: "session_summary_fallback",
				ev: event.AttachDMProvenance(event.Event{
					ID: "dm:" + selfID + ":81002:102", Source: "bilibili-dm", Channel: event.ChannelDM,
					ThreadID: "dm:" + selfID + ":81002", ActorID: "81002", ActorName: "乙",
					Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "摘要降级私信？",
					OccurredAt: baseNow.Add(-30 * time.Second), ReceivedAt: baseNow,
				}, event.DMProvenance{
					RecvActor: selfID, PeerID: "81002", MsgKey: "102",
					CollectMode: event.DMCollectModeSessionSummary, CollectSource: event.DMCollectSourceSessionSummary,
					TimeTrust: event.DMTimeTrustPlatform, PlatformAt: baseNow.Add(-30 * time.Second).Format(time.RFC3339),
					AlreadyRead: "false", PostBaseline: "false",
				}),
			},
			{
				name: "already_read",
				ev: event.AttachDMProvenance(event.Event{
					ID: "dm:" + selfID + ":81003:103", Source: "bilibili-dm", Channel: event.ChannelDM,
					ThreadID: "dm:" + selfID + ":81003", ActorID: "81003", ActorName: "丙",
					Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "已读私信？",
					OccurredAt: baseNow.Add(-20 * time.Second), ReceivedAt: baseNow,
				}, event.DMProvenance{
					RecvActor: selfID, PeerID: "81003", MsgKey: "103",
					CollectMode: event.DMCollectModePoll, CollectSource: event.DMCollectSourceSessionMsgs,
					TimeTrust: event.DMTimeTrustPlatform, PlatformAt: baseNow.Add(-20 * time.Second).Format(time.RFC3339),
					AlreadyRead: "true", PostBaseline: "false",
				}),
			},
			{
				name: "missing_platform_time",
				ev: event.AttachDMProvenance(event.Event{
					ID: "dm:" + selfID + ":81004:104", Source: "bilibili-dm", Channel: event.ChannelDM,
					ThreadID: "dm:" + selfID + ":81004", ActorID: "81004", ActorName: "丁",
					Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "缺时间戳私信？",
					OccurredAt: time.Time{}, ReceivedAt: baseNow,
				}, event.DMProvenance{
					RecvActor: selfID, PeerID: "81004", MsgKey: "104",
					CollectMode: event.DMCollectModePoll, CollectSource: event.DMCollectSourceSessionMsgs,
					TimeTrust: event.DMTimeTrustMissing, AlreadyRead: "false", PostBaseline: "false",
				}),
			},
			{
				name: "unknown_source_without_provenance",
				ev: event.Event{
					ID: "dm:" + selfID + ":81005:105", Source: "", Channel: event.ChannelDM,
					ThreadID: "dm:" + selfID + ":81005", ActorID: "81005", ActorName: "戊",
					Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "来源不明私信？",
					Salience: 1, OccurredAt: baseNow.Add(-10 * time.Second), ReceivedAt: baseNow,
				},
			},
		}

		for _, tc := range cases {
			if _, err := a.Ingest(ctx, tc.ev); err != nil {
				t.Fatalf("%s ingest: %v", tc.name, err)
			}
			if err := a.Room.Wait(ctx, tc.ev.ThreadID); err != nil {
				t.Fatal(err)
			}
			// 所有历史私信都必须安全留存在事件日志中。
			saved, err := a.Stores.Events.Get(ctx, tc.ev.ID)
			if err != nil {
				t.Fatalf("%s 历史私信未留存：%v", tc.name, err)
			}
			if tc.name == "missing_platform_time" && !saved.OccurredAt.IsZero() {
				t.Fatalf("缺时间戳私信入库后不应被伪造时间：%v", saved.OccurredAt)
			}
		}
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if spy.SentCount() != 0 {
			t.Fatalf("不具回复资格的私信误发了 %d 条", spy.SentCount())
		}
	})

	t.Run("eligible_post_baseline_dm_sends_once_even_on_duplicate_action_key", func(t *testing.T) {
		spy := &spyDMChannel{}
		a, err := NewDemo(ctx, DemoOptions{
			SelfID: selfID, SelfName: "鱼",
			Now: func() time.Time { return baseNow }, Script: llm.RuleReplier(nil, "你好呀"),
			AutoApproveDM: true, ActionSender: spy,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(ctx)

		ev := event.MarkDMInboundEligible(event.Event{
			ID: "dm:" + selfID + ":82001:201", ThreadID: "dm:" + selfID + ":82001",
			ActorID: "82001", ActorName: "新观众", Text: "鱼鱼你好呀",
			OccurredAt: baseNow.Add(-30 * time.Second), ReceivedAt: baseNow,
		}, selfID, "82001", "201")
		if _, err := a.Ingest(ctx, ev); err != nil {
			t.Fatal(err)
		}
		_ = a.Room.Wait(ctx, ev.ThreadID)
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		if spy.SentCount() != 1 {
			t.Fatalf("合法新入站私信应发送 1 次，实际 %d 次", spy.SentCount())
		}

		// 验证主动作使用规范私信幂等键 dm-reply:{recv}:{peer}:{msg_key}。
		wantKey, ok := event.DMReplyIdempotencyKey(ev)
		if !ok || wantKey != "dm-reply:"+selfID+":82001:201" {
			t.Fatalf("规范私信幂等键异常：%q %v", wantKey, ok)
		}
		acked, err := a.Stores.Actions.GetByKey(ctx, wantKey)
		if err != nil || acked.Status != action.StatusAcked {
			t.Fatalf("未按规范键记录已确认动作：%+v %v", acked, err)
		}

		// 即使另一个路径以不同 IdempotencyKey 再次提交针对同一条入站私信的回复，也必须被防重拦截。
		dup, err := a.Dispatcher.Submit(ctx, action.Proposal{
			IdempotencyKey: "reply:alt-merge:" + ev.ID,
			ThreadID:       ev.ThreadID,
			Channel:        event.ChannelDM,
			ActorID:        selfID,
			AddresseeID:    "82001",
			ReplyToEventID: ev.ID,
			Text:           "重复尝试",
		})
		if err != nil {
			t.Fatal(err)
		}
		if dup.Status != action.StatusDead || dup.FailureCode != "dm_already_replied" {
			t.Fatalf("同条入站私信二次投递必须以 dm_already_replied 终止：%+v", dup)
		}
		if spy.SentCount() != 1 {
			t.Fatalf("同一条入站私信严禁发送两次，实际发送 %d 次", spy.SentCount())
		}
	})

	t.Run("old_waiting_approval_retry_wait_restart_and_unknown_do_not_misfire", func(t *testing.T) {
		now := baseNow
		clock := func() time.Time { return now }
		backend := inmem.New()
		backend.DB.SetNow(clock)
		backend.Now = clock

		// 1) 待审批私信超过 5 分钟后人工审批 -> 必须在发前被拦死，零发送。
		spy := &spyDMChannel{}
		a, err := NewDemo(ctx, DemoOptions{
			SelfID: selfID, SelfName: "鱼", Backend: backend,
			Now: clock, Script: llm.RuleReplier(nil, "待审回复"),
			AutoApproveDM: false, ActionSender: spy,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer a.Close(ctx)

		evWait := event.MarkDMInboundEligible(event.Event{
			ID: "dm:" + selfID + ":83001:301", ThreadID: "dm:" + selfID + ":83001",
			ActorID: "83001", ActorName: "待审甲", Text: "请审批这条私信？",
			OccurredAt: now.Add(-10 * time.Second), ReceivedAt: now,
		}, selfID, "83001", "301")
		if _, err := a.Ingest(ctx, evWait); err != nil {
			t.Fatal(err)
		}
		_ = a.Room.Wait(ctx, evWait.ThreadID)
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		waiting, err := backend.Actions.ListActions(ctx, action.StatusWaitingApproval, 10)
		if err != nil || len(waiting) != 1 {
			t.Fatalf("应有 1 条待审私信：%+v %v", waiting, err)
		}

		// 推进时钟越过 5 分钟窗口后点击批准 -> 绝不能真正外发！
		now = now.Add(6 * time.Minute)
		approved, _, err := a.Operator.Approve(ctx, waiting[0].ID, "owner", "迟到批准")
		if err != nil {
			t.Fatal(err)
		}
		if approved.Status != action.StatusDead || approved.FailureCode != "stale_dm_before_send" {
			t.Fatalf("超期旧待审审批时必须拦截终止：%+v", approved)
		}
		if spy.SentCount() != 0 {
			t.Fatalf("超期旧待审不应触发平台发送：sent=%d", spy.SentCount())
		}

		// 2) 重启恢复清理陈旧待审（sweepStaleDMApprovals）。
		evWait2 := event.MarkDMInboundEligible(event.Event{
			ID: "dm:" + selfID + ":83002:302", ThreadID: "dm:" + selfID + ":83002",
			ActorID: "83002", ActorName: "待审乙", Text: "另一条待审？",
			OccurredAt: now.Add(-10 * time.Second), ReceivedAt: now,
		}, selfID, "83002", "302")
		if _, err := a.Ingest(ctx, evWait2); err != nil {
			t.Fatal(err)
		}
		_ = a.Room.Wait(ctx, evWait2.ThreadID)
		if _, err := a.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		waiting2, _ := backend.Actions.ListActions(ctx, action.StatusWaitingApproval, 10)
		if len(waiting2) != 1 {
			t.Fatalf("应生成第二条待审私信：%+v", waiting2)
		}
		now = now.Add(6 * time.Minute)
		a.sweepStaleDMApprovals(ctx)
		afterSweep, _ := backend.Actions.Get(ctx, waiting2[0].ID)
		if afterSweep.Status != action.StatusRejected {
			t.Fatalf("启动恢复应自动收口超期旧待审：%+v", afterSweep)
		}

		// 3) 可重试失败（retry_wait）过期后再 Resume -> 绝不补发。
		evRetry := event.MarkDMInboundEligible(event.Event{
			ID: "dm:" + selfID + ":83003:303", ThreadID: "dm:" + selfID + ":83003",
			ActorID: "83003", ActorName: "重试丙", Text: "会先限频的私信？",
			OccurredAt: now.Add(-10 * time.Second), ReceivedAt: now,
		}, selfID, "83003", "303")
		_, _ = backend.EventLog.Append(ctx, evRetry)
		spy.mu.Lock()
		spy.sendFn = func(action.Action) (action.Receipt, error) {
			return action.Receipt{}, &action.Error{Code: "rate_limit", Retryable: true}
		}
		spy.mu.Unlock()

		aAuto, err := NewDemo(ctx, DemoOptions{
			SelfID: selfID, SelfName: "鱼", Backend: backend,
			Now: clock, Script: llm.RuleReplier(nil, "自动回复"),
			AutoApproveDM: true, ActionSender: spy,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer aAuto.Close(ctx)
		actRetry, err := aAuto.Dispatcher.Submit(ctx, action.Proposal{
			IdempotencyKey: "dm-reply:" + selfID + ":83003:303",
			ThreadID:       evRetry.ThreadID, Channel: event.ChannelDM,
			ActorID: selfID, AddresseeID: "83003", ReplyToEventID: evRetry.ID, Text: "首次触发限频",
		})
		if err != nil || actRetry.Status != action.StatusRetryWait {
			t.Fatalf("限频应进入 retry_wait：%+v %v", actRetry, err)
		}
		sentAfterFirstAttempt := spy.SentCount()
		// 越过 5 分钟窗口后恢复重放 -> 必须拦在发前，不再调用发送器。
		now = now.Add(6 * time.Minute)
		spy.mu.Lock()
		spy.sendFn = nil
		spy.mu.Unlock()
		resumed, err := aAuto.Dispatcher.Resume(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(resumed) != 1 || resumed[0].Status != action.StatusDead || resumed[0].FailureCode != "stale_dm_before_send" {
			t.Fatalf("超期 retry_wait 恢复后必须拦截终止：%+v", resumed)
		}
		if spy.SentCount() != sentAfterFirstAttempt {
			t.Fatalf("超期 retry_wait 恢复不应再次调用平台发送：before=%d after=%d", sentAfterFirstAttempt, spy.SentCount())
		}

		// 4) 平台结果不明（unknown）后重启恢复 -> 只 Verify 不重发；同条入站再次提交也禁止重发。
		evUnk := event.MarkDMInboundEligible(event.Event{
			ID: "dm:" + selfID + ":83004:304", ThreadID: "dm:" + selfID + ":83004",
			ActorID: "83004", ActorName: "未知丁", Text: "平台结果不明的私信",
			OccurredAt: now.Add(-10 * time.Second), ReceivedAt: now,
		}, selfID, "83004", "304")
		_, _ = backend.EventLog.Append(ctx, evUnk)
		spy.mu.Lock()
		spy.sendFn = func(action.Action) (action.Receipt, error) {
			return action.Receipt{}, &action.Error{Code: "unconfirmed", Unknown: true}
		}
		spy.mu.Unlock()
		actUnk, err := aAuto.Dispatcher.Submit(ctx, action.Proposal{
			IdempotencyKey: "dm-reply:" + selfID + ":83004:304",
			ThreadID:       evUnk.ThreadID, Channel: event.ChannelDM,
			ActorID: selfID, AddresseeID: "83004", ReplyToEventID: evUnk.ID, Text: "可能已发",
		})
		if err != nil || actUnk.Status != action.StatusUnknown {
			t.Fatalf("未确认回执应进入 unknown：%+v %v", actUnk, err)
		}
		sentBeforeResume := spy.SentCount()
		spy.mu.Lock()
		spy.sendFn = nil
		spy.mu.Unlock()
		if _, err := aAuto.Dispatcher.Resume(ctx); err != nil {
			t.Fatal(err)
		}
		if spy.SentCount() != sentBeforeResume || spy.verifies == 0 {
			t.Fatalf("unknown 恢复只能只读 Verify，绝不能自动重发：sent=%d→%d verifies=%d", sentBeforeResume, spy.SentCount(), spy.verifies)
		}
		dupUnk, err := aAuto.Dispatcher.Submit(ctx, action.Proposal{
			IdempotencyKey: "reply:alt-unk:" + evUnk.ID,
			ThreadID:       evUnk.ThreadID, Channel: event.ChannelDM,
			ActorID: selfID, AddresseeID: "83004", ReplyToEventID: evUnk.ID, Text: "不要重发",
		})
		if err != nil || dupUnk.Status != action.StatusUnknown || dupUnk.FailureCode != "dm_reply_uncertain" {
			t.Fatalf("前次结果不明时同条入站严禁重发：%+v %v", dupUnk, err)
		}
		if spy.SentCount() != sentBeforeResume {
			t.Fatalf("前次结果不明时绝不能再调用平台发送")
		}
	})

	t.Run("account_mismatch_blocked_before_send", func(t *testing.T) {
		spy := &spyDMChannel{}
		backend := inmem.New()
		router := newChannelRouterWithLedger([]channel.Channel{spy}, backend.EventLog, backend.Actions, "2000", func() time.Time { return baseNow })
		ev := event.MarkDMInboundEligible(event.Event{
			ID: "dm:1001:84001:401", ThreadID: "dm:1001:84001",
			ActorID: "84001", Text: "发给旧账号的私信",
			OccurredAt: baseNow.Add(-20 * time.Second), ReceivedAt: baseNow,
		}, "1001", "84001", "401")
		_, _ = backend.EventLog.Append(ctx, ev)
		_, err := router.Send(ctx, action.Action{Proposal: action.Proposal{
			ID: "act-switch", Channel: event.ChannelDM, ThreadID: ev.ThreadID,
			AddresseeID: "84001", ReplyToEventID: ev.ID, Text: "不应发错号",
		}})
		var aerr *action.Error
		if !errors.As(err, &aerr) || aerr.Code != "dm_account_mismatch" || !aerr.Permanent || spy.SentCount() != 0 {
			t.Fatalf("换号后旧账号待发私信必须永久拦截：err=%v sent=%d", err, spy.SentCount())
		}
	})
}

func TestPostgresDMSafetyHistoryBaselineAndAtMostOnce(t *testing.T) {
	if os.Getenv("FISH_REFACTOR_DSN") == "" {
		t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 私信止血回归")
	}
	ctx := context.Background()
	cfg := postgresTestConfig(t)
	cfg.Identity.SelfID = "3747574135655903"
	cfg.Channels.DM.SelfID = "3747574135655903"
	cfg.Action.AutoApproveDM = true
	a, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	now := time.Now().UTC()
	nonce := now.Format("150405.000000000")
	recv := cfg.Identity.SelfID
	peer := "990" + now.Format("150405")
	threadID := "dm:" + recv + ":" + peer

	// 1) 2 分钟前的 backfill 历史私信、缺时间戳私信与已读私信 -> 均落库留史，零投递。
	for _, ev := range []event.Event{
		event.AttachDMProvenance(event.Event{
			ID: "dm:" + recv + ":" + peer + ":bf-" + nonce, Source: "bilibili-dm", Channel: event.ChannelDM,
			ThreadID: threadID, ActorID: peer, ActorName: "测试", Kind: event.KindMessage,
			Scope: event.ScopeUserPrivate, Text: "2分钟前的回填历史消息？",
			OccurredAt: now.Add(-2 * time.Minute), ReceivedAt: now,
		}, event.DMProvenance{
			RecvActor: recv, PeerID: peer, MsgKey: "bf-" + nonce,
			CollectMode: event.DMCollectModeBackfill, CollectSource: event.DMCollectSourceSessionMsgs,
			TimeTrust: event.DMTimeTrustPlatform, PlatformAt: now.Add(-2 * time.Minute).Format(time.RFC3339),
			AlreadyRead: "false", PostBaseline: "false",
		}),
		event.AttachDMProvenance(event.Event{
			ID: "dm:" + recv + ":" + peer + ":notime-" + nonce, Source: "bilibili-dm", Channel: event.ChannelDM,
			ThreadID: threadID, ActorID: peer, ActorName: "测试", Kind: event.KindMessage,
			Scope: event.ScopeUserPrivate, Text: "缺时间戳的历史消息？",
			OccurredAt: time.Time{}, ReceivedAt: now,
		}, event.DMProvenance{
			RecvActor: recv, PeerID: peer, MsgKey: "notime-" + nonce,
			CollectMode: event.DMCollectModePoll, CollectSource: event.DMCollectSourceSessionMsgs,
			TimeTrust: event.DMTimeTrustMissing, AlreadyRead: "false", PostBaseline: "false",
		}),
		event.AttachDMProvenance(event.Event{
			ID: "dm:" + recv + ":" + peer + ":read-" + nonce, Source: "bilibili-dm", Channel: event.ChannelDM,
			ThreadID: threadID, ActorID: peer, ActorName: "测试", Kind: event.KindMessage,
			Scope: event.ScopeUserPrivate, Text: "已读消息？",
			OccurredAt: now.Add(-15 * time.Second), ReceivedAt: now,
		}, event.DMProvenance{
			RecvActor: recv, PeerID: peer, MsgKey: "read-" + nonce,
			CollectMode: event.DMCollectModePoll, CollectSource: event.DMCollectSourceSessionMsgs,
			TimeTrust: event.DMTimeTrustPlatform, PlatformAt: now.Add(-15 * time.Second).Format(time.RFC3339),
			AlreadyRead: "true", PostBaseline: "false",
		}),
	} {
		if _, err := a.Ingest(ctx, ev); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Room.Wait(ctx, threadID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	// 确认缺时间戳事件在 PG 中读回仍保留零值与 time_trust=missing。
	noTimeSaved, err := a.Stores.Events.Get(ctx, "dm:"+recv+":"+peer+":notime-"+nonce)
	if err != nil {
		t.Fatal(err)
	}
	var noTimeMeta map[string]string
	_ = json.Unmarshal(noTimeSaved.Payload, &noTimeMeta)
	if !noTimeSaved.OccurredAt.IsZero() || noTimeMeta["time_trust"] != event.DMTimeTrustMissing {
		t.Fatalf("PG 应保留缺时间私信的零时间与 time_trust=missing：at=%v meta=%v", noTimeSaved.OccurredAt, noTimeMeta)
	}
	lookup := a.Stores.Actions.(action.DMReplyLookup)
	if existing, err := lookup.ListDMRepliesByTarget(ctx, "dm:"+recv+":"+peer+":bf-"+nonce, ""); err != nil || len(existing) != 0 {
		t.Fatalf("PG 中 backfill 历史私信不应产生动作：%+v %v", existing, err)
	}

	// 2) 合法基线后新入站 -> 模拟投递恰好一次，二次不同幂等键提交被 dm_already_replied 拦死。
	freshKey := "fresh-" + nonce
	freshEv := event.MarkDMInboundEligible(event.Event{
		ID: "dm:" + recv + ":" + peer + ":" + freshKey, ThreadID: threadID,
		ActorID: peer, ActorName: "测试", Text: "刚发的新私信？",
		OccurredAt: now.Add(-10 * time.Second), ReceivedAt: now,
	}, recv, peer, freshKey)
	if _, err := a.Ingest(ctx, freshEv); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, threadID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	canonicalKey, _ := event.DMReplyIdempotencyKey(freshEv)
	acked, err := a.Stores.Actions.GetByKey(ctx, canonicalKey)
	if err != nil || acked.Status != action.StatusAcked {
		t.Fatalf("PG 合法新私信应按规范键确认一次：%+v %v", acked, err)
	}
	dup, err := a.Dispatcher.Submit(ctx, action.Proposal{
		IdempotencyKey: "reply:pg-dup:" + freshKey, ThreadID: threadID,
		Channel: event.ChannelDM, ActorID: recv, AddresseeID: peer,
		ReplyToEventID: freshEv.ID, Text: "不允许重复发",
	})
	if err != nil || dup.Status != action.StatusDead || dup.FailureCode != "dm_already_replied" {
		t.Fatalf("PG 同条入站二次投递必须拦截为 dm_already_replied：%+v %v", dup, err)
	}
	_ = attention.DMReplyWindow
}

// TestDMUnknownReadStatusNeverCallsSender 验证 Codex 独立复验场景：
// 1. 来源证明缺少 already_read/read_status 字段，或显式为 read_status=unknown 时，不得生成回复也不得调用发送器；
// 2. 具备明确单条未读证据（read_status=unread / already_read=false）的新私信仍仅成功回复一次。
func TestDMUnknownReadStatusNeverCallsSender(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 11, 29, 14, 40, 0, 0, time.UTC)
	const selfID = "3747574135655903"

	spy := &spyDMChannel{}
	a, err := NewDemo(ctx, DemoOptions{
		SelfID: selfID, SelfName: "鱼",
		Now: func() time.Time { return now }, Script: llm.RuleReplier(nil, "你好呀"),
		AutoApproveDM: true, ActionSender: spy,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)

	// 1) 缺 already_read/read_status 字段的合成私信入站：必须 fail-closed 拦截，假发送器 0 调用。
	missingReadEv := event.AttachDMProvenance(event.Event{
		ID: "dm:" + selfID + ":88001:mk-missing-read", Source: "bilibili-dm", Channel: event.ChannelDM,
		ThreadID: "dm:" + selfID + ":88001", ActorID: "88001", ActorName: "未知未读甲",
		Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "缺已读字段的新消息？",
		OccurredAt: now.Add(-10 * time.Second), ReceivedAt: now,
	}, event.DMProvenance{
		RecvActor: selfID, PeerID: "88001", MsgKey: "mk-missing-read",
		CollectMode: event.DMCollectModePoll, CollectSource: event.DMCollectSourceSessionMsgs,
		TimeTrust: event.DMTimeTrustPlatform, PlatformAt: now.Add(-10 * time.Second).Format(time.RFC3339),
		PostBaseline: "true",
		// 故意省略 ReadStatus 与 AlreadyRead
	})
	if ok, reason := event.CheckDMReplyEligibility(missingReadEv, now, attention.DMReplyWindow); ok || reason != "dm_read_status_unknown" {
		t.Fatalf("缺已读字段必须被判定为 dm_read_status_unknown，实际 ok=%v reason=%s", ok, reason)
	}
	unknownReadEv := event.AttachDMProvenance(event.Event{
		ID: "dm:" + selfID + ":88002:mk-unknown-read", Source: "bilibili-dm", Channel: event.ChannelDM,
		ThreadID: "dm:" + selfID + ":88002", ActorID: "88002", ActorName: "未知未读乙",
		Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "会话级计数无法绑定单条？",
		OccurredAt: now.Add(-8 * time.Second), ReceivedAt: now,
	}, event.DMProvenance{
		RecvActor: selfID, PeerID: "88002", MsgKey: "mk-unknown-read",
		CollectMode: event.DMCollectModePoll, CollectSource: event.DMCollectSourceSessionMsgs,
		TimeTrust: event.DMTimeTrustPlatform, PlatformAt: now.Add(-8 * time.Second).Format(time.RFC3339),
		ReadStatus: event.DMReadStatusUnknown, AlreadyRead: "unknown", PostBaseline: "true",
	})

	for _, ev := range []event.Event{missingReadEv, unknownReadEv} {
		if _, err := a.Ingest(ctx, ev); err != nil {
			t.Fatal(err)
		}
		if err := a.Room.Wait(ctx, ev.ThreadID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy.SentCount() != 0 {
		t.Fatalf("已读状态未知或缺失字段绝不得调用发送器，实际发送 %d 次", spy.SentCount())
	}
	// 即使绕过注意力直接提交动作，发送前守卫也必须拦死。
	blocked, err := a.Dispatcher.Submit(ctx, action.Proposal{
		IdempotencyKey: "dm-reply:" + selfID + ":88001:mk-missing-read",
		ThreadID:       missingReadEv.ThreadID, Channel: event.ChannelDM,
		ActorID: selfID, AddresseeID: "88001", ReplyToEventID: missingReadEv.ID, Text: "试图绕过",
	})
	if err != nil || blocked.Status != action.StatusDead || spy.SentCount() != 0 {
		t.Fatalf("发送前守卫必须拦截缺已读字段的私信：status=%s err=%s sent=%d", blocked.Status, blocked.LastError, spy.SentCount())
	}
	// 直连正式路由器也必须在最终发送前拦死缺已读字段与 unknown 状态的私信。
	router := newChannelRouterWithLedger([]channel.Channel{spy}, a.Stores.Events, a.Stores.Actions, selfID, func() time.Time { return now })
	for _, ev := range []event.Event{missingReadEv, unknownReadEv} {
		_, rerr := router.Send(ctx, action.Action{Proposal: action.Proposal{
			ID: "direct-" + ev.ID, IdempotencyKey: "direct-" + ev.ID,
			ThreadID: ev.ThreadID, Channel: event.ChannelDM,
			ActorID: selfID, AddresseeID: ev.ActorID, ReplyToEventID: ev.ID, Text: "试图直发",
		}})
		var aerr *action.Error
		if !errors.As(rerr, &aerr) || aerr.Code != "dm_ineligible_before_send:dm_read_status_unknown" || !aerr.Permanent || spy.SentCount() != 0 {
			t.Fatalf("最终发送前路由器必须拦截未读状态不明私信：err=%v sent=%d", rerr, spy.SentCount())
		}
	}

	// 2) 明确单条未读（read_status=unread, already_read=false）的新私信：仅成功回复一次。
	freshEv := event.MarkDMInboundEligible(event.Event{
		ID: "dm:" + selfID + ":88003:mk-unread-1", ThreadID: "dm:" + selfID + ":88003",
		ActorID: "88003", ActorName: "明确未读丙", Text: "明确未读的新消息你好！",
		OccurredAt: now.Add(-5 * time.Second), ReceivedAt: now,
	}, selfID, "88003", "mk-unread-1")
	if _, err := a.Ingest(ctx, freshEv); err != nil {
		t.Fatal(err)
	}
	if err := a.Room.Wait(ctx, freshEv.ThreadID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if spy.SentCount() != 1 {
		t.Fatalf("明确未读新私信应恰好发送 1 次，实际 %d", spy.SentCount())
	}
	dup, err := a.Dispatcher.Submit(ctx, action.Proposal{
		IdempotencyKey: "reply:dup:88003:mk-unread-1",
		ThreadID:       freshEv.ThreadID, Channel: event.ChannelDM,
		ActorID: selfID, AddresseeID: "88003", ReplyToEventID: freshEv.ID, Text: "不得二次发送",
	})
	if err != nil || dup.Status != action.StatusDead || dup.FailureCode != "dm_already_replied" || spy.SentCount() != 1 {
		t.Fatalf("明确未读新私信二次提交必须被 dm_already_replied 拦截：status=%s code=%s sent=%d", dup.Status, dup.FailureCode, spy.SentCount())
	}
}
