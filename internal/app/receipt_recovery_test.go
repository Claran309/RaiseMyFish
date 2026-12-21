package app

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/postgres"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/operator"

	"github.com/jackc/pgx/v5"
)

func TestAckedReceiptRecovery(t *testing.T) {
	store := newTestBackend(time.Now().UTC())
	testAckedReceiptRecovery(t, Stores{
		Events: store.EventLog, Scenes: store.Scenes, Self: store.Self, Memory: store.Memory,
		Actions: store.Actions, Attention: store.Attention, Contexts: store.Contexts,
		Injections: store.Injections, Operator: store.Operator, Audit: store.Audit,
		Usage: store.Usage, Social: store.Social, Jobs: store.Jobs, Viewer: store.Viewer,
		Perception: store.Perception, ChannelModes: store.ChannelModes, Continuity: store.Continuity,
	})
}

func TestAckedReceiptRecoveryPostgres(t *testing.T) {
	dsn := os.Getenv("FISH_CONTINUITY_TEST_DSN")
	if dsn == "" {
		t.Skip("未设置独立 PostgreSQL 回执回归库")
	}
	cfgPG, err := pgx.ParseConfig(dsn)
	if err != nil || !strings.HasSuffix(cfgPG.Database, "_test") ||
		(cfgPG.Host != "127.0.0.1" && cfgPG.Host != "localhost") || len(cfgPG.Fallbacks) != 0 {
		t.Fatal("回执回归仅允许连接本机单地址 _test 数据库")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store, err := postgres.Open(ctx, dsn, 5*time.Second, postgres.PoolOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := postgres.Migrate(ctx, store.DB); err != nil {
		t.Fatal(err)
	}
	testAckedReceiptRecovery(t, Stores{
		Events: store.Events, Scenes: store.Scenes, Self: store.Self, Memory: store.Memory,
		Actions: store.Actions, Attention: store.Attention, Contexts: store.Contexts,
		Injections: store.Injections, Operator: store.Operator, Audit: store.Audit,
		Usage: store.Usage, Social: store.Social, Jobs: store.Jobs, Viewer: store.Viewer,
		Perception: store.Perception, ChannelModes: store.ChannelModes, Continuity: store.Continuity,
	})
}

func testAckedReceiptRecovery(t *testing.T, stored Stores) {
	t.Helper()
	t.Run("cancel_after_send", func(t *testing.T) { testCanceledReceipt(t, stored) })
	t.Run("resume_past_unknown", func(t *testing.T) { testResumePastUnknown(t, stored) })
	for _, name := range []string{"normal", "approval", "delivery_attempt", "verified_receipt", "action-acked",
		"reply_opportunity", "approval_write", "projection", "unknown", "rejected", "sending"} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			testReceiptWritePoint(t, ctx, stored, name)
		})
	}
}

