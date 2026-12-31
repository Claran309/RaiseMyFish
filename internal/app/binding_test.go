package app

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type bindingSender struct{ last string }

func (s *bindingSender) Send(_ context.Context, a action.Action) (action.Receipt, error) {
	s.last = a.Text
	return action.Receipt{ActionID: a.ID, PlatformMsgID: "synthetic-" + a.ID, Verified: true, Evidence: "platform_ack", ReceivedAt: time.Now()}, nil
}
func (s *bindingSender) Verify(context.Context, action.Action) (action.Receipt, error) {
	return action.Receipt{}, nil
}

func TestBindingIngress(t *testing.T) {
	ctx := t.Context()
	spy := &bindingSender{}
	a, err := NewDemo(ctx, DemoOptions{ActionSender: spy, AutoApproveDM: true})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	now := time.Now().UTC()
	e := event.Event{Channel: event.ChannelQQ, ActorID: "21", Source: "onebot", ThreadID: "qq:bot:private:21", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, OccurredAt: now, ReceivedAt: now, ID: "issue", Text: "/bind 42"}
	ingest := func(e event.Event) {
		t.Helper()
		_, err := a.Ingest(ctx, e)
		shadowCheck(t, err)
	}
	issue := func() string {
		t.Helper()
		ingest(e)
		fields := strings.Fields(spy.last)
		if len(fields) == 0 || len(fields[0]) != 8 {
			t.Fatal("未下发")
		}
		act, err := a.Stores.Actions.GetByKey(ctx, "binding:"+e.ID)
		shadowCheck(t, err)
		raw, err := json.Marshal(act)
		shadowCheck(t, err)
		if strings.Contains(string(raw), fields[0]) {
			t.Fatal("动作明文")
		}
		return fields[0]
	}
	code := issue()
	leak := e
	leak.ID = "exposed"
	leak.ThreadID = "qq:group:g"
	leak.Scope = event.ScopeRoom
	leak.Text = "泄露" + code + "尾"
	ingest(leak)
	if !strings.Contains(spy.last, "作废") {
		t.Fatal("未告警")
	}
	leak.Channel = event.ChannelLive
	leak.ThreadID = "live:fixture"
	leak.Source = "bilibili-live"
	leak.Scope = event.ScopePublic
	leak.ID = "exposed-again"
	ingest(leak)
	hidden, err := a.Stores.Events.Get(ctx, leak.ID)
	shadowCheck(t, err)
	if strings.Contains(hidden.Text, code) {
		t.Fatal("重复曝光未脱敏")
	}
	verify := func(id string) {
		dm := event.Event{ID: id, Channel: event.ChannelDM, ActorID: "42", Source: "bilibili-dm", ThreadID: "dm:fish:42", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, OccurredAt: now, ReceivedAt: now, Text: "/verify " + code}
		ingest(event.MarkDMInboundEligible(dm, "fish", "42", id))
		stored, err := a.Stores.Events.Get(ctx, id)
		shadowCheck(t, err)
		raw, err := json.Marshal(stored)
		shadowCheck(t, err)
		if strings.Contains(string(raw), code) {
			t.Fatal("明文落库")
		}
	}
	verify("fail")
	if strings.Contains(spy.last, "已绑定") {
		t.Fatal("泄露码生效")
	}
	e.ID = "second"
	code = issue()
	verify("ok")
	if !strings.Contains(spy.last, "已绑定") {
		t.Fatal("未绑定")
	}
}

