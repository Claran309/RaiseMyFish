package app

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
)

func projectionInboundApp(t *testing.T, ctx context.Context, backend string) *App {
	t.Helper()
	var a *App
	var err error
	if backend == "postgres" {
		dsn := os.Getenv("FISH_REFACTOR_DSN")
		if dsn == "" {
			t.Skip("未设置 PostgreSQL 测试库")
		}
		cfg := postgresTestConfig(t)
		cfg.Identity.SelfID = "1001"
		cfg.Action.AutoApproveDM = true
		t.Setenv(cfg.DB.DSNEnv, liveRoomSchemaDSN(t, ctx, dsn))
		a, err = New(ctx, cfg)
	} else {
		a, err = NewDemo(ctx, DemoOptions{SelfID: "1001", AutoApproveDM: true})
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := a.Close(context.WithoutCancel(ctx)); err != nil {
			t.Error(err)
		}
	})
	return a
}

func TestInboundProjectionRecoversOldLedgerGap(t *testing.T) {
	for _, backend := range []string{"inmem", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			a := projectionInboundApp(t, ctx, backend)
			now := a.Now().UTC()
			old := platformDMForRecovery(now.AddDate(0, 0, -15), "fixture-older-than-cutoff", "fixture-ledger-peer", event.DMCollectModePoll)
			fresh := platformDMForRecovery(now, "fixture-fresh-inbound", old.ActorID, event.DMCollectModePoll)
			if _, err := a.Stores.Events.Append(ctx, old); err != nil {
				t.Fatal(err)
			}
			persisted, err := a.Ingest(ctx, fresh)
			if err != nil {
				t.Fatal(err)
			}
			waitErr := a.Room.Wait(ctx, fresh.ThreadID)
			snapshot, loadErr := a.Stores.Scenes.Load(ctx, fresh.ThreadID)
			if waitErr != nil || loadErr != nil || snapshot.LastSeq != persisted.Event.Seq {
				t.Fatalf("窗口外缺账前缀阻塞了新私信：水位 %d，期望 %d，等待 %v，读取 %v",
					snapshot.LastSeq, persisted.Event.Seq, waitErr, loadErr)
			}
			record, err := a.Stores.Continuity.GetInboundReply(ctx, old.ID)
			if err != nil || record.Status != channel.InboundNeedsReview {
				t.Fatalf("旧私信应先补入待核对账本：状态 %v，错误 %v", record.Status, err)
			}
			if len(snapshot.Recent) != 2 || snapshot.Recent[0].ID != old.ID ||
				!event.HasTag(snapshot.Recent[0].Tags, event.TagDMHistoryOnly) {
				t.Fatal("已补账的旧私信应保留在场景且仅供历史读取")
			}
			if logged, err := a.Stores.Events.Get(ctx, old.ID); err != nil || event.HasTag(logged.Tags, event.TagDMHistoryOnly) {
				t.Fatalf("场景采用的资格不能回写原始事件日志：%v", err)
			}
			if _, err := a.Tick(ctx); err != nil {
				t.Fatal(err)
			}
			freshRecord, err := a.Stores.Continuity.GetInboundReply(ctx, fresh.ID)
			if attempts := requireDryRunStats(t, a).Attempts; err != nil || freshRecord.Status != channel.InboundRepliedAuto || attempts != 1 {
				t.Fatalf("只有新私信可以自动回复：状态 %v，投递 %d，错误 %v", freshRecord.Status, attempts, err)
			}
		})
	}
}

type pausedInboundLedger struct {
	channel.ContinuityStore
	id      string
	entered chan struct{}
	resume  chan struct{}
}

func (s pausedInboundLedger) UpsertInboundReply(ctx context.Context, rec channel.InboundReplyRecord) (channel.InboundReplyRecord, bool, error) {
	if rec.EventID == s.id {
		close(s.entered)
		select {
		case <-s.resume:
		case <-ctx.Done():
			return channel.InboundReplyRecord{}, false, ctx.Err()
		}
	}
	return s.ContinuityStore.UpsertInboundReply(ctx, rec)
}

func TestInboundProjectionWaitsForHistoryOnlyLedger(t *testing.T) {
	for _, backend := range []string{"inmem", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			a := projectionInboundApp(t, ctx, backend)
			now := a.Now().UTC()
			first := platformDMForRecovery(now, "fixture-manual-replied", "fixture-ledger-peer", event.DMCollectModePoll)
			proof, _ := event.ParseDMProvenance(first)
			proof.RemoteReplied = "true"
			first = event.AttachDMProvenance(first, proof)
			later := platformDMForRecovery(now, "fixture-later-inbound", first.ActorID, event.DMCollectModePoll)
			ledger := pausedInboundLedger{ContinuityStore: a.Stores.Continuity, id: first.ID, entered: make(chan struct{}), resume: make(chan struct{})}
			a.Stores.Continuity = ledger
			done := make(chan error, 1)
			go func() {
				_, err := a.Ingest(ctx, first)
				done <- err
			}()
			select {
			case <-ledger.entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			persisted, err := a.Stores.Events.Get(ctx, first.ID)
			if err != nil || !event.HasTag(persisted.Tags, event.TagDMHistoryOnly) {
				t.Fatalf("首条消息应已落日志且标为仅历史：%v", err)
			}
			waiting, err := a.Ingest(ctx, later)
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Room.Wait(ctx, first.ThreadID); err == nil {
				t.Error("等待结果应反映入站账本尚未就绪")
			}
			_, sceneErr := a.Stores.Scenes.Load(ctx, first.ThreadID)
			_, relErr := a.Stores.Self.GetRelationship(ctx, first.ThreadID, first.ActorID)
			if !errors.Is(sceneErr, scene.ErrNotFound) || !errors.Is(relErr, self.ErrNotFound) {
				t.Errorf("仅历史标签绕过了尚未落盘的回复账本：场景 %v，关系 %v", sceneErr, relErr)
			}
			close(ledger.resume)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if err := a.Room.Wait(ctx, first.ThreadID); err != nil {
				t.Fatal(err)
			}
			snapshot, err := a.Stores.Scenes.Load(ctx, first.ThreadID)
			if err != nil || snapshot.LastSeq != waiting.Event.Seq || len(snapshot.Recent) != 2 {
				t.Fatalf("账本就绪后应按序投影两条入站：水位 %d，事件 %d，错误 %v", snapshot.LastSeq, len(snapshot.Recent), err)
			}
			rec, err := ledger.GetInboundReply(ctx, first.ID)
			if err != nil || rec.Status != channel.InboundManualReplied {
				t.Fatalf("应保留平台人工已回复的账本状态：%v %v", rec.Status, err)
			}
		})
	}
}
