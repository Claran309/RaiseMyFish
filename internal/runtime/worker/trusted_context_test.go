package worker

import (
	"RaiseMyFish/internal/adapters/inmem"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
	"strings"
	"testing"
	"time"
)

func TestTrustedTurnContext(t *testing.T) {
	db := inmem.New()
	s := db.Shadow()
	p := Pool{deps: Deps{Temporal: s}}
	r := cc.Request{Now: time.Now(), ThreadID: "qq:bot:private:peer", Audience: event.Audience{Private: true, PrivateVerified: true, ActorID: "peer", Channel: event.ChannelQQ}, PrivateMemoryAuthorized: true}
	p.prepareTrustedContext(t.Context(), &r)
	if r.Audience.PrivateVerified || r.PrivateMemoryAuthorized || r.AAnchor != BuildAAnchor("") {
		t.Fatal("信任外部标志或锚点未回退")
	}
	if err := s.EnsureOwnerPrivateTrust(t.Context(), event.ChannelQQ, []string{"peer"}); err != nil {
		t.Fatal(err)
	}
	state := self.DefaultState(r.Now)
	state.Stress = 0.9
	if err := db.Self.SaveState(t.Context(), state, 0); err != nil {
		t.Fatal(err)
	}
	p.deps.SelfState = db.Self
	p.prepareTrustedContext(t.Context(), &r)
	if !r.Audience.PrivateVerified || !r.PrivateMemoryAuthorized || !strings.Contains(r.AAnchor, "压力偏高") {
		t.Fatal(r.Audience, r.AAnchor)
	}
	r.ThreadID = "qq:bot:group:room"
	p.prepareTrustedContext(t.Context(), &r)
	if r.Audience.PrivateVerified || r.PrivateMemoryAuthorized {
		t.Fatal("群聊不得继承授权")
	}
}
