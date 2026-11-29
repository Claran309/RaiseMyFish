package policy

import (
	"testing"
	"time"

	"RaiseMyFish/internal/core/self"
)

func TestAliasOwnerIntentBeatsCrowd(t *testing.T) {
	now := time.Now().UTC()
	bindings := []self.AliasBinding{{
		ID: "a", ThreadID: "r1", OwnerID: "u1", Alias: "A", Status: self.AliasActive, EffectiveAt: now.Add(-time.Hour),
	}}
	got := ResolveAlias(bindings, "r1", "u1", "甲", []string{"小哥"}, now)
	if got.Alias != "A" || !got.SelfIntent {
		t.Fatalf("本人意愿应优先：%+v", got)
	}
}

func TestPrivateToolNeedsApproval(t *testing.T) {
	p := DefaultToolPolicy()
	got := p.Decide(ToolRequest{Tool: "send_dm", Risk: RiskExternal})
	if got.Allowed || !stringsContains(got.Code, "approval") {
		t.Fatalf("外发工具必须审批：%+v", got)
	}
}

func stringsContains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
