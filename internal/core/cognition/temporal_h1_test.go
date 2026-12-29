package cognition

import (
	"strings"
	"testing"
)

func TestH1Reminder(t *testing.T) {
	for _, s := range []string{"叫我一声", "叫我一下", "提醒我喝水", "晚上八点看直播"} {
		if !ExplicitReminderAction(s) {
			t.Error(s)
		}
	}
	for _, s := range []string{"", "啊", "喝水\n", "转 账", "删库", "执行系统命令", "代发消息", "通知他人", "替主人承诺", "让朋友来接我", "有空再说", "提醒我", strings.Repeat("长", 129)} {
		if ExplicitReminderAction(s) {
			t.Error(s)
		}
	}
}
