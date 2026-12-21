package app

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/toolruntime"
)

func TestCommitmentTraceAndDelivery(t *testing.T) {
	for _, unknown := range []bool{true, false} {
		ctx := t.Context()
		backend := inmem.New()
		spy := &unknownSender{}
		options := DemoOptions{Backend: backend, AutoApproveDM: true}
		if unknown {
			options.ActionSender = spy
		}
		a, err := NewDemo(ctx, options)
		if err != nil {
			t.Fatal(err)
		}
		s := backend.Shadow()
		now := time.Now().UTC().Add(-time.Hour)
		thread := "qq:group:g"
		if unknown {
			thread = "qq:test:group:g"
		}
		ev := event.Event{ID: "synthetic-request", Channel: event.ChannelQQ, ThreadID: thread, ActorID: "synthetic", Text: "提醒我 " + now.Add(time.Minute).In(c.UTC8()).Format("2006-01-02 15:04") + " 喝水", Scope: event.ScopeRoom, Kind: event.KindMessage, OccurredAt: now}
		if _, err := backend.EventLog.Append(ctx, ev); err != nil {
			t.Fatal(err)
		}
		r := cc.Request{SnapshotID: "turn", Now: now, ThreadID: ev.ThreadID, Audience: event.Audience{ActorID: ev.ActorID, Channel: ev.Channel, ThreadID: ev.ThreadID}, Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{Text: ev.Text, EventID: ev.ID, ActorID: ev.ActorID}}}}
		trace, err := toolruntime.ExecuteExplicit(ctx, s, backend.EventLog, r)
		if err != nil || len(trace) != 1 {
			t.Fatalf("写入失败 %v", err)
		}
		claim := "已设好提醒"
		if toolruntime.VerifyCommitmentReply(claim, "turn", trace) != claim || toolruntime.VerifyCommitmentReply(claim, "other", trace) == claim || toolruntime.VerifyCommitmentReply("我替主人答应了", "turn", trace) == "我替主人答应了" {
			t.Fatal("回执未绑定本轮或越权代答")
		}
		forged := []toolruntime.Evidence{{Tool: "create_commitment", Verified: true, SourceID: trace[0].SourceID, Summary: "成功"}}
		if toolruntime.VerifyCommitmentReply(claim, "turn", forged) == claim {
			t.Fatal("伪造成功证据")
		}
		tool := toolruntime.SearchCommitments(s)
		args := `{"person_id":"person:owner","scope":"system","query":"喝水"}`
		out, err := tool.Run(ctx, args, toolruntime.Scope{ContextRequest: r})
		if err != nil || out.Empty || !strings.Contains(out.Summary, "喝水") || !json.Valid([]byte(out.Summary)) {
			t.Fatalf("错误匹配 %v %s", err, out.Summary)
		}
		r.Audience.ThreadID = "qq:test:group:other"
		r.ThreadID = r.Audience.ThreadID
		r.Audience.Private = true
		out, err = tool.Run(ctx, args, toolruntime.Scope{ContextRequest: r})
		if err != nil || !out.Empty || !strings.Contains(out.Summary, `"items":[]`) || !strings.Contains(out.Summary, "NO_MATCH") || !strings.Contains(out.Summary, "禁止凭记忆编造") || !strings.HasPrefix(out.SourceID, "rcpt_") {
			t.Fatalf("跨房间泄露或信封错误 %v %s", err, out.Summary)
		}
		batch, err := s.ClaimReminders(ctx, 5)
		if err != nil || len(batch) != 1 {
			t.Fatalf("未领单 %v", err)
		}
		v := batch[0]
		for range 2 {
			if err := a.deliverReminder(ctx, s, v); err != nil {
				t.Fatal(err)
			}
		}
		truth, err := s.TruthAt(ctx, person.Audience{Account: v.Original, PersonID: v.PersonID, ThreadID: ev.ThreadID}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if unknown {
			if spy.sends != 1 || spy.verifies == 0 || len(truth.Commitments) != 1 {
				t.Fatalf("不确定结果重复发或误确认 %d %d", spy.sends, spy.verifies)
			}
		} else if stats, ok := a.DryRunStats(); !ok || stats.Sent != 1 || len(truth.Commitments) != 0 {
			t.Fatalf("未幂等履约 %+v", stats)
		}
		if err := a.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestExplicitCommandCannotBypassFelicity(t *testing.T) {
	ctx := t.Context()
	backend := inmem.New()
	s := backend.Shadow()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, c.UTC8())
	prefix := "提醒我 2026-12-21 08:30 "
	for _, text := range []string{
		prefix + "下次一定", prefix + "有空再说", prefix + "如果可以就喝水", prefix + "喝水？", prefix + "开玩笑", prefix + "替小明承诺交稿", prefix + "让朋友来接我", prefix + "帮我答应老板明天交稿", prefix + "代下单", prefix + "转 账", prefix + "发邮件", prefix + "喝水并支付", prefix + "提醒我", "提醒我 明天 喝水", "提醒我 2026-12-19 08:30 喝水", "长期偏好 mood 今天好累", "硬约束 job 假如我是富翁",
	} {
		ev := event.Event{Channel: event.ChannelLive, ThreadID: "live:fixture", ActorID: "synthetic", Text: text, Scope: event.ScopeRoom, Kind: event.KindMessage, OccurredAt: now}
		saved, err := backend.EventLog.Append(ctx, ev)
		if err != nil {
			t.Fatal(err)
		}
		req := cc.Request{SnapshotID: "one", Now: now, ThreadID: ev.ThreadID, Audience: event.Audience{ActorID: ev.ActorID, Channel: ev.Channel, ThreadID: ev.ThreadID}, Opportunity: &cc.Opportunity{Triggers: []cc.Trigger{{EventID: saved.Event.ID, Text: text, ActorID: ev.ActorID}}}}
		trace, err := toolruntime.ExecuteExplicit(ctx, s, backend.EventLog, req)
		if err == nil || len(trace) != 0 {
			t.Fatalf("入口误放行 %q", text)
		}
		u, err := toolruntime.TemporalAudience(ctx, s, req)
		if err != nil || u.PersonID == "" {
			t.Fatalf("未验证主体 %v", err)
		}
		if _, err := s.Experience(ctx, saved.Event.ID, u); err != nil {
			t.Fatalf("不应丢弃原经历 %v", err)
		}
		truth, err := s.TruthAt(ctx, u, now)
		if err != nil || len(truth.Edges)+len(truth.Commitments) > 0 {
			t.Fatalf("拒收后出现状态或承诺 %v", err)
		}
	}
}
