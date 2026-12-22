package self

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func TestStateSnapshotCanonicalHashAndSecretGuard(t *testing.T) {
	now := time.Date(2026, 12, 22, 8, 0, 0, 0, time.UTC)

	c1, h1, err := CanonicalStateHash(json.RawMessage(`{ "b": 2, "a": 1 }`))
	if err != nil {
		t.Fatal(err)
	}
	c2, h2, err := CanonicalStateHash(json.RawMessage(`{"a":1,"b":2}`))
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 || string(c1) != string(c2) {
		t.Fatalf("等价 JSON 应产生一致规范哈希: (%s,%s) vs (%s,%s)", c1, h1, c2, h2)
	}

	snap, err := (StateSnapshot{
		SnapshotKey: "system:heartbeat",
		Domain:      event.System,
		StateJSON:   json.RawMessage(`{"status":"online"}`),
	}).Normalize(now)
	if err != nil {
		t.Fatalf("合法快照 Normalize 失败: %v", err)
	}
	if snap.Scope != event.ScopeSystem || snap.OwnerPersonID != person.OwnerID || snap.StateHash == "" {
		t.Fatalf("快照默认值异常: %+v", snap)
	}

	for _, secretJSON := range []string{
		`{"cookie":"SESSDATA=abc"}`,
		`{"header":"Bearer xyz"}`,
		`{"api_key":"sk-123"}`,
		`{"bili_jct":"deadbeef"}`,
	} {
		_, err := (StateSnapshot{
			SnapshotKey: "system:bad",
			Domain:      event.System,
			StateJSON:   json.RawMessage(secretJSON),
		}).Normalize(now)
		if !errors.Is(err, ErrUnsafeSnapshotPayload) {
			t.Errorf("含凭据快照 %s 应被拦截，实际 err=%v", secretJSON, err)
		}
	}
}

func TestSnapshotVisibleMatrix(t *testing.T) {
	sysSnap := StateSnapshot{SnapshotKey: "system:heartbeat", Domain: event.System, Scope: event.ScopeSystem, OwnerPersonID: person.OwnerID}
	pubSnap := StateSnapshot{SnapshotKey: "env:pub", Domain: event.Environment, Scope: event.ScopePublic}
	roomSnap := StateSnapshot{SnapshotKey: "env:room", Domain: event.Environment, Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:1"}
	privSnap := StateSnapshot{SnapshotKey: "acc:priv", Domain: event.Account, Scope: event.ScopeUserPrivate, OwnerPersonID: "person:alice"}

	pubAud := person.Audience{}
	roomAud := person.Audience{Account: person.Account{Channel: event.ChannelLive, ExternalUserID: "u1"}, ThreadID: "live:1"}
	otherRoomAud := person.Audience{Account: person.Account{Channel: event.ChannelLive, ExternalUserID: "u1"}, ThreadID: "live:2"}
	aliceAud := person.Audience{Account: person.Account{Channel: event.ChannelDM, ExternalUserID: "alice"}, PersonID: "person:alice", IsPrivate: true, AllowPrivateChannel: true}
	ownerAud := person.Audience{Account: person.Account{Channel: event.ChannelDM, ExternalUserID: "owner"}, PersonID: person.OwnerID, IsPrivate: true, AllowPrivateChannel: true}

	if SnapshotVisible(sysSnap, pubAud, false) || SnapshotVisible(sysSnap, roomAud, false) || SnapshotVisible(sysSnap, aliceAud, true) {
		t.Fatal("公共/房间/普通私聊受众绝不可见 scope=system 快照")
	}
	if SnapshotVisible(sysSnap, ownerAud, false) {
		t.Fatal("未经仓储复核私聊授权的主人受众不可见 scope=system 快照")
	}
	if !SnapshotVisible(sysSnap, ownerAud, true) {
		t.Fatal("经复核的主人受众应可见 scope=system 快照")
	}
	if !SnapshotVisible(pubSnap, pubAud, false) || !SnapshotVisible(roomSnap, roomAud, false) || SnapshotVisible(roomSnap, otherRoomAud, false) {
		t.Fatal("public/room 快照可见性矩阵异常")
	}
	if !SnapshotVisible(privSnap, aliceAud, true) || SnapshotVisible(privSnap, aliceAud, false) || SnapshotVisible(privSnap, ownerAud, true) {
		t.Fatal("user_private 快照仅应向本人已复核私聊可见")
	}
}
