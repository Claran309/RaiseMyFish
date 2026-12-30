package contextproviders

import (
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	p "RaiseMyFish/internal/core/person"
)

func TestCoreMemoryPrivateBridge(t *testing.T) {
	ctx := t.Context()
	s := inmem.NewShadowStore()
	now := time.Now().UTC()
	a := p.Account{Channel: event.ChannelQQ, ExternalUserID: "test_bridge"}
	v, err := s.ResolveOrCreate(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	v, err = s.Bind(ctx, p.Change{Account: a, Operator: p.OwnerID, Version: v.Version, Reason: "测试授权", At: now}, v.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}
	u := p.Audience{Account: a, PersonID: v.PersonID, ThreadID: "qq:private:test", IsPrivate: true, AllowPrivateChannel: true}
	_, err = s.UpsertCoreMemory(ctx, u, memory.CoreMemoryInput{CanonicalKey: "pref", Summary: "测试偏好" + strings.Repeat("蓝", 1200)})
	if err != nil {
		t.Fatal(err)
	}
	for i, text := range []string{"过期", "近期<test>"} {
		key := []string{"outside", "inside"}[i]
		_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{ID: key, SourceEventID: "src-" + key, SourceSeq: int64(i + 1), Original: a, Access: p.Access{Scope: event.ScopeRoom, Channel: a.Channel, ThreadID: "qq:group:fixture"}, Body: text, OccurredAt: now.Add(time.Duration(-31+i*2) * time.Minute), IngestSource: c.IngestInboundEvent})
		if err != nil {
			t.Fatal(err)
		}
	}
	provider := memoryProvider{dep: Deps{CoreMemory: s}}
	req := cc.Request{Now: now, Audience: event.Audience{ActorID: a.ExternalUserID, Channel: a.Channel, Private: true, ThreadID: u.ThreadID}, ThreadID: u.ThreadID, PrivateMemoryAuthorized: true}
	d, err := provider.Provide(ctx, req)
	if err != nil || cc.EstimateTokens(d.Text) >= 500 || !strings.Contains(d.Text, "测试偏好") || !strings.Contains(d.Text, "qq") || !strings.Contains(d.Text, "近期&lt;test&gt;") || strings.Contains(d.Text, "过期") {
		t.Fatal(d, err)
	}
	req.PrivateMemoryAuthorized = false
	if d, err = provider.Provide(ctx, req); err != nil || d.Text != "" {
		t.Fatal(d, err)
	}
	s.SetCrossChannelMode("shared_all")
	cold := req
	cold.Audience.ActorID = "cold"
	cold.ThreadID = "qq:fish:private:cold"
	cold.Audience.ThreadID = cold.ThreadID
	if _, err = s.ResolveOrCreate(ctx, p.Account{Channel: event.ChannelQQ, ExternalUserID: "cold"}); err != nil {
		t.Fatal(err)
	}
	if d, err = provider.Provide(ctx, cold); err != nil || !strings.Contains(d.Text, "近期&lt;test&gt;") || strings.Contains(d.Text, "测试偏好") {
		t.Fatal(d, err)
	}
	s.SetCrossChannelMode("scheme_c")
	req.Audience.Private = false
	req.ThreadID = "qq:group:fixture"
	req.Audience.ThreadID = req.ThreadID
	if d, err = provider.Provide(ctx, req); err != nil || d.Text != "" {
		t.Fatal(d, err)
	}
}
