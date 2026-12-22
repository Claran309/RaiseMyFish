package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"gorm.io/gorm"

	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/selfperception"
)

// TestPG17SelfStateSnapshotMigrationAndForceRLS 验证 Review Focus #1：
// 1. 0021 迁移启用 ENABLE + FORCE ROW LEVEL SECURITY 并仅授予 companion_app 只读 SELECT；
// 2. companion_app 无 GUC 时 fail-closed 返回 0 行，写操作一律被 42501 拒绝；
// 3. WithScopedTx 单连接池复用下严格隔离 public / room / user_private / system，公共/房间/普通私聊绝不可读 scope='system'；
// 4. state_hash 规范化零变更短路与明文凭据拦截。
func TestPG17SelfStateSnapshotMigrationAndForceRLS(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)

	// 1. 验证 pg_class RLS / FORCE RLS 开关与最小权限
	var rlsEnabled, rlsForced bool
	if err := store.DB.WithContext(ctx).Raw(`
		SELECT c.relrowsecurity, c.relforcerowsecurity
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relname = 'self_state_snapshot'
	`).Row().Scan(&rlsEnabled, &rlsForced); err != nil {
		t.Fatalf("查询 self_state_snapshot RLS 状态失败: %v", err)
	}
	if !rlsEnabled || !rlsForced {
		t.Fatalf("self_state_snapshot 必须启用 ENABLE + FORCE RLS: enabled=%v forced=%v", rlsEnabled, rlsForced)
	}

	// 验证 companion_app 写权限被 42501 拒绝
	for _, stmt := range []string{
		`INSERT INTO self_state_snapshot(snapshot_key,domain,state_hash,state_json,observed_at) VALUES ('bad','system','abc','{}'::jsonb,now())`,
		`UPDATE self_state_snapshot SET state_hash='hacked'`,
		`DELETE FROM self_state_snapshot`,
	} {
		err := shadow.WithScopedTx(ctx, p.Audience{}, func(tx *gorm.DB) error {
			return tx.Exec(stmt).Error
		})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || (pgErr.Code != "42501" && pgErr.Code != "25006") {
			t.Fatalf("companion_app 执行写语句 %q 应返回 42501/25006，实际: %v", stmt, err)
		}
	}

	// 2. 准备受众身份：verified owner、verified alice、verified bob
	ownerAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "synth-owner-dm"}
	aliceAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "synth-alice-dm"}
	bobAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "synth-bob-dm"}

	if _, err := shadow.ResolveOrCreate(ctx, ownerAcc); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.Bind(ctx, p.Change{
		Account: ownerAcc, Version: 1, Operator: p.OwnerID, Reason: "test_owner_bind", At: now,
	}, p.OwnerID, true); err != nil {
		t.Fatal(err)
	}
	aliceIdent, err := shadow.ResolveOrCreate(ctx, aliceAcc)
	if err != nil {
		t.Fatal(err)
	}
	aliceIdent, err = shadow.Bind(ctx, p.Change{
		Account: aliceAcc, Version: aliceIdent.Version, Operator: p.OwnerID, Reason: "test_alice_priv", At: now,
	}, aliceIdent.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}
	bobIdent, err := shadow.ResolveOrCreate(ctx, bobAcc)
	if err != nil {
		t.Fatal(err)
	}
	bobIdent, err = shadow.Bind(ctx, p.Change{
		Account: bobAcc, Version: bobIdent.Version, Operator: p.OwnerID, Reason: "test_bob_priv", At: now,
	}, bobIdent.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}

	// 3. 写入四层作用域快照，并校验 state_hash 规范化零变更短路与凭据拦截
	res1, err := shadow.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   "system:heartbeat",
		Domain:        event.System,
		Scope:         event.ScopeSystem,
		OwnerPersonID: p.OwnerID,
		Channel:       event.ChannelSystem,
		StateJSON:     json.RawMessage(`{"b":2,"a":"sys-canary-0021"}`),
		ObservedAt:    now,
		UpdatedAt:     now,
	})
	if err != nil || !res1.Changed || res1.Previous != nil {
		t.Fatalf("首次写入 system 快照异常: res=%+v err=%v", res1, err)
	}
	// 等价 JSON（键顺序与空白不同）必须触发 state_hash 零变更短路
	resShort, err := shadow.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey:   "system:heartbeat",
		Domain:        event.System,
		Scope:         event.ScopeSystem,
		OwnerPersonID: p.OwnerID,
		Channel:       event.ChannelSystem,
		StateJSON:     json.RawMessage(`{ "a": "sys-canary-0021", "b": 2 }`),
		ObservedAt:    now.Add(time.Minute),
		UpdatedAt:     now.Add(time.Minute),
	})
	if err != nil || resShort.Changed || resShort.Previous == nil || resShort.Snapshot.StateHash != res1.Snapshot.StateHash {
		t.Fatalf("等价 JSON 应触发 state_hash 零变更短路: res=%+v err=%v", resShort, err)
	}
	// 明文凭据必须被拦截
	if _, err := shadow.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey: "system:secret", Domain: event.System,
		StateJSON: json.RawMessage(`{"cookie":"SESSDATA=leak"}`), ObservedAt: now,
	}); !errors.Is(err, self.ErrUnsafeSnapshotPayload) {
		t.Fatalf("含 Cookie 的快照必须被拒绝: %v", err)
	}

	// 同时写入一条使用默认 owner_person_id='' 的 SQL 原生 system 行，验证 RLS 同样阻断公开会话且向已验证主人放行
	if err := store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT set_config('app.system_context','shadow_write',true)").Error; err != nil {
			return err
		}
		return tx.Exec(`INSERT INTO self_state_snapshot(snapshot_key,domain,state_hash,state_json,observed_at)
			VALUES ('system:default_owner','system','deadbeef','{"kind":"default-sys"}'::jsonb,?)`, now).Error
	}); err != nil {
		t.Fatalf("插入默认 system 快照失败: %v", err)
	}

	seedSnapshots := []self.StateSnapshot{
		{
			SnapshotKey: "env:public_marker", Domain: event.Environment, Scope: event.ScopePublic,
			StateJSON: json.RawMessage(`{"segment":"morning"}`), ObservedAt: now, UpdatedAt: now,
		},
		{
			SnapshotKey: "env:room_a", Domain: event.Environment, Scope: event.ScopeRoom,
			Channel: event.ChannelLive, ThreadID: "live:room:A",
			StateJSON: json.RawMessage(`{"room":"A"}`), ObservedAt: now, UpdatedAt: now,
		},
		{
			SnapshotKey: "acc:alice_priv", Domain: event.Account, Scope: event.ScopeUserPrivate,
			OwnerPersonID: aliceIdent.PersonID,
			StateJSON:     json.RawMessage(`{"owner":"alice"}`), ObservedAt: now, UpdatedAt: now,
		},
	}
	for _, s := range seedSnapshots {
		if _, err := shadow.UpsertSnapshot(ctx, s); err != nil {
			t.Fatalf("写入种子快照 %s 失败: %v", s.SnapshotKey, err)
		}
	}

	// 4. 无 GUC 直接切换 companion_app 必须 fail-closed 返回 0 行
	var noGUCCount int
	if err := store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET LOCAL ROLE companion_app").Error; err != nil {
			return err
		}
		return tx.Raw("SELECT count(*) FROM self_state_snapshot").Row().Scan(&noGUCCount)
	}); err != nil {
		t.Fatalf("无 GUC companion_app 查询报错: %v", err)
	}
	if noGUCCount != 0 {
		t.Fatalf("无 GUC companion_app 必须 fail-closed 返回 0 行，实际: %d", noGUCCount)
	}

	// 5. WithScopedTx 单连接池受众隔离矩阵
	listKeys := func(aud p.Audience) map[string]bool {
		t.Helper()
		list, err := shadow.ListVisibleSnapshots(ctx, aud, "", 50)
		if err != nil {
			t.Fatalf("ListVisibleSnapshots 失败: %v", err)
		}
		m := make(map[string]bool, len(list))
		for _, item := range list {
			m[item.SnapshotKey] = true
		}
		return m
	}

	// 5a. 公共受众：只见 public，绝不可见 system / room / user_private
	pubKeys := listKeys(p.Audience{})
	if !pubKeys["env:public_marker"] || pubKeys["system:heartbeat"] || pubKeys["system:default_owner"] || pubKeys["env:room_a"] || pubKeys["acc:alice_priv"] {
		t.Fatalf("公共受众快照可见性越权: %+v", pubKeys)
	}
	if _, err := shadow.GetVisibleSnapshot(ctx, p.Audience{}, "system:heartbeat"); !errors.Is(err, self.ErrNotFound) {
		t.Fatalf("公共受众 GetVisibleSnapshot 不得读取 scope=system: %v", err)
	}

	// 5b. 房间 A 受众：只见 public + room A，绝不可见 system / user_private
	roomAAud := p.Audience{Account: p.Account{Channel: event.ChannelLive, ExternalUserID: "v1"}, ThreadID: "live:room:A"}
	roomAKeys := listKeys(roomAAud)
	if !roomAKeys["env:public_marker"] || !roomAKeys["env:room_a"] || roomAKeys["system:heartbeat"] || roomAKeys["acc:alice_priv"] {
		t.Fatalf("房间 A 快照可见性异常: %+v", roomAKeys)
	}
	// 房间 B 受众：不可见 room A
	roomBAud := p.Audience{Account: p.Account{Channel: event.ChannelLive, ExternalUserID: "v1"}, ThreadID: "live:room:B"}
	if listKeys(roomBAud)["env:room_a"] {
		t.Fatal("房间 B 绝不可读取房间 A 快照")
	}

	// 5c. 普通已验证私聊 Alice：见 public + alice_priv，绝不可见 system
	aliceAud := p.Audience{Account: aliceAcc, PersonID: aliceIdent.PersonID, ThreadID: "dm:fish:alice", IsPrivate: true, AllowPrivateChannel: true}
	aliceKeys := listKeys(aliceAud)
	if !aliceKeys["env:public_marker"] || !aliceKeys["acc:alice_priv"] || aliceKeys["system:heartbeat"] || aliceKeys["system:default_owner"] {
		t.Fatalf("普通私聊 Alice 不得读取 scope=system: %+v", aliceKeys)
	}
	// 普通已验证私聊 Bob：绝不可见 alice_priv 或 system
	bobAud := p.Audience{Account: bobAcc, PersonID: bobIdent.PersonID, ThreadID: "dm:fish:bob", IsPrivate: true, AllowPrivateChannel: true}
	bobKeys := listKeys(bobAud)
	if bobKeys["acc:alice_priv"] || bobKeys["system:heartbeat"] {
		t.Fatalf("跨用户私聊 Bob 发生越权读取: %+v", bobKeys)
	}

	// 5d. 伪造主人（未通过数据库身份复核）：绝不可见 system
	spoofOwner := p.Audience{Account: p.Account{Channel: event.ChannelDM, ExternalUserID: "fake-owner"}, PersonID: p.OwnerID, ThreadID: "dm:fish:fake", IsPrivate: true, AllowPrivateChannel: true}
	if listKeys(spoofOwner)["system:heartbeat"] {
		t.Fatal("未通过数据库身份复核的伪造主人绝不可见 scope=system")
	}

	// 5e. 已验证主人：可见 system:heartbeat + system:default_owner + public，不可见 alice_priv（非本人）
	ownerAud := p.Audience{Account: ownerAcc, PersonID: p.OwnerID, ThreadID: "dm:fish:owner", IsPrivate: true, AllowPrivateChannel: true}
	ownerKeys := listKeys(ownerAud)
	if !ownerKeys["system:heartbeat"] || !ownerKeys["system:default_owner"] || !ownerKeys["env:public_marker"] {
		t.Fatalf("已验证主人应可见 scope=system 快照: %+v", ownerKeys)
	}
	if ownerKeys["acc:alice_priv"] {
		t.Fatalf("主人受众按 owner_person_id 约束不应读取他人 user_private 快照: %+v", ownerKeys)
	}
	// 单连接池再次切回公共受众，验证零 GUC 残留串味
	if listKeys(p.Audience{})["system:heartbeat"] {
		t.Fatal("单连接池复用后发生 GUC 串味泄露")
	}
}