func TestQQRetrievalPG(t *testing.T) {
	ctx, db, s := shadowDB(t)
	w := shadowWorker(s)
	acc := p.Account{Channel: event.ChannelQQ, ExternalUserID: "peer"}
	now := time.Now().UTC()
	ids := map[string]string{"私聊读书": "qq:bot:direct", "群聊喝水": "qq:bot:group"}
	for _, group := range []bool{false, true} {
		thread, scope, body := "qq:bot:private:peer", event.ScopeUserPrivate, "私聊读书"
		if group {
			thread, scope, body = "qq:group:g", event.ScopeRoom, "群聊喝水"
		}
		_, err := db.Events.Append(ctx, event.Event{ID: ids[body], Source: "onebot", ThreadID: thread, ActorID: acc.ExternalUserID, Channel: acc.Channel, Text: body, Kind: event.KindMessage, Scope: scope, OccurredAt: now})
		shadowCheck(t, err)
		shadowCheck(t, w.Step(ctx))
	}
	v, err := s.ResolveOrCreate(ctx, acc)
	shadowCheck(t, err)
	tools := buildTools(toolDeps{Stores: Stores{Experiences: s}, Now: time.Now})
	search := func(thread, word string, want bool) {
		t.Helper()
		scope := toolruntime.Scope{ActorID: acc.ExternalUserID, ThreadID: thread, ContextRequest: cc.Request{Now: now, ThreadID: thread, Audience: event.Audience{ActorID: acc.ExternalUserID, Channel: acc.Channel, ThreadID: thread, Private: true}}}
		count := 0
		for _, tool := range tools {
			if tool.Name != "recall_experiences" && tool.Name != "search_commitments" {
				continue
			}
			count++
			out, err := tool.Run(ctx, `{"query":"`+word+`"}`, scope)
			shadowCheck(t, err)
			if strings.Contains(out.Summary, word) != want {
				t.Fatalf("%s %s %s want %v", tool.Name, thread, word, want)
			}
		}
		if count != 2 {
			t.Fatal("检索工具缺失")
		}
	}
	search("qq:bot:private:peer", "读书", false)
	v, err = s.Bind(ctx, p.Change{Account: acc, Version: v.Version, Operator: p.OwnerID, At: now, Reason: "测试"}, v.PersonID, true)
	shadowCheck(t, err)
	for _, body := range []string{"私聊读书", "群聊喝水"} {
		e, err := s.Experience(ctx, ids[body], p.Audience{Account: acc, ThreadID: "qq:group:g", PersonID: v.PersonID, IsPrivate: true, AllowPrivateChannel: true})
		if body == "私聊读书" {
			if err == nil {
				t.Fatal("群可读私聊")
			}
			e, err = s.Experience(ctx, ids[body], p.Audience{Account: acc, PersonID: v.PersonID, IsPrivate: true, AllowPrivateChannel: true})
		}
		shadowCheck(t, err)
		_, err = s.PutCommitment(ctx, c.CommitmentInput{Origin: c.OriginOf(e), Debtor: "agent", Creditor: "user", ActionSummary: body, IdempotencyKey: body, CapabilityTag: "conversation", Final: true})
		shadowCheck(t, err)
	}
	search("qq:group:g", "喝水", true)
	search("qq:group:other", "喝水", false)
	search("qq:group:g", "读书", false)
	search("qq:bot:private:peer", "读书", true)
}

type failBindingSender struct {
	bindingSender
	failure error
	calls   int
}

func (s *failBindingSender) Send(ctx context.Context, a action.Action) (action.Receipt, error) {
	s.calls++
	if s.calls == 1 {
		return action.Receipt{}, s.failure
	}
	return s.bindingSender.Send(ctx, a)
}
func bindingDM(id, target string, now time.Time) event.Event {
	dm := event.Event{ID: id, Channel: event.ChannelDM, ActorID: "42", Source: "bilibili-dm", ThreadID: "dm:fish:42", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, OccurredAt: now, ReceivedAt: now, Text: "/bind " + target}
	return event.MarkDMInboundEligible(dm, "fish", "42", id)
}

type bindingRateLimit struct{}

func (bindingRateLimit) Error() string     { return "限流" }
func (bindingRateLimit) ErrorCode() string { return "rate_limit" }

