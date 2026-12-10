package postgres

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/room"
	"gorm.io/gorm"
)

type projectionTestSink struct{}

func (projectionTestSink) Submit(context.Context, attention.Opportunity, scene.Scene) error {
	return nil
}

func projectionManager(t *testing.T, deps room.Deps, clock time.Time) *room.Manager {
	t.Helper()
	state, err := self.NewStateService(deps.Self, func() time.Time { return clock })
	if err != nil {
		t.Fatal(err)
	}
	deps.Sink, deps.State = projectionTestSink{}, state
	deps.Clock = func() time.Time { return clock }
	deps.Options.SelfID = "fish"
	manager, err := room.NewManager(deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	return manager
}

func projectionPG(t *testing.T) (*Store, room.Deps) {
	t.Helper()
	store := isolatedJobStore(t, "ef0106_projection")
	return store, room.Deps{Events: store.Events, Scenes: store.Scenes, Self: store.Self, Memory: store.Memory, Attention: store.Attention}
}

func TestPostgresProjectionFailureRecovery(t *testing.T) {
	for _, point := range []struct {
		name string
		sql  string
	}{
		{"event", "INSERT INTO event_log("},
		{"scene", "INSERT INTO room_scene("},
		{"state", "UPDATE self_state SET"},
		{"fact", "INSERT INTO memory_item("},
		{"relationship", "INSERT INTO relationship("},
	} {
		for _, after := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/after=%v", point.name, after), func(t *testing.T) {
				ctx := t.Context()
				store, deps := projectionPG(t)
				before, err := store.Self.LoadState(ctx)
				if err != nil {
					t.Fatal(err)
				}
				now := time.Now().UTC().Truncate(time.Microsecond)
				id := fmt.Sprintf("projection-fault-%d", now.UnixNano())
				original := event.Event{ID: id, ThreadID: id, Channel: event.ChannelLive, ActorID: "fixture-actor",
					ActorName: "测试甲", Text: "以后叫我 测试甲", Kind: event.KindMessage, OccurredAt: now, ReceivedAt: now}
				fault := errors.New("注入投影故障")
				var armed atomic.Bool
				armed.Store(true)
				hook := func(tx *gorm.DB) {
					// Before 回调在 SQL 构建后执行，After 回调用于模拟写入成功后事务中断。
					if strings.Contains(tx.Statement.SQL.String(), point.sql) && armed.CompareAndSwap(true, false) {
						_ = tx.AddError(fault)
					}
				}
				raw := store.DB.Callback().Raw()
				if after {
					err = raw.After("gorm:raw").Register("projection-fault", hook)
				} else {
					err = raw.Before("gorm:raw").Register("projection-fault", hook)
				}
				if err != nil {
					t.Fatal(err)
				}
				first := projectionManager(t, deps, now)
				persisted, err := first.Ingest(ctx, original)
				if point.name != "event" && err == nil {
					err = first.Wait(ctx, id)
				}
				if !errors.Is(err, fault) || armed.Load() {
					t.Fatalf("没有在要求的边界捕获故障：%v", err)
				}
				first.Close()
				if _, err := store.Scenes.Load(ctx, id); !errors.Is(err, scene.ErrNotFound) {
					t.Fatalf("失败后场景应回滚：%v", err)
				}
				if _, err := store.Memory.Get(ctx, "fact-alias-"+id); !errors.Is(err, memory.ErrNotFound) {
					t.Fatalf("失败后事实应回滚：%v", err)
				}
				if _, err := store.Self.GetRelationship(ctx, id, original.ActorID); !errors.Is(err, self.ErrNotFound) {
					t.Fatalf("失败后关系应回滚：%v", err)
				}
				if got, err := store.Self.LoadState(ctx); err != nil || got != before {
					t.Fatalf("失败后自我状态应回滚：%+v %v", got, err)
				}
				second := projectionManager(t, deps, now.Add(time.Hour))
				if point.name == "event" {
					if _, err := store.Events.Get(ctx, id); !errors.Is(err, event.ErrNotFound) {
						t.Fatalf("失败后事实日志应回滚：%v", err)
					}
					persisted, err = second.Ingest(ctx, original)
					if err != nil {
						t.Fatal(err)
					}
				}
				if _, err := second.WarmRecent(ctx, room.WarmOptions{}); err != nil {
					t.Fatal(err)
				}
				second.Close()
				third := projectionManager(t, deps, now.Add(2*time.Hour))
				if err := third.DispatchPersisted(ctx, persisted.Event); err != nil {
					t.Fatal(err)
				}
				if err := third.Wait(ctx, id); err != nil {
					t.Fatal(err)
				}
				got, err := store.Self.LoadState(ctx)
				got.UpdatedAt = got.UpdatedAt.UTC()
				if err != nil || got != before.ApplyEvent(persisted.Event, now, "fish") {
					t.Fatalf("恢复应投影一次并使用事件接收时间：%+v %v", got, err)
				}
				rel, err := store.Self.GetRelationship(ctx, id, original.ActorID)
				if err != nil || rel.InteractionCount != 1 {
					t.Fatalf("恢复后的关系计数：%+v %v", rel, err)
				}
				fact, err := store.Memory.Get(ctx, "fact-alias-"+id)
				if err != nil || fact.Status != memory.StatusActive || !fact.UpdatedAt.Equal(now) {
					t.Fatalf("恢复后的称呼事实：%+v %v", fact, err)
				}
				if snap, err := store.Scenes.Load(ctx, id); err != nil || snap.LastSeq != persisted.Event.Seq || len(snap.Recent) != 1 {
					t.Fatalf("恢复后的场景：%+v %v", snap, err)
				}
			})
		}
	}
}