func testReceiptWritePoint(t *testing.T, ctx context.Context, stored Stores, name string) {
	t.Helper()
	sender := dryrun.New()
	autoApprove := name != "approval" && name != "approval_write" && name != "rejected"
	open := func(stores Stores) *App {
		t.Helper()
		return newReceiptFixtureApp(t, ctx, stores, sender, autoApprove)
	}
	first := open(denyReceiptWrite(stored, name))
	thread := "live:" + id.New("fixture_receipt")
	source := event.Event{ID: thread + ":source", ThreadID: thread, Channel: event.ChannelLive,
		Kind: event.KindMessage, ActorID: "fixture-peer", AddresseeID: "fish",
		Text: "鱼你好", Salience: 1, OccurredAt: time.Now().UTC()}
	ingest(t, ctx, first, source)
	if err := first.Room.Wait(ctx, thread); err != nil {
		t.Fatal(err)
	}
	if name == "unknown" {
		sender.FailNext(&action.Error{Code: "fixture_timeout", Unknown: true})
	}
	if name == "sending" {
		seedUnsentClaim(t, ctx, stored.Actions, source)
	} else if _, err := first.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	act := findReceiptTestAction(t, ctx, stored.Actions, thread)
	if !autoApprove {
		if act.Status != action.StatusWaitingApproval {
			t.Fatalf("应等待审批：%s", act.Status)
		}
		if name == "rejected" {
			if _, _, err := first.Operator.Reject(ctx, act.ID, "fixture-owner", "测试拒绝"); err != nil {
				t.Fatal(err)
			}
		} else {
			got, _, err := first.Operator.Approve(ctx, act.ID, "fixture-owner", "测试批准")
			if !got.Said() || errors.Is(err, errReceiptFixture) != (name == "approval_write") ||
				(name == "approval" && err != nil) {
				t.Fatalf("审批应保留投递结果：%s %v", got.Status, err)
			}
		}
	}
	if name == "projection" {
		if err := first.Room.Wait(ctx, thread); !errors.Is(err, errReceiptFixture) {
			t.Fatalf("场景投影应失败：%v", err)
		}
	}
	if name == "delivery_attempt" && first.Metrics.Snapshot().ActionsFailed == 0 {
		t.Fatal("尝试写入故障应产生失败计数")
	}
	before := receiptEvents(t, ctx, stored.Events, thread)
	switch name {
	case "normal", "approval", "delivery_attempt", "reply_opportunity", "projection":
		if len(before) != 1 {
			t.Fatalf("应已有一个经历事件：%d", len(before))
		}
	default:
		if len(before) != 0 {
			t.Fatalf("不应出现经历事件：%d", len(before))
		}
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if name == "action-acked" || name == "reply_opportunity" {
		broken := open(denyReceiptWrite(stored, name))
		err := broken.Run(ctx, time.Hour)
		var writeErr *action.RecordError
		if !errors.Is(err, errReceiptFixture) || !errors.As(err, &writeErr) ||
			writeErr.ActionID != act.ID || writeErr.Step != name {
			t.Fatalf("补账故障应返回动作和写点：%v", err)
		}
		if err := broken.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		next := open(stored)
		runReceiptRecovery(t, ctx, next, thread)
		checkReceiptRecovery(t, ctx, stored, sender, act, name)
	}
}

func newReceiptFixtureApp(t *testing.T, ctx context.Context, stores Stores, sender action.Sender, autoApprove bool) *App {
	t.Helper()
	cfg := configv2.Default()
	cfg.Identity = configv2.Identity{SelfID: "fish", SelfName: "鱼"}
	cfg.Persona.Dir = findRepoPersonaDir(t)
	cfg.Action.DryRun = true
	cfg.Action.AutoApproveLive = autoApprove
	cfg.Web.Enabled = false
	a, err := newWithStores(ctx, cfg, stores, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	a.Sender.(*dmSendGuard).base = sender
	t.Cleanup(func() { _ = a.Close(context.WithoutCancel(ctx)) })
	return a
}

func seedUnsentClaim(t *testing.T, ctx context.Context, ledger action.Ledger, source event.Event) {
	t.Helper()
	p, err := (action.Proposal{IdempotencyKey: source.ID, ThreadID: source.ThreadID,
		Channel: source.Channel, ActorID: "fish", Text: "发送前中断"}).Normalize()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ledger.Propose(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := ledger.Authorize(ctx, p.ID, action.Decision{Allowed: true}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := ledger.ClaimSend(ctx, p.ID); err != nil || !ok {
		t.Fatalf("无法模拟发送前中断：%v %v", ok, err)
	}
}

func runReceiptRecovery(t *testing.T, ctx context.Context, a *App, thread string) {
	t.Helper()
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	done := make(chan error, 1)
	go func() { done <- a.Run(runCtx, time.Hour) }()
	select {
	case <-a.WarmDone():
		if err := a.Room.Wait(ctx, thread); err != nil {
			t.Fatal(err)
		}
		stop()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	case err := <-done:
		t.Fatalf("恢复提前退出：%v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := a.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func findReceiptTestAction(t *testing.T, ctx context.Context, ledger action.Ledger, thread string) action.Action {
	t.Helper()
	// 该测试库只运行离线夹具，按本例唯一线程找到 Worker 生成的动作。
	items, err := ledger.(action.Lister).ListActions(ctx, "", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, act := range items {
		if act.ThreadID == thread {
			return act
		}
	}
	t.Fatal("未找到 Worker 生成的动作")
	return action.Action{}
}

func receiptEvents(t *testing.T, ctx context.Context, log event.Log, thread string) []event.Event {
	t.Helper()
	items, err := log.List(ctx, event.Query{ThreadIDs: []string{thread}, Kinds: []event.Kind{event.KindActionSent}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func checkReceiptRecovery(t *testing.T, ctx context.Context, stores Stores, sender *dryrun.Sender, original action.Action, name string) {
	t.Helper()
	act, err := stores.Actions.Get(ctx, original.ID)
	if err != nil {
		t.Fatal(err)
	}
	events := receiptEvents(t, ctx, stores.Events, act.ThreadID)
	sends := sender.Stats().Attempts
	switch name {
	case "unknown", "rejected", "sending":
		want := int64(1)
		if name != "unknown" {
			want = 0
		}
		if act.Said() || len(events) != 0 || sends != want {
			t.Fatalf("未确认动作不得写经历或重发：status=%s events=%d sends=%d", act.Status, len(events), sends)
		}
		return
	}
	if !act.Said() || len(events) != 1 || sends != 1 {
		t.Fatalf("应只发一次且只有一条已确认经历：status=%s events=%d sends=%d", act.Status, len(events), sends)
	}
	receipt, found, err := stores.Actions.(action.Inspector).GetReceipt(ctx, act.ID)
	if err != nil || !found || !receipt.Verified || receipt.PlatformMsgID == "" || !receipt.ReceivedAt.Equal(*act.AckedAt) {
		t.Fatalf("应保留可核对的已验证回执：found=%v err=%v", found, err)
	}
	got := events[0]
	want := event.Event{
		Domain: event.Conversation, Severity: 2,
		DedupeKey: "action-acked:" + act.ID, Source: "action_ledger", Channel: event.ChannelLive,
		ThreadID: act.ThreadID, ActorID: "fish", ActorName: "鱼", AddresseeID: "fixture-peer",
		ReplyTo: act.ReplyToEventID, Kind: event.KindActionSent, Text: act.Text, Scope: event.ScopeRoom,
		Payload: []byte(`{"action_id":"` + act.ID + `"}`), OccurredAt: act.AckedAt.UTC(),
	}
	want.ID, want.Seq, want.ReceivedAt = got.ID, got.Seq, got.ReceivedAt
	// 数据库读回的时区可不同，发生时间仍须是同一时刻。
	got.OccurredAt = got.OccurredAt.UTC()
	// PostgreSQL 的 jsonb 输出可能含空格。
	got.Payload = []byte(strings.ReplaceAll(string(got.Payload), " ", ""))
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("确认动作事件字段与共同契约不符：got=%+v want=%+v", got, want)
	}
	op, err := stores.Attention.GetOpportunity(ctx, act.OpportunityID)
	if err != nil || op.Status != attention.StatusCompleted {
		t.Fatalf("重启后机会应完成：%s %v", op.Status, err)
	}
	sc, err := stores.Scenes.Load(ctx, act.ThreadID)
	if err != nil || sc.LastSeq != got.Seq {
		t.Fatalf("重启后场景应投影该经历：last=%d want=%d err=%v", sc.LastSeq, got.Seq, err)
	}
}

var errReceiptFixture = errors.New("测试写点故障")

func denyReceiptWrite(stored Stores, name string) Stores {
	switch name {
	case "delivery_attempt", "verified_receipt":
		stored.Actions = receiptFaultLedger{Ledger: stored.Actions, point: name}
	case "action-acked":
		stored.Events = receiptFaultEventLog{stored.Events}
	case "reply_opportunity":
		stored.Attention = receiptFaultAttention{stored.Attention}
	case "approval_write":
		stored.Operator = receiptFaultApproval{stored.Operator}
	case "projection":
		stored.Scenes = receiptFaultScene{stored.Scenes, stored.Scenes.(scene.ProjectionStore)}
	}
	return stored
}

type receiptFaultLedger struct {
	action.Ledger
	point string
}

func (l receiptFaultLedger) RecordAttempt(ctx context.Context, a action.Attempt) error {
	if l.point == "delivery_attempt" {
		return errReceiptFixture
	}
	return l.Ledger.RecordAttempt(ctx, a)
}

func (l receiptFaultLedger) RecordReceipt(ctx context.Context, r action.Receipt) (action.Action, error) {
	if l.point == "verified_receipt" {
		return action.Action{}, errReceiptFixture
	}
	return l.Ledger.RecordReceipt(ctx, r)
}

type receiptFaultEventLog struct{ event.Log }

func (l receiptFaultEventLog) Append(ctx context.Context, e event.Event) (event.AppendResult, error) {
	if e.Kind == event.KindActionSent {
		return event.AppendResult{}, errReceiptFixture
	}
	return l.Log.Append(ctx, e)
}

type receiptFaultAttention struct{ attention.Store }

func (s receiptFaultAttention) MarkOpportunity(ctx context.Context, id string, status attention.Status, reasons ...string) error {
	if status == attention.StatusCompleted {
		return errReceiptFixture
	}
	return s.Store.MarkOpportunity(ctx, id, status, reasons...)
}

type receiptFaultApproval struct{ operator.Store }

func (s receiptFaultApproval) SaveApproval(context.Context, operator.Approval) error {
	return errReceiptFixture
}

type receiptFaultScene struct {
	scene.Store
	scene.ProjectionStore
}

func (s receiptFaultScene) CommitProjection(ctx context.Context, p scene.Projection) error {
	if p.Event.Kind == event.KindActionSent {
		return errReceiptFixture
	}
	return s.ProjectionStore.CommitProjection(ctx, p)
}