// TestPG17OutboxMultiDomainIsolation 验证 Review Focus #2：
// event_outbox 上 conversation 与 system/account/environment 的双游标隔离、租约校验及 companion_app 零访问。
func TestPG17OutboxMultiDomainIsolation(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Now().UTC()

	// 入队：1 条 conversation、2 条 M3.5 Context-Only（system + environment）、1 条预留 account、1 条旧 M3 bili.follower_delta
	if _, err := store.Events.AppendQueued(ctx, "viewer-a", event.Event{
		ID: "pg-conv-1", DedupeKey: "pg-conv-1", Domain: event.Conversation, Kind: event.KindMessage,
		Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:room:1",
		ActorID: "viewer-a", Text: "你好呀", OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Events.AppendQueued(ctx, p.OwnerID, event.Event{
		ID: "pg-sys-cap", DedupeKey: "pg-sys-cap", Domain: event.System, Kind: event.KindSystemCapabilityChanged,
		Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:self",
		Severity: 2, Tags: []string{"+tool:web_search"}, OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Events.AppendQueued(ctx, p.OwnerID, event.Event{
		ID: "pg-env-seg", DedupeKey: "pg-env-seg", Domain: event.Environment, Kind: event.KindEnvTimeSegmentChanged,
		Scope: event.ScopePublic, Channel: event.ChannelSystem, ThreadID: "environment:clock",
		Severity: 1, Delta: event.TimeSegmentNoon, OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Events.AppendQueued(ctx, p.OwnerID, event.Event{
		ID: "pg-acc-prof", DedupeKey: "pg-acc-prof", Domain: event.Account, Kind: event.KindAccountProfileChanged,
		Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "account:self",
		Severity: 2, Tags: []string{"face"}, OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Events.AppendQueued(ctx, p.OwnerID, event.Event{
		ID: "pg-m3-follower", DedupeKey: "pg-m3-follower", Domain: event.Account, Kind: event.KindFollowerDelta,
		Scope: event.ScopePublic, Channel: event.ChannelLive, ThreadID: "live:room:1",
		Severity: 1, Delta: 5, OccurredAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. SelfExperienceIngestor 游标（ClaimSelf）：消费 4 条非对话域事件，绝不触碰 pg-conv-1
	selfIDs := map[string]bool{}
	var firstSelf event.Delivery
	for {
		d, err := shadow.ClaimSelf(ctx)
		if errors.Is(err, event.ErrNotFound) {
			break
		}
		if err != nil {
			t.Fatalf("ClaimSelf 失败: %v", err)
		}
		if d.Event.Domain == event.Conversation {
			t.Fatalf("ClaimSelf 绝不可认领 conversation 事件: %+v", d)
		}
		if firstSelf.Event.ID == "" {
			firstSelf = d
			// 伪造租约令牌确认必须失败
			bad := d
			bad.Token = "forged-token"
			if err := shadow.FinishSelf(ctx, bad); err == nil {
				t.Fatal("错误租约令牌 FinishSelf 必须失败")
			}
		}
		selfIDs[d.Event.ID] = true
		if err := shadow.FinishSelf(ctx, d); err != nil {
			t.Fatalf("FinishSelf 失败: %v", err)
		}
	}
	if len(selfIDs) != 4 || !selfIDs["pg-sys-cap"] || !selfIDs["pg-env-seg"] || !selfIDs["pg-acc-prof"] || !selfIDs["pg-m3-follower"] {
		t.Fatalf("ClaimSelf 认领集合不符: %+v", selfIDs)
	}

	// 2. silence.Gate 游标（Claim）：仍然完整认领 pg-conv-1 与旧 M3 pg-m3-follower，绝不认领 M3.5 Context-Only 事件
	gateIDs := map[string]bool{}
	for {
		d, err := shadow.Claim(ctx)
		if errors.Is(err, event.ErrNotFound) {
			break
		}
		if err != nil {
			t.Fatalf("Claim 失败: %v", err)
		}
		gateIDs[d.Event.ID] = true
		if err := shadow.Finish(ctx, d, time.Time{}); err != nil {
			t.Fatalf("Finish 失败: %v", err)
		}
	}
	if len(gateIDs) != 2 || !gateIDs["pg-conv-1"] || !gateIDs["pg-m3-follower"] {
		t.Fatalf("silence.Gate 认领集合异常: %+v", gateIDs)
	}

	// 3. companion_app 仍然无法读取 event_outbox（42501）
	err := shadow.WithScopedTx(ctx, p.Audience{}, func(tx *gorm.DB) error {
		return tx.Exec("SELECT self_status FROM event_outbox").Error
	})
	if err == nil || !strings.Contains(err.Error(), "42501") {
		t.Fatalf("companion_app 读取 event_outbox 必须被 42501 阻断，实际: %v", err)
	}
}

// TestPG17FoldedEventPreservesIdentityAndSeqAlignment (P1-02 回归):
// 验证折叠后的 outbox 投递保留首事件完整身份 (ID, DedupeKey, Seq)，与 event_log / cog_experience / Covered 严格一致。
func TestPG17FoldedEventPreservesIdentityAndSeqAlignment(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Now().UTC()

	res1, err := store.Events.AppendQueued(ctx, p.OwnerID, event.Event{
		ID: "pg-fold-1", DedupeKey: "pg-fold-1", Domain: event.System, Kind: event.KindSystemRoutingDegraded,
		Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:routing",
		Severity: 1, Delta: 30, CoalesceKey: "sys:route:strong", WindowSeconds: 300, OccurredAt: now,
	})
	if err != nil || !res1.Inserted {
		t.Fatalf("入队首事件失败: res=%+v err=%v", res1, err)
	}
	res2, err := store.Events.AppendQueued(ctx, p.OwnerID, event.Event{
		ID: "pg-fold-2", DedupeKey: "pg-fold-2", Domain: event.System, Kind: event.KindSystemRoutingDegraded,
		Scope: event.ScopeSystem, Channel: event.ChannelSystem, ThreadID: "system:routing",
		Severity: 2, Delta: 150, CoalesceKey: "sys:route:strong", WindowSeconds: 300, OccurredAt: now.Add(time.Second),
	})
	if err != nil || !res2.Inserted || res2.Event.Seq <= res1.Event.Seq {
		t.Fatalf("入队次事件失败: res=%+v err=%v", res2, err)
	}

	// 将固定窗推进至到期
	if err := store.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT set_config('app.system_context','shadow_write',true)").Error; err != nil {
			return err
		}
		return tx.Exec("UPDATE event_outbox SET available_at=now()-interval '1 second' WHERE id=?", res1.Event.ID).Error
	}); err != nil {
		t.Fatal(err)
	}

	d, err := shadow.ClaimSelf(ctx)
	if err != nil {
		t.Fatalf("ClaimSelf 失败: %v", err)
	}
	if d.Event.ID != res1.Event.ID || d.Event.Seq != res1.Event.Seq || d.Event.Severity != 2 || d.Event.Delta != 150 {
		t.Fatalf("P1-02 违约：折叠事件身份与 Seq 错配: got=(id=%s seq=%d sev=%d delta=%d) want=(id=%s seq=%d)",
			d.Event.ID, d.Event.Seq, d.Event.Severity, d.Event.Delta, res1.Event.ID, res1.Event.Seq)
	}
	if err := shadow.FinishSelf(ctx, d); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.ClaimSelf(ctx); !errors.Is(err, event.ErrNotFound) {
		t.Fatalf("被折叠的次事件不应再次出队: err=%v", err)
	}

	// 核验 event_log 中真实存在 (d.Event.ID, d.Event.Seq)，且 Covered(ev1) 为 true
	logged, err := store.Events.Get(ctx, d.Event.ID)
	if err != nil || logged.Seq != d.Event.Seq {
		t.Fatalf("折叠投递 (ID, Seq) 与 event_log 不一致: logged=%+v d=%+v err=%v", logged, d.Event, err)
	}
	covered, err := shadow.Covered(ctx, logged)
	if err != nil || !covered {
		t.Fatalf("非对话域事件 Covered 应返回 true 避免旧 shadowcog 重复覆盖: covered=%v err=%v", covered, err)
	}
}

// TestPG17IdleMilestoneDoesNotOverwritePrivateDMThread (P1-03 回归):
// 验证真实私聊线程经历 6h/24h/72h 静默阶梯事件后，thread.private / kind / peer_id 保持完好不被覆写。
func TestPG17IdleMilestoneDoesNotOverwritePrivateDMThread(t *testing.T) {
	store, _ := openSingleConnIsolatedPGForRLS(t)
	ctx := t.Context()
	now := time.Now().UTC()

	const dmThread = "dm:fish:alice-p103"
	if _, err := store.Events.Append(ctx, event.Event{
		ID: "dm-real-1", DedupeKey: "dm-real-1", Domain: event.Conversation, Kind: event.KindMessage,
		Scope: event.ScopeUserPrivate, Channel: event.ChannelDM, ThreadID: dmThread,
		ActorID: "alice-p103", ActorName: "Alice", Text: "晚上好", OccurredAt: now, ReceivedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	for _, hours := range []int64{6, 24, 72} {
		if _, err := store.Events.AppendQueued(ctx, p.OwnerID, event.Event{
			ID: "idle-dm-" + string(rune('a'+hours%26)), DedupeKey: "env:idle:dm:" + dmThread + ":" + string(rune('a'+hours%26)),
			Domain: event.Environment, Kind: event.KindEnvChannelIdleMilestone,
			Scope: event.ScopeSystem, Channel: event.ChannelDM, ThreadID: dmThread,
			Severity: 1, Delta: hours, OccurredAt: now.Add(time.Duration(hours) * time.Hour),
		}); err != nil {
			t.Fatalf("写入 %dh 静默事件失败: %v", hours, err)
		}
	}

	var row struct {
		Kind    string
		Channel string
		PeerID  string
		Private bool
	}
	if err := store.DB.WithContext(ctx).Raw("SELECT kind,channel,peer_id,private FROM thread WHERE id=?", dmThread).Scan(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.Kind != "dm" || row.Channel != "dm" || row.PeerID != "alice-p103" || !row.Private {
		t.Fatalf("P1-03 违约：私聊线程属性被静默事件覆写: %+v", row)
	}
}

// TestPG17CompareAndSwapConcurrentFirstCreate (P1-R2-03 回归):
// 多连接并发对不存在的 snapshot_key 执行 expectedHash=="" 的首次 CAS 创建时，
// 必须严格只有 1 个调用方返回 swapped=true，且数据库落盘值与胜出者一致、不被并发覆写。
func TestPG17CompareAndSwapConcurrentFirstCreate(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	pool, err := store.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(8)
	ctx := t.Context()
	now := time.Now().UTC()

	const key = "env:idle:dm:dm:fish:concurrent-create"
	const workers = 16
	start := make(chan struct{})
	var wins atomic.Int32
	var winWorker atomic.Int64
	var winHash atomic.Value
	var wg sync.WaitGroup

	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			body := fmt.Sprintf(`{"worker":%d}`, idx)
			res, swapped, cerr := shadow.CompareAndSwapSnapshot(ctx, "", self.StateSnapshot{
				SnapshotKey:   key,
				Domain:        event.Environment,
				Scope:         event.ScopeSystem,
				OwnerPersonID: p.OwnerID,
				Channel:       event.ChannelDM,
				ThreadID:      "dm:fish:concurrent-create",
				StateJSON:     json.RawMessage(body),
				ObservedAt:    now,
				UpdatedAt:     now,
			})
			if cerr != nil {
				t.Errorf("worker %d CAS 异常: %v", idx, cerr)
				return
			}
			if swapped {
				wins.Add(1)
				winWorker.Store(int64(idx))
				winHash.Store(res.Snapshot.StateHash)
			}
		}(i)
	}
	close(start)
	wg.Wait()

	if wins.Load() != 1 {
		t.Fatalf("P1-R2-03 违约：并发首次 CAS 创建只允许恰好 1 次成功，实际成功 %d 次", wins.Load())
	}
	stored, err := shadow.GetSnapshot(ctx, key)
	if err != nil {
		t.Fatalf("读取胜出快照失败: %v", err)
	}
	wantHash, _ := winHash.Load().(string)
	if stored.StateHash != wantHash {
		t.Fatalf("P1-R2-03 违约：胜出快照哈希被并发覆写: stored=%s winner=%s", stored.StateHash, wantHash)
	}
	var gotBody struct {
		Worker int64 `json:"worker"`
	}
	if err := json.Unmarshal(stored.StateJSON, &gotBody); err != nil {
		t.Fatalf("解析落盘快照 JSON 失败: %v (raw=%s)", err, string(stored.StateJSON))
	}
	if gotBody.Worker != winWorker.Load() {
		t.Fatalf("P1-R2-03 违约：胜出快照内容被并发覆写: stored.worker=%d winner=%d", gotBody.Worker, winWorker.Load())
	}
}

// TestPG17IdleMilestoneNotifyOpaqueID (P1-R2-01 回归):
// 验证私聊线程静默阶梯事件写入 PG17 event_outbox 触发 pg_notify('moyu_events', e.ID) 时，
// 通知载荷为不透明短 ID，绝不包含原始私聊 ThreadID、合成账号或 UID。
func TestPG17IdleMilestoneNotifyOpaqueID(t *testing.T) {
	store, shadow := openSingleConnIsolatedPGForRLS(t)
	pool, err := store.DB.DB()
	if err != nil {
		t.Fatal(err)
	}
	pool.SetMaxOpenConns(4)

	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()

	const privateThread = "dm:fish:synth-bob-uid7788"
	curTime := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      store.Events,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: func() time.Time { return curTime }},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordInteraction(ctx, event.ChannelDM, privateThread, curTime); err != nil {
		t.Fatal(err)
	}
	curTime = curTime.Add(7 * time.Hour)

	conn, err := pool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	var notifyPayload string
	if err := conn.Raw(func(raw any) error {
		pgConn := raw.(*stdlib.Conn).Conn()
		if _, err := pgConn.Exec(ctx, "LISTEN moyu_events"); err != nil {
			return err
		}
		defer func() { _, _ = pgConn.Exec(ctx, "UNLISTEN moyu_events") }()
		if err := svc.Idle.Check(ctx); err != nil {
			return err
		}
		msg, err := pgConn.WaitForNotification(ctx)
		if err != nil {
			return err
		}
		notifyPayload = msg.Payload
		return nil
	}); err != nil {
		t.Fatalf("监听 pg_notify 失败: %v", err)
	}

	if !strings.HasPrefix(notifyPayload, "evt:idle:") || !strings.HasSuffix(notifyPayload, ":006h") {
		t.Fatalf("pg_notify 载荷应为不透明短 ID evt:idle:<hex>:006h，实际: %q", notifyPayload)
	}
	for _, forbidden := range []string{"dm:fish", "synth-bob", "uid7788", privateThread} {
		if strings.Contains(notifyPayload, forbidden) {
			t.Fatalf("P1-R2-01 违约：pg_notify 载荷泄露私聊线程/账号 %q: %q", forbidden, notifyPayload)
		}
	}
}
