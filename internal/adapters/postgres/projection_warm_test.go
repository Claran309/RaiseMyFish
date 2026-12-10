package postgres

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/room"
)

type pausedProjectionScan struct {
	scene.ProjectionStore
	listed chan struct{}
	resume chan struct{}
}

func (s pausedProjectionScan) PendingProjectionThreads(ctx context.Context, after string, through int64, limit int) ([]scene.Thread, error) {
	threads, err := s.ProjectionStore.PendingProjectionThreads(ctx, after, through, limit)
	if err != nil || after != "" {
		return threads, err
	}
	close(s.listed)
	select {
	case <-s.resume:
		return threads, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestProjectionWarmKeepsColdThreadWithOnlineMention(t *testing.T) {
	for _, backend := range []string{"inmem", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			deps, projection := projectionBackend(t, backend)
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			now := time.Now().UTC().Truncate(time.Microsecond)
			const threadID = "fixture-warm-online-mention"
			projectionEvent(t, ctx, deps, threadID, "history", "历史消息", now.AddDate(0, 0, -4))
			scan := pausedProjectionScan{ProjectionStore: projection, listed: make(chan struct{}), resume: make(chan struct{})}
			deps.Projections = scan
			manager := projectionManager(t, deps, now)
			done := make(chan error, 1)
			go func() { done <- manager.Warm(ctx) }()
			select {
			case <-scan.listed:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			if _, err := manager.Ingest(ctx, event.Event{ID: threadID + "-online", ThreadID: threadID, Channel: event.ChannelLive,
				ActorID: "fixture-online-viewer", AddresseeID: "fish", Kind: event.KindMessage, Text: "鱼在吗？",
				OccurredAt: now, ReceivedAt: now}); err != nil {
				t.Fatal(err)
			}
			if err := manager.Wait(ctx, threadID); err != nil {
				t.Fatal(err)
			}
			close(scan.resume)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if manager.ActorCount() != 1 {
				t.Fatalf("冷线程的在线 actor 被回收，剩余 %d", manager.ActorCount())
			}
			if result, err := manager.Evaluate(ctx, now); err != nil || result.Opportunities != 1 {
				t.Fatalf("预热完成后应处理这条在线点名：%+v %v", result, err)
			}
		})
	}
}

func TestProjectionWarmRetryAndExhaustion(t *testing.T) {
	for _, backend := range []string{"inmem", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			for _, persistent := range []bool{false, true} {
				name := "transient"
				if persistent {
					name = "persistent"
				}
				t.Run(name, func(t *testing.T) {
					deps, projection := projectionBackend(t, backend)
					ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
					defer cancel()
					now := time.Now().UTC().Truncate(time.Microsecond)
					const threadID = "fixture-warm-retry"
					first := projectionEvent(t, ctx, deps, threadID, "first", "首条消息", now)
					last := projectionEvent(t, ctx, deps, threadID, "last", "末条消息", now)
					fault := errors.New("注入预热提交故障")
					var attempts atomic.Int32
					deps.Projections = interceptedProjection{
						ProjectionStore: projection,
						before: func(_ context.Context, p scene.Projection) error {
							if p.Event.ID == last.ID && (attempts.Add(1) == 1 || persistent) {
								return fault
							}
							return nil
						},
					}
					manager := projectionManager(t, deps, now)
					result, err := manager.WarmRecent(ctx, room.WarmOptions{})
					snapshot, loadErr := deps.Scenes.Load(ctx, threadID)
					if persistent {
						if !errors.Is(err, fault) || attempts.Load() < 2 || result.Recovered != 0 ||
							result.CatchupEvents != 1 || loadErr != nil || snapshot.LastSeq != first.Seq {
							t.Fatalf("持续失败须传播原因并保留首条水位：%+v %v，尝试 %d，场景 %d %v",
								result, err, attempts.Load(), snapshot.LastSeq, loadErr)
						}
						return
					}
					rel, relErr := deps.Self.GetRelationship(ctx, threadID, last.ActorID)
					if err != nil || result.Recovered != 1 || result.CatchupEvents != 2 ||
						loadErr != nil || snapshot.LastSeq != last.Seq || relErr != nil || rel.InteractionCount != 2 {
						t.Fatalf("短暂失败后须补齐且只投影一次：%+v %v，场景 %d %v，计数 %d %v",
							result, err, snapshot.LastSeq, loadErr, rel.InteractionCount, relErr)
					}
				})
			}
		})
	}
}
