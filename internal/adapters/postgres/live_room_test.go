package postgres

import (
	"context"
	"fmt"
	"testing"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
)

func TestPostgresLiveRoomOpportunityPersistence(t *testing.T) {
	ctx := context.Background()
	store := integrationStore(t)
	defer store.Close()
	now := time.Now().UTC().Truncate(time.Microsecond)
	suffix := fmt.Sprint(now.UnixNano())
	thread := "live:scope-" + suffix
	for _, obs := range []perception.Observation{
		{ID: "public-" + suffix, ThreadID: thread, Scope: event.ScopeRoom, Modality: perception.ModalityVideo},
		{ID: "private-" + suffix, ThreadID: thread, Scope: event.ScopeUserPrivate, Modality: perception.ModalityVideo},
		{ID: "audio-" + suffix, ThreadID: thread, Scope: event.ScopePublic, Modality: perception.ModalityAudio},
		{ID: "other-" + suffix, ThreadID: thread + "-other", Scope: event.ScopePublic, Modality: perception.ModalityImage},
	} {
		obs.Start, obs.End = now.Add(-time.Second), now
		if err := store.Perception.SaveObservation(ctx, obs); err != nil {
			t.Fatal(err)
		}
	}
	q := perception.VisualQuery{ThreadID: thread, Since: now.Add(-time.Second), Until: now, Limit: 1}
	rows, err := store.Perception.PublicVisualObservations(ctx, q)
	if err != nil || len(rows) != 1 || rows[0].ID != "public-"+suffix || !rows[0].End.Equal(now) {
		t.Fatalf("公开视觉查询越权或漏结果：%+v，%v", rows, err)
	}
	q.ID = "private-" + suffix
	if rows, err := store.Perception.PublicVisualObservations(ctx, q); err != nil || len(rows) != 0 {
		t.Fatalf("按 ID 查找仍须过滤私密来源：%+v，%v", rows, err)
	}
	op := attention.Opportunity{
		ID: "room-persist-" + suffix, ThreadID: thread, Channel: event.ChannelLive, Mode: action.ModeFast,
		Kind: attention.KindLiveRoom, ObservationID: "public-" + suffix, EventIDs: []string{"a", "b"},
		Status: attention.StatusOpen, Deadline: now.Add(time.Second), CreatedAt: now, Reason: "可核对的同题证据",
	}
	if err := store.Attention.SaveOpportunity(ctx, op); err != nil {
		t.Fatal(err)
	}
	if _, claimed, err := store.Attention.ClaimOpportunity(ctx, op.ID, now); err != nil || !claimed {
		t.Fatalf("机会应只领取一次：%v，%v", claimed, err)
	}
	if err := store.Attention.MarkOpportunity(ctx, op.ID, attention.StatusExpired, attention.ExpiredBeforeContext); err != nil {
		t.Fatal(err)
	}
	duplicate := op
	duplicate.Deadline = now.Add(time.Minute)
	duplicate.EventIDs = []string{"other"}
	if err := store.Attention.SaveOpportunity(ctx, duplicate); err != nil {
		t.Fatal(err)
	}
	loaded, claimed, err := store.Attention.ClaimOpportunity(ctx, op.ID, now.Add(time.Minute))
	if err != nil || claimed || loaded.Status != attention.StatusExpired || loaded.LastError != attention.ExpiredBeforeContext ||
		!loaded.Deadline.Equal(op.Deadline) || len(loaded.EventIDs) != 2 || loaded.ObservationID != op.ObservationID {
		t.Fatalf("重复写入不得重开过期机会或改写证据：%+v，%v", loaded, err)
	}
	// 只按旧版列写入，验证迁移默认值与旧记录读取语义。
	id := "old-op-" + suffix
	if err := store.DB.WithContext(ctx).Exec(`INSERT INTO reply_opportunity
		(id,thread_id,channel,salience,deadline,mode,status,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,?)`, id, thread, "live", 1, now, "fast", "open", now, now).Error; err != nil {
		t.Fatal(err)
	}
	old, err := store.Attention.GetOpportunity(ctx, id)
	if err != nil || old.Kind != "" || old.ExpiredAt(now.Add(time.Second)) {
		t.Fatalf("旧机会继续按既有语义处理：%+v，%v", old, err)
	}
}
