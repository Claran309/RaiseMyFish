package app

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestA2ManifestAndShadow(t *testing.T) {
	a := &App{silenceEnqueueCh: make(chan silenceEnqueueItem, 2)}
	a.Config.Channels.QQ.Enabled = true
	a.Config.Watch.Enabled = true
	a.Config.Watch.VisionEnabled = true
	a.Config.SilenceGate.ShadowMode = true
	for _, ch := range []event.Channel{event.ChannelDM, event.ChannelQQ} {
		a.enqueueSilenceShadow(event.AppendResult{Inserted: true, Event: event.Event{Channel: ch, Scope: event.ScopeUserPrivate}})
	}
	if len(a.silenceEnqueueCh) > 0 {
		t.Error("私聊入队")
	}
	f := a.buildCapabilityManifest().Features
	if slices.Contains(f, "feature:vision") || !slices.Contains(f, "feature:qq_text_only") || slices.Contains(f, "feature:watch") || slices.Contains(f, "feature:watch_vision") {
		t.Error(f)
	}
	a.Config.Channels.Live.Enabled = true
	f = a.buildCapabilityManifest().Features
	if !slices.Contains(f, "feature:watch") || !slices.Contains(f, "feature:watch_vision") {
		t.Fatal(f)
	}
}

func TestA2ReadinessRecovers(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	a, err := NewDemo(ctx, DemoOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	n := 0
	a.ReadyEvery = time.Millisecond
	a.Ready = func(context.Context) error {
		n++
		if n == 6 {
			cancel()
		}
		if n%3 != 0 {
			return errors.New("抖动")
		}
		return nil
	}
	if err := a.Run(ctx, time.Hour); err != nil || n < 6 {
		t.Fatal(n, err)
	}
}

func TestA2GateBacklog(t *testing.T) {
	now := time.Now()
	a := &App{Now: func() time.Time { return now }}
	deps := a.buildSilenceGateDeps(t.Context())
	defer func() { _ = deps.closeFn() }()
	for _, id := range []string{"a-old", "b-fresh"} {
		at := now
		if id == "a-old" {
			at = now.Add(-time.Minute)
		}
		if err := deps.enqueue(t.Context(), "peer", event.Event{ID: id, ThreadID: "qq:group:g", Channel: event.ChannelQQ, Scope: event.ScopeRoom, Kind: event.KindMessage, Text: "你好", ActorID: "peer", OccurredAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	q := currentConversationSource{Source: deps.source, since: now, now: a.Now}
	d, err := q.Claim(t.Context())
	if err != nil || d.Event.ID != "b-fresh" {
		t.Fatal(d.Event.ID, err)
	}
}
