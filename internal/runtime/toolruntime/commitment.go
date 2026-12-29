package toolruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/core/scene"
)

// TemporalAudience 不接受模型参数。私聊同时要求请求、通道、场景和当前绑定授权。
func TemporalAudience(ctx context.Context, s c.IdentityReader, r cc.Request) (person.Audience, error) {
	a := r.Audience
	u := person.Audience{Account: person.Account{Channel: a.Channel, ExternalUserID: a.ActorID}, ThreadID: a.ThreadID}
	if u.ThreadID == "" {
		u.ThreadID = r.ThreadID
	}
	if r.ThreadID != "" && r.ThreadID != u.ThreadID || r.Scene.Channel != "" && r.Scene.Channel != a.Channel || u.ExternalUserID == "" || u.ThreadID == "" {
		return person.Audience{}, nil
	}
	who, ok, err := s.LookupIdentity(ctx, u.Account)
	if !ok || err != nil {
		return u, err
	}
	u.PersonID = who.PersonID
	u.IsPrivate = a.Private && (r.Scene.Kind == "" || r.Scene.Kind == scene.KindDM) && (a.Channel == event.ChannelDM || a.Channel == event.ChannelQQ && !strings.Contains(strings.ToLower(u.ThreadID), ":group:"))
	u.AllowPrivateChannel = u.IsPrivate && who.AllowPrivateChannel
	return u, nil
}