type interceptedProjection struct {
	scene.ProjectionStore
	before func(context.Context, scene.Projection) error
	after  func(scene.Projection) error
}

func (s interceptedProjection) CommitProjection(ctx context.Context, p scene.Projection) error {
	if s.before != nil {
		if err := s.before(ctx, p); err != nil {
			return err
		}
	}
	if err := s.ProjectionStore.CommitProjection(ctx, p); err != nil {
		return err
	}
	if s.after != nil {
		return s.after(p)
	}
	return nil
}

func TestInmemProjectionValidationLeavesNoPartialWrites(t *testing.T) {
	deps, projection := projectionBackend(t, "inmem")
	ctx := t.Context()
	now := time.Now().UTC()
	incoming := projectionEvent(t, ctx, deps, "fixture-inmem-projection", "first", "以后叫我 A", now)
	injected := deps
	injected.Projections = interceptedProjection{
		ProjectionStore: projection,
		before: func(ctx context.Context, p scene.Projection) error {
			p.Facts = append(p.Facts, memory.Item{})
			return projection.CommitProjection(ctx, p)
		},
	}
	first := projectionManager(t, injected, now)
	if err := first.DispatchPersisted(ctx, incoming); err != nil {
		t.Fatal(err)
	}
	if err := first.Wait(ctx, incoming.ThreadID); err == nil {
		t.Fatal("非法事实应拒绝整笔提交")
	}
	first.Close()
	if _, err := deps.Scenes.Load(ctx, incoming.ThreadID); !errors.Is(err, scene.ErrNotFound) {
		t.Fatalf("失败后场景不应存在：%v", err)
	}
	if _, err := deps.Self.LoadState(ctx); !errors.Is(err, self.ErrNotFound) {
		t.Fatalf("失败后状态不应存在：%v", err)
	}
	if _, err := deps.Memory.Get(ctx, "fact-alias-"+incoming.ID); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("失败后事实不应存在：%v", err)
	}
	if _, err := deps.Self.GetRelationship(ctx, incoming.ThreadID, incoming.ActorID); !errors.Is(err, self.ErrNotFound) {
		t.Fatalf("失败后关系不应存在：%v", err)
	}
	restarted := projectionManager(t, deps, now.Add(time.Hour))
	if result, err := restarted.WarmRecent(ctx, room.WarmOptions{}); err != nil || result.CatchupEvents != 1 {
		t.Fatalf("恢复应从未提交的水位回放一次：%+v %v", result, err)
	}
	expected := self.DefaultState(now).ApplyEvent(incoming, now, "fish")
	if got, err := deps.Self.LoadState(ctx); err != nil || got != expected {
		t.Fatalf("恢复后的自我状态：%+v %v", got, err)
	}
}

