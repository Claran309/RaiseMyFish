package toolruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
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
	MemoryClaim        bool
	ProxyPhrase        string
	UnverifiedReminder bool
	cancelReminderOnly bool
}

// AuditCommitmentReply 只采信本轮执行器写入的内部回执。
func AuditCommitmentReply(text, turn string, trace []Evidence) CommitmentAudit {
	return AuditTurnReply(text, turn, trace, "")
}

// AuditTurnReply 结合本轮触发语义区分口语应答、定时提醒和记忆写入。
func AuditTurnReply(text, turn string, trace []Evidence, trigger string) CommitmentAudit {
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
	trigger = strings.Join(strings.Fields(trigger), "")
	reminderRequest := containsIntent(trigger, "提醒", "闹钟", "定时", "日程", "待办") || isReminderCallRequest(trigger)
	memoryRequest := containsIntent(trigger, "记上", "记事", "记个", "记一笔", "记住", "记着", "记下", "记一下", "记好", "放进记忆", "加入记忆", "存入记忆", "写入记忆", "更新记忆", "请记忆", "保存", "长期偏好", "硬约束")
	later := containsAffirmativeAction(flat, "以后喊你") || containsAffirmativeAction(flat, "以后叫你") || containsAffirmativeAction(flat, "以后提醒你")
	ack := later || containsAffirmativeAction(flat, "记上了") || containsAffirmativeAction(flat, "记下了") || containsAffirmativeAction(flat, "记着了") || containsAffirmativeAction(flat, "记好了")
	createUnverified := !hasReminder && (claimsUnverifiedToolCommitment(flat) || reminderRequest && ack)
	audit.UnverifiedReminder = createUnverified
	// 当前工具只提供创建回执，不能据此确认取消。
	if reminderRequest || containsIntent(flat, "提醒", "闹钟", "待办") {
		for _, phrase := range []string{
			"已取消", "已经取消", "取消了", "取消好", "取消掉",
			"已帮你取消", "已经帮你取消", "帮你取消", "给你取消",
			"已撤销", "已经撤销", "撤销了", "帮你撤销", "给你撤销",
			"已删除", "已经删除", "删除了", "删掉了", "删了", "帮你删", "给你删",
		} {
			if containsAffirmativeAction(flat, phrase) {
				audit.UnverifiedReminder = true
				audit.cancelReminderOnly = !createUnverified
				break
			}
		}
	}
	if !hasStateReceipt {
		for _, phrase := range []string{"记上了", "记着了", "已经记下了", "已经记下", "已记下了", "已记下", "记下了", "帮你记好了", "记好了", "已经保存", "已保存", "存好了", "写入记忆", "记到小本本"} {
			if containsAffirmativeAction(flat, phrase) {
				audit.UnverifiedMemory = append(audit.UnverifiedMemory, phrase)
			}
		}
	}
	if len(audit.UnverifiedMemory) > 0 {
		// 日常玩梗等口头回应只审计，明确存储声明与独立确认须有写回执。
		short := strings.Trim(flat, "。！!，,~～")
		standalone := trigger == "" && (short == "记上了" || short == "记着了" || short == "记下了")
		audit.MemoryClaim = standalone && !hasReminder || !reminderRequest && memoryRequest || strings.Contains(flat, "长期记忆")
		for _, phrase := range audit.UnverifiedMemory {
			switch phrase {
			case "已保存", "已经保存", "写入记忆", "存好了", "记到小本本":
				audit.MemoryClaim = true
			}
		}
	}
	return audit
}

func containsIntent(text string, words ...string) bool {
	for _, word := range words {
		if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

// isReminderCallRequest 区分带时间/唤醒语义的“叫我”（提醒）与称呼偏好（如“以后叫我小鱼”）。
func isReminderCallRequest(trigger string) bool {
	if strings.Contains(trigger, "别忘了") && reminderTime(trigger) {
		return true
	}
	if !containsIntent(trigger, "叫我", "喊我") {
		return false
	}
	if containsIntent(trigger, "以后叫我", "以后就叫我", "可以叫我", "请叫我", "别叫我", "不要叫我", "改叫我", "你就叫我", "管我叫") {
		return false
	}
	return reminderTime(trigger) || containsIntent(trigger, "起床", "到时", "准时", "按时")
}

func reminderTime(text string) bool {
	return containsIntent(strings.ReplaceAll(text, "以后", "后"), "秒后", "分钟后", "小时后", "天后", "明早", "明天", "过会儿", "一会儿", "点钟", "到时候") || clockPoint.MatchString(text)
}

var clockPoint = regexp.MustCompile(`[0-9零一二两三四五六七八九十]点`)

// VerifyCommitmentReply 核验代理承诺、定时动作和记忆写入。
func VerifyCommitmentReply(text, turn string, trace []Evidence) string {
	return AuditCommitmentReply(text, turn, trace).Guard(text)
}

// Guard 统一处理反思后终态正文，审计与改写使用同一份核验结果。
func (audit CommitmentAudit) Guard(text string) string {
	if audit.ProxyPhrase != "" {
		return "我不能替别人作出承诺。"
	}
	if audit.UnverifiedReminder {
		if audit.cancelReminderOnly {
			return "当前未能确认取消提醒。"
		}
		return "这次没有确认创建提醒，请先明确时间和具体动作。"
	}
	if audit.MemoryClaim {
		return "这次没有确认保存到记忆。"
	}
	return text
}

func claimsUnverifiedToolCommitment(flat string) bool {
	for _, phrase := range []string{
		"设上了", "提醒已", "已创建提醒", "创建了提醒", "提醒设好", "提醒设置好",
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
	if reminderTime(flat) {
		for _, act := range []string{"叫你", "提醒你", "喊你", "设好了", "设上了", "已设好", "已经设好", "设好提醒", "定好闹钟"} {
			if containsAffirmativeAction(flat, act) {
				return true
			}
		}
	}
	if !hasTarget {
		// 独立的设置确认也须核验，避免把“决定好了”“明天机票已经定好了”当成定时操作。
		for _, phrase := range []string{"设好了", "定好了"} {
			if containsAffirmativeAction(flat, phrase) {
				prefix, _, _ := strings.Cut(flat, phrase)
				if isStandaloneConfirmPrefix(prefix) {
					return true
				}
			}
		}
		return false
	}
	for _, action := range []string{
		"已设好", "已经设好", "设好了", "设好",
		"已设置", "设置好了", "设置了",
		"已设定", "设定好了", "已定好", "定好了",
		"已创建", "创建好了", "已添加", "添加好了",
		"加上了", "添加了", "加好了", "记上了", "已安排", "安排好了",
		"已记下", "已经记下", "记下了", "记着了", "帮你记好了",
		"记进", "加进", "加到", "写入", "加入", "记入",
	} {
		if containsAffirmativeAction(flat, action) {
			return true
		}
	}
	return false
}

func isStandaloneConfirmPrefix(prefix string) bool {
	if idx := strings.LastIndexAny(prefix, "，,。！!？?；;：:\n"); idx >= 0 {
		prefix = prefix[idx+1:]
	}
	prefix = strings.TrimSpace(prefix)
	switch prefix {
	case "", "我", "本鱼", "帮你", "已经", "已", "已经帮你", "已帮你", "给你", "已经给你", "真", "真的", "这回真", "确实":
		return true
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
