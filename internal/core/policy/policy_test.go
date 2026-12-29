package policy

import (
	"slices"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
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

func TestSchemeCScopes(t *testing.T) {
	u := event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:private:fixture", ActorID: "alpha", Private: true}
	if slices.Contains(AllowedScopes(u), event.ScopeRoom) || CanRead(event.ScopeRoom, "alpha", u) {
		t.Fatal("未核验跨场景")
	}
	u.PrivateVerified = true
	if !slices.Contains(AllowedScopes(u), event.ScopeRoom) || !CanRead(event.ScopeRoom, "alpha", u) || CanRead(event.ScopeRoom, "beta", u) {
		t.Fatal("参与者边界")
	}
	u.ThreadID = "qq:group:fixture"
	if slices.Contains(AllowedScopes(u), event.ScopeUserPrivate) || CanRead(event.ScopeUserPrivate, "alpha", u) {
		t.Fatal("伪造私聊")
	}
}