func TestProjectionLateNotificationAndCommitAcknowledgement(t *testing.T) {
	for _, backend := range []string{"inmem", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			deps, projection := projectionBackend(t, backend)
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			threadID := fmt.Sprintf("projection-late-%d", now.UnixNano())
			first := projectionEvent(t, ctx, deps, threadID, "first", "以后叫我 A", now.Add(-time.Second))
			last := projectionEvent(t, ctx, deps, threadID, "last", "以后叫我 B", now)
			lostAck := errors.New("提交成功后丢失确认")
			var armed atomic.Bool
			armed.Store(true)
			injected := deps
			injected.Projections = interceptedProjection{
				ProjectionStore: projection,
				after: func(p scene.Projection) error {
					if p.Event.ID == first.ID && armed.CompareAndSwap(true, false) {
						return lostAck
					}
					return nil
				},
			}
			manager := projectionManager(t, injected, now)
			if err := manager.DispatchPersisted(ctx, last); err != nil {
				t.Fatal(err)
			}
			if err := manager.Wait(ctx, threadID); !errors.Is(err, lostAck) {
				t.Fatalf("后到通知应先投影早期事件：%v", err)
			}
			snapshot, err := deps.Scenes.Load(ctx, threadID)
			if err != nil || snapshot.LastSeq != first.Seq {
				t.Fatalf("提交结果应持久化且无越序：%+v %v", snapshot, err)
			}
			manager.Close()
			reopened := projectionManager(t, deps, now.Add(time.Hour))
			for _, incoming := range []event.Event{last, first, last} {
				if err := reopened.DispatchPersisted(ctx, incoming); err != nil {
					t.Fatal(err)
				}
			}
			if err := reopened.Wait(ctx, threadID); err != nil {
				t.Fatal(err)
			}
			rel, err := deps.Self.GetRelationship(ctx, threadID, last.ActorID)
			if err != nil || rel.InteractionCount != 2 {
				t.Fatalf("已提交事件与重复通知应只记一次：%+v %v", rel, err)
			}
			fact, err := deps.Memory.Get(ctx, "fact-alias-"+first.ID)
			if err != nil || fact.Status != memory.StatusRevoked || !slices.Equal(fact.SourceEventIDs, []string{last.ID}) {
				t.Fatalf("恢复应撤回已替换的称呼事实：%+v %v", fact, err)
			}
		})
	}
}

