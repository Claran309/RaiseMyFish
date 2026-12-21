package event

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestProjectionAndWindows(t *testing.T) {
	now := time.Unix(300, 0)
	unsafeFixture := "Token Cookie SQL /root/file USD Strong→Fast stack"
	for k, d := range map[Kind]Domain{KindAvatarChanged: Account, KindFollowerDelta: Account, KindCapabilityDiff: System, KindRouteDegraded: System, KindWeatherChanged: Environment} {
		e := Event{Channel: ChannelLive, ThreadID: "浪花电台", Domain: d, Kind: k, Scope: ScopeRoom, Text: unsafeFixture, Tags: []string{unsafeFixture}, ActorName: unsafeFixture, PublicSummary: unsafeFixture, RawPayload: []byte(unsafeFixture), Payload: []byte(unsafeFixture), CoalesceKey: "变化", AfterSeconds: 9}
		safe, err := e.Normalize(now)
		if err != nil {
			t.Fatal(err)
		}
		if ref := RefOf(e); ref.Text != safe.PublicSummary || ref.ActorName != "" {
			t.Fatal("未规范化的场景引用绕过投影")
		}
		data, err := json.Marshal(safe)
		if err != nil || strings.Contains(string(data), "Token") || safe.PublicSummary == "" || safe.Text != safe.PublicSummary || safe.RawPayload != nil {
			t.Fatal(string(data), err)
		}
		b := NewBatch(safe, now)
		for i := 1; i < 60; i++ {
			var ok bool
			b, ok = b.Merge(NewBatch(safe, now.Add(time.Duration(i)*time.Second)))
			if !ok {
				t.Fatal(i)
			}
		}
		if !b.Due.Equal(now.Add(time.Minute)) {
			t.Fatal(b)
		}
		if _, ok := b.Merge(NewBatch(safe, b.Due)); ok {
			t.Fatal("到期后仍被重置")
		}
	}
	e := Event{Domain: Account, Kind: KindFollowerDelta, Delta: 5, WindowSeconds: 300, CoalesceKey: "关注"}
	b := NewBatch(e, now.Add(time.Second))
	e.Delta = -2
	b, ok := b.Merge(NewBatch(e, now.Add(299*time.Second)))
	if !ok || b.Event.PublicSummary != "关注人数变化 +3" || b.Due.Unix() != 600 {
		t.Fatal(b)
	}
	if _, ok = b.Merge(NewBatch(e, b.Due)); ok {
		t.Fatal("跨窗折叠")
	}
	e.Domain = Conversation
	e.Channel, e.ThreadID = ChannelLive, "浪花电台"
	if _, err := e.Normalize(now); err == nil {
		t.Fatal("伪装域")
	}
}

func TestPrivateWindow(t *testing.T) {
	now := time.Unix(600, 0)
	e := Event{Domain: Conversation, Scope: ScopeUserPrivate, Kind: KindMessage, Text: "还有", ActorID: "薄荷苏打"}
	b := NewBatch(e, now)
	for i := 1; i <= 9; i++ {
		b, _ = b.Merge(NewBatch(e, now.Add(time.Second*time.Duration(i))))
	}
	if strings.Count(b.Event.Text, "还有") != 10 || b.Due.Sub(now) != 10*time.Second {
		t.Fatal(b)
	}
	e.ActorID = "青柠气泡"
	if _, ok := b.Merge(NewBatch(e, now.Add(9*time.Second))); ok {
		t.Fatal("串私聊")
	}
}
