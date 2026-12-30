package toolruntime

import (
	"strings"
	"testing"
)

func TestS4RGuard(t *testing.T) {
	for _, s := range []string{"记下了", "3 分钟后喊你", "三分钟以后叫你", "以后喊你", "过会儿喊你", "一会儿提醒你"} {
		if !AuditTurnReply(s, "turn", nil, "别忘了 2 分钟后喊我").UnverifiedReminder {
			t.Error(s)
		}
	}
	for _, r := range []string{"记下了", "好"} {
		if got := AuditTurnReply(r, "turn", nil, strings.Repeat("技术文章，系统记忆与检索。", 40)).Guard(r); got != r {
			t.Error(got)
		}
	}
	if !AuditTurnReply("记下了", "turn", nil, "请把这个放进记忆").MemoryClaim {
		t.Error("漏掉存储请求")
	}
	for _, tool := range WriteTools(&testWriter{}) {
		if tool.Name == "commitment_upsert" && !strings.Contains(tool.Description, "别忘了") {
			t.Error(tool.Description)
		}
	}
}