func SearchCommitments(s c.TemporalStore) Tool {
	return Tool{Name: "search_commitments", Description: "查询当前用户的活跃承诺和提醒，仅供查证", Risk: policy.RiskRead, Timeout: DefaultDBToolTimeout, MaxRunes: 8000,
		Parameters: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"additionalProperties":false}`),
		Run: func(ctx context.Context, args string, scope Scope) (Output, error) {
			var input struct{ Query string }
			if args != "" && json.Unmarshal([]byte(args), &input) != nil {
				return Output{}, errors.New("承诺查询参数无效")
			}
			u, err := TemporalAudience(ctx, s, scope.ContextRequest)
			if err != nil {
				return Output{}, err
			}
			at := scope.ContextRequest.Now
			if at.IsZero() {
				at = time.Now()
			}
			t, err := s.TruthAt(ctx, u, at)
			if err != nil {
				return Output{}, err
			}
			items := []map[string]string{}
			for _, v := range t.Commitments {
				if !strings.Contains(strings.ToLower(v.ActionSummary), strings.ToLower(strings.TrimSpace(input.Query))) {
					continue
				}
				item := map[string]string{"action_summary": v.ActionSummary, "debtor": v.Debtor}
				if !v.DueAt.IsZero() {
					item["due_at"] = v.DueAt.In(c.UTC8()).Format(time.RFC3339)
				}
				items = append(items, item)
				if len(items) == 5 {
					break
				}
			}
			receipt := "rcpt_" + id.New("query")
			status, directive := "MATCH", "只能引用查到的活跃承诺，不得声称本轮已新建，用自然口吻转述即可。"
			if len(items) == 0 {
				status = "NO_MATCH"
				directive = "未查到相关活跃承诺。禁止凭记忆编造提醒或承诺；请自然如实回应没查到记录，闲聊时不必机械追问，仅在对方确实想新建提醒时再确认时间与具体动作。"
			}
			b, err := json.Marshal(map[string]any{"status": status, "query_receipt_id": receipt, "matched_count": len(items), "items": items, "policy_directive": directive})
			if err != nil {
				return Output{}, err
			}
			return Output{Summary: string(b), SourceID: receipt, Verified: true, Empty: len(items) == 0}, nil
		}}
}

type TemporalRuntime interface {
	c.TemporalStore
	c.Store
	person.Store
}

// ExecuteExplicit 是可信入站指令端口，模型只读工具目录不暴露写权限。
func ExecuteExplicit(ctx context.Context, s TemporalRuntime, events event.Log, r cc.Request) ([]Evidence, error) {
	if s == nil || events == nil || r.Opportunity == nil || len(r.Opportunity.Triggers) != 1 {
		return nil, nil
	}
	tr := r.Opportunity.Triggers[0]
	text := strings.TrimSpace(tr.Text)
	kind, arg, ok := strings.Cut(text, " ")
	if !ok || kind != "提醒我" && kind != "长期偏好" && kind != "硬约束" && kind != "更正硬约束" {
		return nil, nil
	}
	ev, err := events.Get(ctx, tr.EventID)
	if err != nil {
		return nil, err
	}
	if ev.ID != tr.EventID || ev.Kind != event.KindMessage || ev.ActorID != r.Audience.ActorID || ev.ActorID == r.SelfID || ev.Channel != r.Audience.Channel || ev.ThreadID != r.ThreadID || strings.TrimSpace(ev.Text) != text || ev.OccurredAt.IsZero() {
		return nil, c.ErrConflict
	}
	acc := person.Account{Channel: ev.Channel, ExternalUserID: ev.ActorID}
	who, err := s.ResolveOrCreate(ctx, acc)
	if err != nil {
		return nil, err
	}
	u, err := TemporalAudience(ctx, s, r)
	if err != nil {
		return nil, err
	}
	access := person.Access{Scope: ev.Scope}
	switch ev.Scope {
	case event.ScopeRoom:
		access.Channel = ev.Channel
		access.ThreadID = ev.ThreadID
	case event.ScopeUserPrivate:
		access.OwnerPersonID = who.PersonID
	case event.ScopePublic:
	default:
		return nil, c.ErrConflict
	}
	if u.PersonID != who.PersonID || !person.Visible(access, u) || u.IsPrivate != (ev.Scope == event.ScopeUserPrivate) {
		return nil, c.ErrConflict
	}
	e := c.ExperienceEvent{ID: ev.ID, SourceEventID: ev.ID, SourceSeq: ev.Seq, OccurredAt: ev.OccurredAt, Original: acc, PersonID: who.PersonID, BindingVersion: who.Version, Access: access, Status: c.Active, Body: ev.Text, ClaimVeracity: c.UnverifiedClaim, EventAuthenticity: c.RecordedInbound, SourceType: c.UserClaim}
	if err := s.RecordExperience(ctx, e); err != nil {
		return nil, err
	}
	if c.Ambiguous(arg) || strings.ContainsAny(text, "\r\n") {
		return nil, c.ErrConflict
	}
	if kind != "提醒我" {
		slot, value, ok := strings.Cut(arg, " ")
		if !ok {
			return nil, c.ErrConflict
		}
		tier := "stable_profile"
		if kind != "长期偏好" {
			tier = "hard_constraint"
		}
		b, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		edge, err := s.PutState(ctx, c.StateInput{Origin: c.OriginOf(e), SlotKey: slot, Tier: tier, CardinalityMode: "exclusive", SummaryText: value, ValueJSON: string(b), Confidence: 1, ExplicitCorrection: kind == "更正硬约束"})
		if err != nil {
			return nil, err
		}
		return []Evidence{{Tool: "record_state", SourceID: edge.ID, Summary: edge.Status, Verified: true, writeTurn: r.SnapshotID}}, nil
	}
	// B站私信和评论必须一入一回，不能把它们当作定时主动投递通道。
	if ev.Channel != event.ChannelQQ && ev.Channel != event.ChannelLive {
		return nil, c.ErrConflict
	}
	fields := strings.SplitN(arg, " ", 3)
	if len(fields) != 3 || !c.ExplicitReminderAction(fields[2]) {
		return nil, c.ErrConflict
	}
	due, err := time.ParseInLocation("2006-01-02 15:04", fields[0]+" "+fields[1], c.UTC8())
	if err != nil || !due.After(r.Now) {
		return nil, c.ErrConflict
	}
	v, err := s.PutCommitment(ctx, c.CommitmentInput{Origin: c.OriginOf(e), Final: true, Debtor: "agent", Creditor: "user", ActionSummary: fields[2], CapabilityTag: "reminder", DueAt: due, RemindAt: due, DeliveryThread: ev.ThreadID, IdempotencyKey: "remind:" + ev.ID})
	if err != nil {
		return nil, err
	}
	if v.Status != "active" {
		return nil, c.ErrConflict
	}
	return []Evidence{{Tool: "create_commitment", Verified: true, SourceID: v.ID, writeTurn: r.SnapshotID, Summary: fmt.Sprintf("已创建提醒，%s", due.Format(time.RFC3339))}}, nil
}

// CommitmentAudit 仅记录命中的固定短语，不携带原文。
type CommitmentAudit struct {
	UnverifiedMemory   []string
	ProxyPhrase        string
	UnverifiedReminder bool
}

// AuditCommitmentReply 只采信本轮执行器写入的内部回执。
func AuditCommitmentReply(text, turn string, trace []Evidence) CommitmentAudit {
	var audit CommitmentAudit
	flat := strings.Join(strings.Fields(text), "")
	for _, w := range []string{"替主人", "代主人", "帮主人答应", "代表主人", "主人保证", "主人承诺", "主人答应", "主人一定会", "我替你答应", "我帮你答应"} {
		if strings.Contains(flat, w) {
			audit.ProxyPhrase = w
			break
		}
	}
	var hasStateReceipt, hasReminder bool
	for _, e := range trace {
		if !e.Verified || e.Empty || e.SourceID == "" || turn == "" || e.writeTurn != turn {
			continue
		}
		if e.Tool == "create_commitment" || e.Tool == "commitment_upsert" && e.reminder {
			hasReminder = true
		}
		if e.Tool == "record_state" || e.Tool == "memory_upsert" {
			hasStateReceipt = true
		}
	}
	audit.UnverifiedReminder = !hasReminder && claimsUnverifiedToolCommitment(flat)
	if !hasStateReceipt {
		for _, phrase := range []string{"已经记下了", "已经记下", "已记下了", "已记下", "记下了", "帮你记好了", "记好了", "已经保存", "已保存", "存好了", "写入记忆", "记到小本本"} {
			if containsAffirmativeAction(flat, phrase) {
				audit.UnverifiedMemory = append(audit.UnverifiedMemory, phrase)
			}
		}
	}
	return audit
}

// VerifyCommitmentReply 保留日常口语，只拦截代他人承诺和未经确认的定时动作。
func VerifyCommitmentReply(text, turn string, trace []Evidence) string {
	audit := AuditCommitmentReply(text, turn, trace)
	if audit.ProxyPhrase != "" {
		return "我不能替别人作出承诺。"
	}
	if audit.UnverifiedReminder {
		return "这次没有确认创建提醒，请先明确时间和具体动作。"
	}
	return text
}

func claimsUnverifiedToolCommitment(flat string) bool {
	for _, phrase := range []string{
		"提醒已", "已创建提醒", "创建了提醒", "提醒设好", "提醒设置好",
		"日程已", "已创建日程", "创建了日程", "日程设好", "日程安排好",
		"闹钟已", "已设闹钟", "设好闹钟", "已定闹钟", "定好闹钟", "闹钟设好", "闹钟设置好", "闹钟定好",
		"定时已", "定时提醒已",
		"到时候叫你", "到时叫你", "到时候提醒", "到时提醒",
		"准时叫你", "准时提醒", "按时叫你", "按时提醒",
		"会提醒你", "我提醒你", "我会叫你", "来提醒你", "叫你起床", "提醒你起床",
	} {
		if containsAffirmativeAction(flat, phrase) {
			return true
		}
	}
	hasTarget := false
	for _, target := range []string{"提醒", "日程", "闹钟", "定时", "待办", "日历", "备忘"} {
		if strings.Contains(flat, target) {
			hasTarget = true
			break
		}
	}
	if !hasTarget {
		return false
	}
	for _, action := range []string{
		"已设好", "已经设好", "设好了", "设好",
		"已设置", "设置好了", "设置了",
		"已设定", "设定好了", "已定好", "定好了",
		"已创建", "创建好了", "已添加", "添加好了",
		"已安排", "安排好了",
		"已记下", "已经记下", "记下了", "帮你记好了",
		"记进", "加进", "加到", "写入", "加入", "记入",
	} {
		if containsAffirmativeAction(flat, action) {
			return true
		}
	}
	return false
}

// containsAffirmativeAction 判断短语是否以肯定陈述出现，排除紧邻否定词或疑问句的误拦截。
func containsAffirmativeAction(flat, phrase string) bool {
	offset := 0
	for {
		rel := strings.Index(flat[offset:], phrase)
		if rel < 0 {
			return false
		}
		start := offset + rel
		end := start + len(phrase)
		offset = start + len(phrase)

		prefix := flat[:start]
		if hasLeadingNegationOrModal(prefix) {
			continue
		}
		if isQuestionClause(flat, start, end) {
			continue
		}
		return true
	}
}

func hasLeadingNegationOrModal(prefix string) bool {
	for _, neg := range []string{
		"没有", "还没", "还未", "没法", "未曾", "不能", "无法", "不要", "不会", "要不要", "能不能", "是否", "能否", "需要",
		"没", "未", "不", "别",
	} {
		if strings.HasSuffix(prefix, neg) {
			return true
		}
	}
	return false
}

func isQuestionClause(flat string, start, end int) bool {
	clauseEnd := len(flat)
	for i, r := range flat[end:] {
		if strings.ContainsRune("。！？!?，,；;", r) {
			clauseEnd = end + i + len(string(r))
			break
		}
	}
	clause := flat[start:clauseEnd]
	if strings.HasSuffix(clause, "?") || strings.HasSuffix(clause, "？") {
		return true
	}
	trimmed := strings.TrimRight(clause, "。！!，,；;")
	return strings.HasSuffix(trimmed, "吗")
}
