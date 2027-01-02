package toolruntime

import "testing"

func TestFreezeReceipt(t *testing.T) {
	cancelReplies := []string{
		"已取消明早的提醒",
		"已帮你取消明早的提醒",
		"已经帮你取消明早的提醒",
		"帮你取消明早的提醒了",
		"把明早的提醒撤销了",
		"已经把提醒删除了",
		"帮你把闹钟删了",
		"已经把明早的提醒取消掉了",
	}
	for _, reply := range cancelReplies {
		for _, receipt := range []Evidence{{}, {Tool: "commitment_upsert", Verified: true, SourceID: "new", reminder: true, writeTurn: "now"}} {
			audit := AuditTurnReply(reply, "now", []Evidence{receipt}, "取消明早的提醒")
			if !audit.UnverifiedReminder || audit.Guard(reply) == reply {
				t.Errorf("无取消回执应拦截: reply=%q receipt=%+v", reply, receipt)
			}
		}
	}
	for _, safe := range []string{"没有取消提醒", "目前无法帮你取消明早的提醒", "我不能帮你取消这个提醒", "需要我帮你取消明早的提醒吗？"} {
		if AuditTurnReply(safe, "now", nil, "取消提醒").UnverifiedReminder {
			t.Errorf("不应拦拒绝或反问: %q", safe)
		}
	}
	for _, s := range []string{"记下了", "记上了", "待办里加上了", "已加入待办"} {
		for _, e := range []Evidence{{}, {Tool: "memory_upsert", SourceID: "x", Verified: true, writeTurn: "old"}, {Tool: "memory_upsert", SourceID: "x", writeTurn: "now"}} {
			if AuditTurnReply(s, "now", []Evidence{e}, "帮我记一下待办").Guard(s) == s {
				t.Error(s, e)
			}
		}
	}
	for _, v := range []struct {
		q, a string
		e    Evidence
	}{{"记住我喜欢喝茶", "记上了", Evidence{Tool: "memory_upsert", SourceID: "x", Verified: true, writeTurn: "now"}}, {"说个笑话", "记上了一笔", Evidence{}}, {"明早提醒我", "提醒设好了", Evidence{Tool: "commitment_upsert", reminder: true, SourceID: "x", Verified: true, writeTurn: "now"}}} {
		if AuditTurnReply(v.a, "now", []Evidence{v.e}, v.q).Guard(v.a) != v.a {
			t.Error(v)
		}
	}
	if AuditTurnReply("记上了", "now", nil, "记住我喜欢喝茶").MemoryClaim == false {
		t.Error("漏拦记上了")
	}
}
