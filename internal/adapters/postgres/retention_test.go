package postgres

import (
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestRuntimeRetentionAndWarmQuery(t *testing.T) {
	s := isolatedJobStore(t, "runtime_retention")
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Second)
	cut := now.Add(-24 * time.Hour)
	old := cut.Add(-time.Second)
	db := s.DB.WithContext(ctx)
	if rows, err := s.Actions.RecentAcknowledged(ctx, cut, now, 512); err != nil || len(rows) != 0 {
		t.Fatalf("空库 %d %v", len(rows), err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if err := db.Exec(query, args...).Error; err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO context_snapshot SELECT i::text,'t',1,1,'{}','{}','',CASE WHEN i=3 THEN ?::timestamptz ELSE ?::timestamptz END FROM generate_series(1,3)i`, cut, old)
	shadow := NewShadowStore(s.DB)
	if err := shadow.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
		return tx.Exec(`INSERT INTO gate_decision_log(created_at,event_id,domain,scope,channel,owner_person_id,thread_id,gate_stage,decision)
SELECT CASE WHEN i=3 THEN ?::timestamptz ELSE ?::timestamptz END,i::text,'conversation','room','live','u','t','rule_hard','speak' FROM generate_series(1,3)i`, cut, old).Error
	}); err != nil {
		t.Fatal(err)
	}
	for _, status := range []string{"acked", "dead", "unknown", "sending", "retry_wait", "committed", "waiting_approval", "recent", "unfinished", "future"} {
		state := status
		at := old
		finish := any(old)
		switch status {
		case "recent":
			state = "acked"
			at = now
		case "future":
			state = "acked"
			at = now.Add(time.Hour)
		case "unfinished":
			state = "dead"
			finish = nil
		}
		exec(`INSERT INTO action(id,idempotency_key,thread_id,channel,actor_id,text,mode,status,created_at,updated_at,acked_at)
VALUES(?,?,'t','live','fish','测试','fast',?,?,?,?)`, status, status, state, old, at, at)
		exec(`INSERT INTO delivery_attempt(id,action_id,number,status,channel,started_at,finished_at) VALUES(?,?,1,'done','live',?,?)`, status, status, old, finish)
	}
	for i := range 3 {
		n, err := s.CleanupBatch(ctx, cut, cut, cut, 1)
		if err != nil || n != min(1, 2-i) {
			t.Fatalf("批次 %d 行数 %d %v", i, n, err)
		}
		var counts struct{ Snaps, Logs, Tries, Actions int }
		if err := shadow.withSystemTx(ctx, nil, func(tx *gorm.DB) error {
			return tx.Raw(`SELECT (SELECT count(*) FROM context_snapshot) snaps,(SELECT count(*) FROM gate_decision_log) logs,(SELECT count(*) FROM delivery_attempt) tries,(SELECT count(*) FROM action) actions`).Scan(&counts).Error
		}); err != nil {
			t.Fatal(err)
		}
		removed := min(2, i+1)
		if counts.Snaps != 3-removed || counts.Logs != 3-removed || counts.Tries != 10-removed || counts.Actions != 10 {
			t.Fatalf("批次 %d %+v", i, counts)
		}
	}
	var ids []string
	if err := db.Raw("SELECT id FROM delivery_attempt WHERE id IN ('acked','dead')").Scan(&ids).Error; err != nil || len(ids) > 0 {
		t.Fatalf("过期终态 %v %v", ids, err)
	}
	rows, err := s.Actions.RecentAcknowledged(ctx, cut, now, 1)
	if err != nil || len(rows) != 1 || rows[0].ID != "recent" || !rows[0].Said() || !rows[0].AckedAt.Equal(now) {
		t.Fatalf("预热查询 %d %v", len(rows), err)
	}
}