func TestProjectionBacklogDoesNotBlockOtherThread(t *testing.T) {
	for _, backend := range []string{"inmem", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			deps, projection := projectionBackend(t, backend)
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			now := time.Now().UTC().Truncate(time.Microsecond)
			threadID := fmt.Sprintf("projection-backlog-%d", now.UnixNano())
			const size = 503
			var last event.Event
			for i := range size {
				last = projectionEvent(t, ctx, deps, threadID, fmt.Sprint(i), "测试积压", now.Add(-96*time.Hour))
			}
			entered, resume := make(chan struct{}), make(chan struct{})
			deps.Projections = interceptedProjection{
				ProjectionStore: projection,
				before: func(ctx context.Context, p scene.Projection) error {
					if p.Event.ThreadID != threadID || p.ExpectedVersion != 0 {
						return nil
					}
					close(entered)
					select {
					case <-resume:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				},
			}
			manager := projectionManager(t, deps, now)
			type outcome struct {
				result room.WarmResult
				err    error
			}
			done := make(chan outcome, 1)
			go func() {
				result, err := manager.WarmRecent(ctx, room.WarmOptions{MaxThreads: 1})
				done <- outcome{result, err}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			onlineID := threadID + "-online"
			online, err := manager.Ingest(ctx, event.Event{ID: onlineID, ThreadID: onlineID, Channel: event.ChannelLive,
				ActorID: "fixture-live-actor", AddresseeID: "fish", Kind: event.KindMessage,
				Text: "鱼在吗？", OccurredAt: now, ReceivedAt: now})
			if err != nil {
				t.Fatal(err)
			}
			if err := manager.Wait(ctx, onlineID); err != nil {
				t.Fatal(err)
			}
			if result, err := manager.Evaluate(ctx, now); err != nil || result.Opportunities != 1 {
				t.Fatalf("积压仍暂停时另一线程可以处理在线点名：%+v %v", result, err)
			}
			if snap, err := manager.Snapshot(ctx, onlineID); err != nil || snap.LastSeq != online.Event.Seq {
				t.Fatalf("在线场景水位错误：%+v %v", snap, err)
			}
			close(resume)
			select {
			case got := <-done:
				if got.err != nil || len(got.result.Skipped) != 0 || got.result.CatchupEvents != size {
					t.Fatalf("预热应跨页续接超窗线程：%+v %v", got.result, got.err)
				}
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			rel, err := deps.Self.GetRelationship(ctx, threadID, last.ActorID)
			if err != nil || rel.InteractionCount != size {
				t.Fatalf("跨页投影计数错误：%+v %v", rel, err)
			}
		})
	}
}

func projectionBackend(t *testing.T, backend string) (room.Deps, scene.ProjectionStore) {
	t.Helper()
	if backend == "postgres" {
		store, deps := projectionPG(t)
		return deps, store.Scenes
	}
	store := inmem.New()
	return room.Deps{Events: store.EventLog, Scenes: store.Scenes, Self: store.Self, Memory: store.Memory, Attention: store.Attention}, store.Scenes
}

func projectionEvent(t *testing.T, ctx context.Context, deps room.Deps, threadID, suffix, message string, at time.Time) event.Event {
	t.Helper()
	result, err := deps.Events.Append(ctx, event.Event{ID: threadID + "-" + suffix, ThreadID: threadID, Channel: event.ChannelLive,
		ActorID: "fixture-projection-actor", ActorName: "测试甲", Kind: event.KindMessage, Text: message, OccurredAt: at, ReceivedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	return result.Event
}

func TestProjectionRelationshipIsolationAndConcurrency(t *testing.T) {
	for _, backend := range []string{"inmem", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			deps, _ := projectionBackend(t, backend)
			ctx := t.Context()
			now := time.Now().UTC().Truncate(time.Microsecond)
			manager := projectionManager(t, deps, now)
			for _, hasGlobal := range []bool{false, true} {
				actorID := fmt.Sprintf("projection-actor-%d-%v", now.UnixNano(), hasGlobal)
				dmA, dmB, public := "dm-a-"+actorID, "dm-b-"+actorID, "room-"+actorID
				if hasGlobal {
					if err := deps.Self.UpdateRelationshipSummary(ctx, "", actorID, "公开名", "公开摘要", now); err != nil {
						t.Fatal(err)
					}
				}
				baseline, baselineErr := deps.Self.GetRelationship(ctx, "", actorID)
				for _, thread := range []string{dmB, public} {
					got, err := deps.Self.GetRelationship(ctx, thread, actorID)
					if got != baseline || !errors.Is(err, baselineErr) {
						t.Fatalf("首次展示回退错误，线程 %s：%+v %v", thread, got, err)
					}
				}
				const count = 12
				var group sync.WaitGroup
				for i := range count {
					group.Go(func() {
						_, err := manager.Ingest(ctx, event.Event{
							ID: fmt.Sprintf("%s-%d", dmA, i), ThreadID: dmA, Channel: event.ChannelDM,
							ActorID: actorID, ActorName: "私聊甲", Kind: event.KindMessage,
							OccurredAt: now, ReceivedAt: now,
						})
						if err != nil {
							t.Error(err)
						}
					})
					group.Go(func() {
						if err := deps.Self.UpdateRelationshipSummary(ctx, dmA, actorID, "摘要创建者", "私聊摘要", now); err != nil {
							t.Error(err)
						}
					})
				}
				group.Wait()
				if err := manager.Wait(ctx, dmA); err != nil {
					t.Fatal(err)
				}
				got, err := deps.Self.GetRelationship(ctx, dmA, actorID)
				if err != nil || got.ThreadID != dmA || got.InteractionCount != count || got.Summary != "私聊摘要" || got.DisplayName != "私聊甲" {
					t.Fatalf("并发更新应分别保留互动字段和摘要：%+v %v", got, err)
				}
				for _, thread := range []string{dmB, public} {
					channel := event.ChannelDM
					if thread == public {
						channel = event.ChannelLive
					}
					if _, err := manager.Ingest(ctx, event.Event{ID: thread, ThreadID: thread, Channel: channel,
						ActorID: actorID, ActorName: "线程独立名", Kind: event.KindMessage, OccurredAt: now, ReceivedAt: now}); err != nil {
						t.Fatal(err)
					}
					if err := manager.Wait(ctx, thread); err != nil {
						t.Fatal(err)
					}
					got, err := deps.Self.GetRelationship(ctx, thread, actorID)
					if err != nil || got.ThreadID != thread || got.InteractionCount != 1 || got.Summary != "" || got.DisplayName != "线程独立名" {
						t.Fatalf("线程新行不能继承其他关系字段：%+v %v", got, err)
					}
				}
				if got, err := deps.Self.GetRelationship(ctx, "", actorID); got != baseline || !errors.Is(err, baselineErr) {
					t.Fatalf("全局行逐字段比较失败：%+v %v", got, err)
				}
				if _, err := deps.Self.GetRelationship(ctx, dmA, actorID+"-other"); !errors.Is(err, self.ErrNotFound) {
					t.Fatalf("其他人物不应读到关系：%v", err)
				}
			}
		})
	}
}
