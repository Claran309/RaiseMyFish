package selfperception_test

import (
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/runtime/selfperception"
)

func TestSegmentForLocalTimeRefinedAndLegacyCompatible(t *testing.T) {
	loc, err := selfperception.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		hour      int
		wantKey   string
		wantLabel string
	}{
		{9, "morning", "早上"},
		{12, "noon", "中午"},
		{16, "afternoon", "下午"},
		{18, "evening", "傍晚"},
		{21, "night", "晚上"},
		{23, "late_night", "深夜"},
		{2, "late_night", "深夜"},
	}
	for _, tc := range cases {
		ts := time.Date(2026, 12, 27, tc.hour, 0, 0, 0, loc)
		key, code := selfperception.SegmentForLocalTime(ts)
		label := event.TimeSegmentLabel(code)
		if key != tc.wantKey || label != tc.wantLabel {
			t.Errorf("%02d:00 期望 (%s,%s)，实际 (%s,%s,code=%d)", tc.hour, tc.wantKey, tc.wantLabel, key, label, code)
		}
	}
	// 原时段编码 1..4 必须严格保持向后兼容
	if event.TimeSegmentMorning != 1 || event.TimeSegmentNoon != 2 ||
		event.TimeSegmentEvening != 3 || event.TimeSegmentLateNight != 4 {
		t.Fatalf("原时段编码发生破坏性变更")
	}
	if event.TimeSegmentLabel(1) != "早上" || event.TimeSegmentLabel(2) != "中午" ||
		event.TimeSegmentLabel(3) != "傍晚" || event.TimeSegmentLabel(4) != "深夜" {
		t.Fatalf("原时段标签发生破坏性变更")
	}
}

func TestRuntimeViewFollowsClockAdvanceWithoutStaleSegment(t *testing.T) {
	ctx := t.Context()
	loc, err := selfperception.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	clk := &fakeClock{t: time.Date(2026, 12, 27, 8, 0, 0, 0, loc).UTC()}
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	shadow := backend.Shadow()

	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now, TimeZone: "Asia/Shanghai"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.TimeRhythm.Check(ctx); err != nil {
		t.Fatal(err)
	}
	_ = drainSelfQueue(t, ctx, svc.Ingestor)

	// 虚拟时钟直接推进至 16:00 与 21:00（后台 TimeRhythm.Check 尚未再次触发），RuntimeView 也必须实时反映新时段
	clk.Set(time.Date(2026, 12, 27, 16, 0, 0, 0, loc))
	v16 := svc.RuntimeView(ctx, self.RuntimePerceptionQuery{Now: clk.Now()})
	if v16.TimeSegment != "下午" {
		t.Fatalf("16:00 RuntimeView 应实时返回 下午，实际 %+v", v16)
	}
	clk.Set(time.Date(2026, 12, 27, 21, 0, 0, 0, loc))
	v21 := svc.RuntimeView(ctx, self.RuntimePerceptionQuery{Now: clk.Now()})
	if v21.TimeSegment != "晚上" || v21.LocalTime != "21:00" {
		t.Fatalf("21:00 RuntimeView 应实时返回 晚上 21:00，实际 %+v", v21)
	}
}

func TestRecordInteractionPreservesPriorGapAndIsolatesScopeAndActors(t *testing.T) {
	ctx := t.Context()
	loc, err := selfperception.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 12, 27, 7, 0, 0, 0, loc).UTC()
	clk := &fakeClock{t: t0}
	backend := inmem.New()
	backend.DB.SetNow(clk.Now)
	shadow := backend.Shadow()

	svc, err := selfperception.NewService(selfperception.Deps{
		Events:      backend.EventLog,
		Queue:       shadow,
		Snapshots:   shadow,
		Experiences: shadow,
		Options:     selfperception.Options{Now: clk.Now, TimeZone: "Asia/Shanghai"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// 07:00：A 在私聊发言，C 在公屏发言
	if err := svc.RecordInteractionWithActor(ctx, event.ChannelDM, "dm:fish:user-a", "user-a", t0); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordInteractionWithActor(ctx, event.ChannelLive, "live:room:1", "user-c", t0); err != nil {
		t.Fatal(err)
	}

	// 推进 14 小时到 21:00：A 再次在私聊发言（覆盖 LastInteractionAt，但必须保留 PrevInteractionAt=t0）
	t1 := t0.Add(14 * time.Hour)
	clk.Set(t1)
	if err := svc.RecordInteractionWithActor(ctx, event.ChannelDM, "dm:fish:user-a", "user-a", t1); err != nil {
		t.Fatal(err)
	}
	viewA := svc.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: t1, Channel: event.ChannelDM, ThreadID: "dm:fish:user-a", ActorID: "user-a", Private: true,
	})
	if viewA.ThreadIdleNote != "" {
		t.Fatalf("新互动后 ThreadIdleNote 仍应清空，实际 %q", viewA.ThreadIdleNote)
	}
	if !viewA.LastInteractionAt.Equal(t0) || !viewA.LastInteractionSameActor {
		t.Fatalf("跨 14h 新互动后应保留上一互动时刻 t0，实际 %+v", viewA)
	}

	// 跨人隔离：用错误 ActorID 查同一私聊线程，绝不返回 A 的历史互动时间
	viewWrongActor := svc.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: t1, Channel: event.ChannelDM, ThreadID: "dm:fish:user-a", ActorID: "user-b", Private: true,
	})
	if !viewWrongActor.LastInteractionAt.IsZero() {
		t.Fatalf("私聊不同 ActorID 绝不可读取他人互动时间: %+v", viewWrongActor)
	}

	// 私聊查询绝不可跨渠道读取公开房间互动时间，公开房间查询绝不可读取私聊互动时间
	viewCrossLive := svc.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: t1, Channel: event.ChannelLive, ThreadID: "live:room:other", ActorID: "user-a", Private: false,
	})
	if !viewCrossLive.LastInteractionAt.IsZero() {
		t.Fatalf("公屏其他房间绝不可读取 DM 互动时间: %+v", viewCrossLive)
	}
	viewPrivOnLive := svc.RuntimeView(ctx, self.RuntimePerceptionQuery{
		Now: t1, Channel: event.ChannelLive, ThreadID: "live:room:1", ActorID: "user-c", Private: true,
	})
	if !viewPrivOnLive.LastInteractionAt.IsZero() {
		t.Fatalf("私聊标记查询公屏通道不应返回互动时间: %+v", viewPrivOnLive)
	}
}
