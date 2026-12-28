package worker

import (
	c "RaiseMyFish/internal/core/context"
	"testing"
)

func TestDrift(t *testing.T) {
	for input, want := range map[string]string{"为您整理如下：\n- 猫\n- 鱼": "猫\n鱼", "总结如下：好多鱼。": "好多鱼", "你说的总结如下：": "你说的总结如下：", "1.5 元。": "1.5 元", "等等。还有。": "等等。还有。", "- 2 度": "- 2 度", "总结如下：": "总结如下：", "```\n- a\n- b\n```": "```\n- a\n- b\n```"} {
		if got := SanitizeAssistantDrift(input, true); got != want {
			t.Errorf("%q => %q", input, got)
		}
	}
	if SanitizeAssistantDrift("嗯。", false) != "嗯。" {
		t.Fatal("默认保留句号")
	}
	if n := c.EstimateTokens(BuildAAnchor("平静")); n < 30 || n > 50 {
		t.Fatal(n)
	}
}
