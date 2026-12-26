package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pg "RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	s "RaiseMyFish/internal/core/silence"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"
)

func TestPG17GateBudget(t *testing.T) {
	store, q := openSingleConnIsolatedPGForRLS(t)
	pool, err := store.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(8)
	ctx := t.Context()
	k := s.Room{Channel: event.ChannelLive, Thread: "星河夜航"}
	now := time.Now().UTC().Truncate(time.Microsecond)
	var wg sync.WaitGroup
	var wins atomic.Int32
	for range 32 {
		wg.Go(func() {
			_, ok, err := q.Reserve(ctx, k, now, 1, 1)
			if err != nil {
				t.Error(err)
			}
			if ok {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("并发成功 %d", wins.Load())
	}
	for i := range 2 {
		b, err := q.Feedback(ctx, k, now, true)
		if err != nil || !b.CooldownUntil.Equal(now.Add(s.Backoff(i))) {
			t.Fatal(b, err)
		}
	}
	restored, err := pg.NewShadowStore(store.DB).Load(ctx, k)
	if err != nil || restored.Check(now.Add(13*time.Second), 2) != "cooldown" || restored.Tokens != 2 {
		t.Fatal(restored, err)
	}
	if _, ok, err := q.Reserve(ctx, k, now.Add(13*time.Second), 2, 2); ok || err != nil {
		t.Fatal(ok, err)
	}
	// 显式 @她 直呼在普通冷却期内经 RecordDirect 放行，保留普通冷却且单调推进水位，并发安全。
	directB, err := q.RecordDirect(ctx, k, now.Add(13*time.Second), 4, 4)
	if err != nil || directB.RoomSeq != 4 || !directB.CooldownUntil.Equal(restored.CooldownUntil) {
		t.Fatalf("PG17 RecordDirect 异常: got=%+v restored=%+v err=%v", directB, restored, err)
	}
	var directWG sync.WaitGroup
	for i := range 8 {
		seq := int64(3 + i)
		directWG.Go(func() {
			if _, derr := q.RecordDirect(ctx, k, now.Add(14*time.Second), seq, seq); derr != nil {
				t.Error(derr)
			}
		})
	}
	directWG.Wait()
	afterDirect, err := q.Load(ctx, k)
	if err != nil || afterDirect.RoomSeq != 10 || !afterDirect.CooldownUntil.Equal(restored.CooldownUntil) {
		t.Fatalf("PG17 并发 RecordDirect 后水位或冷却异常: %+v err=%v", afterDirect, err)
	}
	// 普通冷却期仍在，公屏泛聊 Reserve 仍被拦截；待冷却结束后（且跳过 min_gap）泛聊恢复正常。
	if _, ok, err := q.Reserve(ctx, k, now.Add(15*time.Second), 11, 11); ok || err != nil {
		t.Fatalf("直呼后普通冷却期内泛聊仍应拦截: ok=%v err=%v", ok, err)
	}
	if b, ok, err := q.Reserve(ctx, k, now.Add(40*time.Second), 11, 11); !ok || err != nil || b.Tokens < 1 {
		t.Fatal(b, ok, err)
	}
}

func TestPG17GateQueue(t *testing.T) {
	store, q := openSingleConnIsolatedPGForRLS(t)
	pool, err := store.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(5)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	c, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	err = c.Raw(func(raw any) error {
		conn := raw.(*stdlib.Conn).Conn()
		if _, err := conn.Exec(ctx, "LISTEN moyu_events"); err != nil {
			return err
		}
		defer func() {
			if _, err := conn.Exec(ctx, "UNLISTEN moyu_events"); err != nil {
				t.Error(err)
			}
		}()
		e := event.Event{ID: "evt-wind", Domain: event.System, Kind: event.KindRouteDegraded, Scope: event.ScopeSystem, ThreadID: "星河夜航", Channel: event.ChannelLive,
			RawPayload: json.RawMessage(`{"stack":"` + strings.Repeat("深海", 3000) + `"}`), PublicSummary: "Strong→Fast"}
		for range 2 {
			if err := q.Enqueue(ctx, "鱼塘主人", e); err != nil {
				return err
			}
		}
		notice, err := conn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		if notice.Payload != e.ID {
			return errors.New("通知未严格限制为事件 ID")
		}
		res, err := store.Events.Append(ctx, e)
		if err != nil {
			return err
		}
		if res.Event.Domain != event.System || res.Event.PublicSummary != "当前服务有些不稳定" || res.Event.RawPayload != nil {
			return errors.New("日志投影错误")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	second := event.Event{ID: "evt-wave", ThreadID: "星河夜航", Channel: event.ChannelLive, Text: "晚霞好美"}
	if err := q.Enqueue(ctx, "海盐泡芙", second); err != nil {
		t.Fatal(err)
	}
	tx := store.DB.WithContext(ctx).Begin()
	defer tx.Rollback()
	if err := tx.Exec("SELECT id FROM event_outbox WHERE id='evt-wind' FOR UPDATE").Error; err != nil {
		t.Fatal(err)
	}
	d, err := q.Claim(ctx)
	if err != nil || d.Event.ID != second.ID {
		t.Fatal(d, err)
	}
	if err := q.Finish(ctx, d, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback().Error; err != nil {
		t.Fatal(err)
	}
	old, err := q.Claim(ctx)
	if err != nil || old.Event.ID != "evt-wind" || old.Event.Text != "当前服务有些不稳定" {
		t.Fatal(old, err)
	}
	if err := store.DB.Exec("UPDATE event_outbox SET lease_until=now()-interval '1 second' WHERE id='evt-wind'").Error; err != nil {
		t.Fatal(err)
	}
	fresh, err := q.Claim(ctx)
	if err != nil || fresh.Token == old.Token {
		t.Fatal(err)
	}
	if q.Finish(ctx, old, time.Time{}) == nil {
		t.Fatal("过期持有者不能确认")
	}
	if err := q.Finish(ctx, fresh, time.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	again, err := q.Claim(ctx)
	if err != nil || !again.Reconsider {
		t.Fatal(again, err)
	}
	if err := q.Finish(ctx, again, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Claim(ctx); !errors.Is(err, event.ErrNotFound) {
		t.Fatal(err)
	}
	for _, table := range []string{"gate_decision_log", "room_cooldown_state", "event_outbox"} {
		err := q.WithScopedTx(ctx, person.Audience{}, func(tx *gorm.DB) error { return tx.Exec("SELECT * FROM " + table).Error })
		if err == nil || !strings.Contains(err.Error(), "42501") {
			t.Fatal(table, err)
		}
	}
}

func TestPG17GateAudit(t *testing.T) {
	store, _ := openSingleConnIsolatedPGForRLS(t)
	a := pg.NewGateAudit(store.DB)
	defer a.Close()
	d := s.Decision{ID: "evt-snow", Owner: "海盐泡芙", Room: s.Room{Channel: event.ChannelLive, Thread: "星河夜航"}, Scope: event.ScopeRoom, Domain: event.Conversation, Stage: "rule_hard", Action: "stay_silent", Reason: "budget", Shadow: true}
	count := func() int {
		var n int
		if err := store.DB.Raw("SELECT count(*) FROM gate_decision_log WHERE shadow_mode AND silence_reason='budget'").Row().Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for range 101 {
		if !a.Record(d) {
			t.Fatal("提前丢弃")
		}
	}
	deadline := time.Now().Add(4 * time.Second)
	for count() < 101 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if count() != 101 {
		t.Fatal("未定时刷盘", a.Close())
	}
	for range 17 {
		a.Record(d)
	}
	if err := a.Close(); err != nil || a.Dropped() != 0 || count() != 118 || a.Record(d) {
		t.Fatal(err, a.Dropped(), count())
	}
}

func TestPG17GateDebounce(t *testing.T) {
	store, q := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	for _, text := range []string{"我今天", "终于学会游泳了"} {
		e := event.Event{Scope: event.ScopeUserPrivate, Channel: event.ChannelDM, ThreadID: "潮汐来信", ActorID: "海盐泡芙", Text: text, OccurredAt: time.Now()}
		if err := q.Enqueue(ctx, "海盐泡芙", e); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := q.Claim(ctx); !errors.Is(err, event.ErrNotFound) {
		t.Fatal(err)
	}
	if err := store.DB.Exec("UPDATE event_outbox SET available_at=now()").Error; err != nil {
		t.Fatal(err)
	}
	d, err := q.Claim(ctx)
	if err != nil || d.Event.Text != "我今天\n终于学会游泳了" {
		t.Fatal(d, err)
	}
	if _, err := q.Claim(ctx); !errors.Is(err, event.ErrNotFound) {
		t.Fatal(err)
	}
}
