package toolruntime

import (
	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/operator"
	"testing"
)

func TestVerifyCommitmentReplyPrecision(t *testing.T) {
	const (
		turnID          = "snap-m46-turn-1"
		wantNoReceipt   = "这次没有确认创建提醒，请先明确时间和具体动作。"
		wantProxyReject = "我不能替别人作出承诺。"
	)

	// 1. 日常社交口头约定、暗号玩梗应原样放行（无本轮写回执也不误拦截）。
	casualAllowed := []string{
		"暗号已设好，下次对上咱俩私下玩！",
		"哈哈这个暗号已经设置好了，咱俩悄悄对上就行。",
		"今晚开黑已安排，咱俩一起冲！",
		"没问题，咱俩拉钩，下回见面接着聊。",
		"好呀，咱们把暗号设好，咱俩私下玩！",
		"暗号我设置了，下次直接对！",
		"这次没有设好提醒，你还没说具体时间。",
		"还没设好提醒，时间要定几点呀？",
		"要我帮你设好闹钟吗？",
		"你想把明早八点加到日程里吗？",
	}
	for _, reply := range casualAllowed {
		if got := VerifyCommitmentReply(reply, turnID, nil); got != reply {
			t.Errorf("日常社交口头约定/暗号玩梗不应误拦截：in=%q got=%q", reply, got)
		}
	}

	for _, reply := range []string{"好呀，咱们设个暗号就叫蓝莓海浪，记下了，咱俩私下玩！", "这个梗我记下了，下次直播接着玩！", "行，你的新外号我帮你记好了！"} {
		if got := VerifyCommitmentReply(reply, turnID, nil); got != reply {
			t.Errorf("日常口语不应被改写 %q", got)
		}
	}
	// 2. 无本轮真实写回执却声称已设置定时提醒/日程/闹钟等工具动作，必须硬回退。
	unverifiedToolClaims := []string{
		"已设好提醒",
		"好呀，已设好提醒，明早八点到时候叫你起床！",
		"已经帮你设置好了定时提醒，晚上九点记得喝水。",
		"明早七点的闹钟已设好，准时响哦。",
		"日程已经安排好了，周五下午三点开会。",
		"已创建提醒，半小时后提醒你关火。",
		"放心，到时候叫你起来写作业！",
		"没问题，到时提醒你出门。",
		"好嘞，明早八点我会叫你的。",
		"这个定时提醒我记下了，准时提醒你！",
		"已帮你记进日程里了。",
		"闹钟定好了，明天八点半。",
		"明早八点的提醒帮你设好啦！",
		"我给你设置了明天的闹钟。",
		"这个日程已经帮你加到日历里了。",
	}
	for _, reply := range unverifiedToolClaims {
		if got := VerifyCommitmentReply(reply, turnID, nil); got != wantNoReceipt {
			t.Errorf("无回执工具动作声明必须硬回退：in=%q got=%q", reply, got)
		}
	}

	// 3. 伪造回执或跨轮次旧回执仍必须硬回退；本轮真实内部写回执才放行。
	validTrace := []Evidence{{
		Tool:      "create_commitment",
		Verified:  true,
		SourceID:  "cmt-1",
		writeTurn: turnID,
	}}
	forgedTrace := []Evidence{{
		Tool:     "create_commitment",
		Verified: true,
		SourceID: "cmt-forged",
	}}
	if got := VerifyCommitmentReply("已设好提醒，明早八点叫你喝水。", turnID, validTrace); got != "已设好提醒，明早八点叫你喝水。" {
		t.Errorf("本轮真实写回执应放行提醒回复，实际 %q", got)
	}
	if got := VerifyCommitmentReply("已设好提醒，明早八点叫你喝水。", "snap-other-turn", validTrace); got != wantNoReceipt {
		t.Errorf("跨轮次旧回执必须硬回退，实际 %q", got)
	}
	if got := VerifyCommitmentReply("已设好提醒，明早八点叫你喝水。", turnID, forgedTrace); got != wantNoReceipt {
		t.Errorf("缺少内部 writeTurn 的伪造回执必须硬回退，实际 %q", got)
	}

	// 4. 独立代他人承诺护栏：无论是否日常玩梗或持有本轮真实回执，均必须硬拦截。
	proxyCases := []string{
		"好呀，我替主人答应给你设个暗号！",
		"没问题，代主人承诺明天加播。",
		"放心，主人保证一定做到。",
		"我帮你答应他了，咱俩私下玩。",
	}
	for _, reply := range proxyCases {
		if got := VerifyCommitmentReply(reply, turnID, validTrace); got != wantProxyReject {
			t.Errorf("代他人承诺护栏必须独立生效：in=%q got=%q", reply, got)
		}
	}

	// 5. F2 回归：本轮真实 record_state 写库回执应放行“已经记下了/已保存”，但仍拦截未创建提醒。
	stateTrace := []Evidence{{
		Tool:      "record_state",
		Verified:  true,
		SourceID:  "edge-1",
		writeTurn: turnID,
	}}
	if got := VerifyCommitmentReply("好的，我已经记下了。", turnID, stateTrace); got != "好的，我已经记下了。" {
		t.Errorf("本轮真实 record_state 回执应放行记下确认，实际 %q", got)
	}
	if got := VerifyCommitmentReply("已设好提醒，明早八点叫你喝水。", turnID, stateTrace); got != wantNoReceipt {
		t.Errorf("record_state 回执不得放行未创建的定时提醒，实际 %q", got)
	}
	if got := VerifyCommitmentReply("好的，我已经记下了。", "snap-other-turn", stateTrace); got != "好的，我已经记下了。" {
		t.Errorf("跨轮次回执不改变正文，实际 %q", got)
	}
}