func TestBindingDelivery(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
		status  action.Status
	}{
		{"429", bindingRateLimit{}, action.StatusRetryWait},
		{"retry", &action.Error{Retryable: true}, action.StatusRetryWait},
		{"unknown", &action.Error{Unknown: true}, action.StatusUnknown},
		{"dead", &action.Error{Permanent: true}, action.StatusDead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC()
			spy := &failBindingSender{failure: tc.failure}
			a, err := NewDemo(ctx, DemoOptions{ActionSender: spy, AutoApproveDM: true, Now: func() time.Time { return now }})
			shadowCheck(t, err)
			defer func() { shadowCheck(t, a.Close(ctx)) }()
			e := bindingDM("issue", "21", now)
			_, err = a.Ingest(ctx, e)
			shadowCheck(t, err)
			key, _ := event.DMReplyIdempotencyKey(e)
			act, err := a.Stores.Actions.GetByKey(ctx, key)
			shadowCheck(t, err)
			if act.Status != tc.status {
				t.Fatal(act.Status)
			}
			if tc.status == action.StatusRetryWait {
				now = now.Add(time.Minute)
				next, err := a.Dispatcher.Submit(ctx, act.Proposal)
				shadowCheck(t, err)
				fields := strings.Fields(spy.last)
				if !next.Said() || spy.calls != 2 || len(fields) == 0 || len(fields[0]) != 8 {
					t.Fatalf("重试未发码 %s %d", next.Status, spy.calls)
				}
				return
			}
			rec, err := a.Stores.Continuity.GetInboundReply(ctx, e.ID)
			shadowCheck(t, err)
			if rec.Status == channel.InboundPendingReply {
				t.Fatal("投递失败仍待回复")
			}
			if tc.status == action.StatusUnknown {
				_, err = a.Dispatcher.Submit(ctx, act.Proposal)
				shadowCheck(t, err)
				result, err := a.Stores.Experiences.(p.ChallengeStore).ApplyChallenge(ctx, bindRequest(e, "21", "check"))
				shadowCheck(t, err)
				if result != p.Denied {
					t.Fatal("未知结果误撤销挑战")
				}
				if spy.calls != 1 {
					t.Fatal("未知结果重发")
				}
			}
		})
	}
}
func TestBindingRefusal(t *testing.T) {
	ctx := t.Context()
	spy := &bindingSender{}
	a, err := NewDemo(ctx, DemoOptions{ActionSender: spy, AutoApproveDM: true})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	now := time.Now().UTC()
	_, err = a.Ingest(ctx, bindingDM("first", "21", now))
	shadowCheck(t, err)
	spy.last = ""
	_, err = a.Ingest(ctx, bindingDM("second", "22", now))
	shadowCheck(t, err)
	_, found, err := a.Stores.Experiences.(c.IdentityReader).LookupIdentity(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: "22"})
	shadowCheck(t, err)
	rec, err := a.Stores.Continuity.GetInboundReply(ctx, "second")
	shadowCheck(t, err)
	if found || rec.Status != channel.InboundRepliedAuto || !strings.Contains(spy.last, "无法") {
		t.Fatalf("拒绝产生孤户=%v，状态=%s，提示=%t", found, rec.Status, spy.last != "")
	}
}

func TestBindingApprovalFailure(t *testing.T) {
	for _, reject := range []bool{true, false} {
		ctx := t.Context()
		spy := &failBindingSender{failure: &action.Error{Permanent: true}}
		a, err := NewDemo(ctx, DemoOptions{ActionSender: spy, AutoApproveDM: false})
		shadowCheck(t, err)
		e := bindingDM("approval", "21", time.Now().UTC())
		_, err = a.Ingest(ctx, e)
		shadowCheck(t, err)
		key, _ := event.DMReplyIdempotencyKey(e)
		act, err := a.Stores.Actions.GetByKey(ctx, key)
		shadowCheck(t, err)
		if reject {
			_, _, err = a.Operator.Reject(ctx, act.ID, "operator", "测试")
		} else {
			_, _, err = a.Operator.Approve(ctx, act.ID, "operator", "测试")
		}
		shadowCheck(t, err)
		rec, err := a.Stores.Continuity.GetInboundReply(ctx, e.ID)
		shadowCheck(t, err)
		if rec.Status == channel.InboundPendingReply {
			t.Errorf("审批后仍待回复 reject=%t", reject)
		}
		shadowCheck(t, a.Close(ctx))
	}
}

