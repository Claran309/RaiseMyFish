package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
)

func TestLiveStateReplayKeepsDirectRepliesAndResumesOptionalChat(t *testing.T) {
	ctx := t.Context()
	clock := newMutableClock(time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC))
	sender := dryrun.New()
	a, err := NewDemo(ctx, DemoOptions{Now: clock.Now, Workers: 1, Sender: sender})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	const busy, side = "live:busy", "live:side"
	chat := func(thread, id, addressee, text string, salience float64) {
		t.Helper()
		clock.Advance(100 * time.Millisecond)
		ingest(t, ctx, a, event.Event{
			ID: id, ThreadID: thread, Channel: event.ChannelLive, Kind: event.KindMessage,
			ActorID: "viewer", ActorName: "观众", AddresseeID: addressee, Text: text,
			Scope: event.ScopePublic, Salience: salience, OccurredAt: clock.Now(), ReceivedAt: clock.Now(),
		})
	}
	syncRoom := func(thread string) {
		t.Helper()
		if err := a.Room.Wait(ctx, thread); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 120; i++ {
		chat(busy, fmt.Sprintf("ambient-%d", i), "host", "看台上又亮了", 0.20)
	}
	syncRoom(busy)
	state, err := a.State.Load(ctx)
	if err != nil || state.SocialBattery < 0.69 || state.Engagement > 0.63 {
		t.Fatalf("热闹旁听后应保持社交余量：%+v %v", state, err)
	}
	if tick, err := a.Tick(ctx); err != nil || tick.Opportunities != 0 {
		t.Fatalf("普通旁听不应形成回复：%+v %v", tick, err)
	}
	for i := 0; i < 80; i++ {
		chat(busy, fmt.Sprintf("direct-%d", i), "fish", "鱼，来打个招呼", 1)
	}
	syncRoom(busy)
	chat(side, "optional-while-busy", "", "橘猫躲进纸箱了", 0.9)
	syncRoom(side)
	state, err = a.State.Load(ctx)
	if err != nil || state.ProactiveRestReason() == "" {
		t.Fatalf("连续点名后应暂缓主动接话：%+v %v", state, err)
	}
	result, err := a.Tick(ctx)
	if err != nil {
		t.Fatal(err)
	}
	syncRoom(busy)
	if sent := sender.Stats().Sent; sent != 1 {
		t.Fatalf("忙时应合并点名并照常回复一次，得到 %d，tick %+v", sent, result)
	}
	snaps, err := a.Stores.Contexts.ListSnapshots(ctx, busy, 1)
	if err != nil || len(snaps) != 1 || !strings.Contains(snaps[0].Rendered, "表达建议") {
		t.Fatalf("点名回复应收到状态语气建议：%d %v", len(snaps), err)
	}
	sideOps, err := a.Stores.Attention.EventIDs(ctx, side)
	if err != nil || len(sideOps) != 0 {
		t.Fatalf("忙时主动接梗不应入队：%+v %v", sideOps, err)
	}
	actions, err := a.Stores.Actions.(action.Lister).ListActions(ctx, action.StatusAcked, 10)
	if err != nil || len(actions) != 1 || len(actions[0].EvidenceEventIDs) != action.MaxEvidenceEvents {
		t.Fatalf("大量点名合并后证据应在动作上限内：%d %v", len(actions), err)
	}
	clock.Advance(35 * time.Minute)
	recovered, err := a.State.Load(ctx)
	if err != nil || recovered.ProactiveRestReason() != "" || recovered.SocialBattery <= state.SocialBattery {
		t.Fatalf("冷场后应恢复接话余量：%+v %v", recovered, err)
	}
	chat(side, "optional-after-rest", "", "新的画面出现了", 0.90)
	syncRoom(side)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	done, err := a.Stores.Attention.ListOpportunities(ctx, attention.StatusCompleted, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, op := range done {
		if op.ThreadID == side && op.Kind == attention.KindLiveJoke {
			if len(op.EventIDs) != 1 || op.EventIDs[0] != "optional-after-rest" {
				t.Fatalf("恢复后应只用新消息接话：%v", op.EventIDs)
			}
			return
		}
	}
	t.Fatalf("恢复后应进入一次新的接梗：%+v", done)
}