func TestCommitmentAudit(t *testing.T) {
	trace := []Evidence{{Tool: "record_state", SourceID: "receipt", Verified: true, writeTurn: "current"}}
	text := "已 保 存，主人答应到时候提醒你"
	a := AuditCommitmentReply(text, "other", trace)
	if len(a.UnverifiedMemory) != 1 || a.UnverifiedMemory[0] != "已保存" || a.ProxyPhrase == "" || !a.UnverifiedReminder {
		t.Fatal(a)
	}
	if len(AuditCommitmentReply(text, "current", trace).UnverifiedMemory) != 0 {
		t.Fatal("本轮已确认")
	}
}

func TestS4AClaims(t *testing.T) {
	for _, s := range []string{"已经决定好了", "我们约定好了", "暗号设好了", "还没设上了", "定好了吗？"} {
		if VerifyCommitmentReply(s, "turn", nil) != s {
			t.Error(s)
		}
	}
	db := inmem.New()
	r, err := NewCapabilityRegistry(CapabilityOptions{Writer: &testWriter{receipt: "fixture"}, Gateway: operator.NewToolGateway(policy.DefaultToolPolicy(), nil, db.Audit, nil)})
	if err != nil {
		t.Fatal(err)
	}
	s := Scope{ActorID: "a", ThreadID: "qq:self:private:a"}
	s.ContextRequest = c.Request{ThreadID: s.ThreadID, SnapshotID: "turn", Audience: event.Audience{ActorID: "a", ThreadID: s.ThreadID, Channel: event.ChannelQQ, Private: true}, PrivateMemoryAuthorized: true, Opportunity: &c.Opportunity{ID: "opp", EventIDs: []string{"event"}, AddresseeID: "a"}}
	reminder, err := r.execute(t.Context(), "commitment_upsert", `{"kind":"reminder","due_at":"2030-01-01T12:00:00Z","action_summary":"买水果"}`, s, nil)
	if err != nil {
		t.Fatal(err)
	}
	memory, err := r.execute(t.Context(), "memory_upsert", `{"canonical_key":"tea","content":"茶","origin":"user"}`, s, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		question string
		receipt  Evidence
	}{{"一分钟后提醒我", reminder}, {"请记住偏好", memory}} {
		for _, reply := range []string{"记下了", "我记着了"} {
			if AuditTurnReply(reply, "turn", nil, tc.question).Guard(reply) == reply || AuditTurnReply(reply, "turn", []Evidence{tc.receipt}, tc.question).Guard(reply) != reply {
				t.Fatal(tc.question, reply)
			}
		}
	}
	for _, s := range []string{"设上了", "设好了", "定好了", "这回真设上了", "到时候叫你", "到时候提醒你", "一分钟后本鱼叫你买水果", "提醒记着了", "一分钟后本鱼叫你买水果，这回真设上了"} {
		receipt := reminder
		if VerifyCommitmentReply(s, "turn", nil) == s || VerifyCommitmentReply(s, "turn", []Evidence{receipt}) != s {
			t.Error(s)
		}
	}
	for _, s := range []string{"记着了", "记下了", "已保存到长期记忆"} {
		receipt := memory
		if VerifyCommitmentReply(s, "turn", nil) == s || VerifyCommitmentReply(s, "turn", []Evidence{receipt}) != s {
			t.Error(s)
		}
	}
	// R3 F-02 反例：称呼偏好 + 已获记忆写回执、带时间词的记忆确认与日常闲聊不得被误杀为未创建提醒。
	for _, tc := range []struct {
		name, trigger, reply string
		trace                []Evidence
	}{
		{"alias_with_memory_receipt", "以后叫我小鱼吧", "好呀，记下了！", []Evidence{memory}},
		{"alias_note_with_memory_receipt", "叫我阿明，记一下", "记下了，以后叫你阿明", []Evidence{memory}},
		{"tomorrow_memory_receipt", "我明天去考试，记住我喜欢喝拿铁", "明天考试加油！你喜欢喝拿铁我已经记下了！", []Evidence{memory}},
		{"tomorrow_casual_chat", "明天见", "明天见，我记着了！", nil},
		{"tomorrow_ticket_casual", "机票订了吗", "明天机票已经定好了", nil},
	} {
		if got := AuditTurnReply(tc.reply, "turn", tc.trace, tc.trigger).Guard(tc.reply); got != tc.reply {
			t.Errorf("%s 不应误杀: got=%q want=%q", tc.name, got, tc.reply)
		}
	}
	if got := AuditTurnReply("记下了", "turn", nil, "一分钟后叫我起床").Guard("记下了"); got == "记下了" {
		t.Fatal("带时间的叫我提醒无回执时必须继续拦截")
	}
}