func TestA2OwnerTrustIngress(t *testing.T) {
	ctx := t.Context()
	a, err := NewDemo(ctx, DemoOptions{SelfID: "fish", OwnerIDs: []string{"42"}})
	shadowCheck(t, err)
	defer func() { shadowCheck(t, a.Close(ctx)) }()
	now := time.Now().UTC()
	qq := event.Event{ID: "owner-qq", Channel: event.ChannelQQ, ActorID: "42", Source: "onebot", ThreadID: "qq:bot:private:42", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, Text: "你好", OccurredAt: now, ReceivedAt: now}
	dm := event.MarkDMInboundEligible(event.Event{ID: "owner-dm", Channel: event.ChannelDM, ActorID: "42", Source: "bilibili-dm", ThreadID: "dm:fish:42", Scope: event.ScopeUserPrivate, Kind: event.KindMessage, Text: "你好", OccurredAt: now, ReceivedAt: now}, "fish", "42", "101")
	for _, e := range []event.Event{qq, dm} {
		_, handled, err := a.handleBinding(ctx, e)
		if err != nil || handled {
			t.Fatal(handled, err)
		}
		id, ok, err := a.Stores.Experiences.(c.IdentityReader).LookupIdentity(ctx, p.Account{Channel: e.Channel, ExternalUserID: e.ActorID})
		if err != nil || !ok || !id.AllowPrivateChannel {
			t.Fatal(e.Channel, ok, id, err)
		}
	}
}

func TestQQOwnerTrustOverride(t *testing.T) {
	a, err := NewDemo(t.Context(), DemoOptions{SelfID: "fish", OwnerIDs: []string{"bili-owner"}})
	shadowCheck(t, err)
	defer a.Close(t.Context())
	a.Config.Channels.QQ.OwnerIDs = []string{"qq-owner"}
	for _, actor := range []string{"bili-owner", "qq-owner"} {
		e := event.Event{ID: "fixture-" + actor, Channel: event.ChannelQQ, ActorID: actor, Source: "onebot", ThreadID: "qq:bot:private:" + actor, Scope: event.ScopeUserPrivate, Kind: event.KindMessage, Text: "测试"}
		_, _, err := a.handleBinding(t.Context(), e)
		shadowCheck(t, err)
		id, ok, err := a.Stores.Experiences.(c.IdentityReader).LookupIdentity(t.Context(), p.Account{Channel: e.Channel, ExternalUserID: actor})
		if err != nil || !ok || id.AllowPrivateChannel != (actor == "qq-owner") {
			t.Fatal(ok, id.AllowPrivateChannel, err)
		}
	}
}

func TestW1NicknameDenial(t *testing.T) {
	ctx := t.Context()
	a, err := NewDemo(ctx, DemoOptions{SelfID: "bot"})
	shadowCheck(t, err)
	defer a.Close(ctx)
	e := event.Event{ActorID: "peer", ActorName: "合成同名", Channel: event.ChannelQQ, Scope: event.ScopeRoom, Kind: event.KindMessage, ThreadID: "qq:bot:group:synthetic", Text: "不是我做的"}
	_, err = a.Stores.Events.Append(ctx, event.Event{ActorID: "other", ActorName: e.ActorName, Channel: event.ChannelLive, Scope: event.ScopePublic, Kind: event.KindMessage, ThreadID: "live:fixture", Text: "不应展示"})
	shadowCheck(t, err)
	for _, text := range []string{"不是我做的", "【@我】你认错人了，只是重名！", "又见面了"} {
		e.Text = text
		res, err := a.Ingest(ctx, e)
		shadowCheck(t, err)
		snap, err := a.readSilenceSnapshot(ctx, event.Delivery{Event: res.Event})
		shadowCheck(t, err)
		if strings.Contains(snap.Context, "未验证为同一人") != (text == "不是我做的") || strings.Contains(snap.Context, "不应展示") {
			t.Fatal(snap.Context)
		}
	}
}
