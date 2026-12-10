package app

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/dryrun"
	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
)

const (
	replayRoom    = "live:24680"
	replayGate    = "鱼帮忙打个招呼"
	replayRetry   = "鱼能给个回应吗"
	replayOldJoke = "纸箱王再上岗"
	replaySwitch  = "纸箱收走了，切到拼图"
)

func TestCompanionLiveReplayBatch3(t *testing.T) {
	first := runCompanionLiveReplay(t)
	second := runCompanionLiveReplay(t)
	for i, trace := range [][]string{first, second} {
		t.Logf("回放 %d：\n%s", i+1, strings.Join(trace, "\n"))
	}
	if !slices.Equal(first, second) {
		t.Fatal("两次回放的证据、模型请求摘要和动作时间线不一致")
	}
}

func newCompanionReplay(t *testing.T) (*companionReplay, func(), func()) {
	t.Helper()
	start := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	r := &companionReplay{
		t: t, ctx: ctx, start: start, clock: newMutableClock(start),
		backend: inmem.New(), watch: &replayModalityWatch{},
		entered: make(chan struct{}), release: make(chan struct{}),
	}
	r.sender = dryrun.NewWithClock(r.clock.Now)
	// 失败路径也要释放模型同步点，再等待 worker 退出。
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(r.release) }) }
	app, err := NewDemo(ctx, DemoOptions{
		Now: r.clock.Now, Backend: r.backend, Workers: 1, Sender: r.sender,
		Script: r.generate, WatchSource: r.watch, LiveRoomProactive: true,
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	closeApp := func() {
		defer cancel()
		release()
		if err := app.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	r.app = app
	app.Config.Watch.RoomID = "24680"
	return r, release, closeApp
}

func runCompanionLiveReplay(t *testing.T) []string {
	t.Helper()
	r, release, closeApp := newCompanionReplay(t)
	defer closeApp()
	app, ctx, start := r.app, r.ctx, r.start

	// 甲乙交错，最后一句来自乙，但直接问题属于甲。
	r.chat(0, "a-open", "a", "红色按钮亮了", "", 0.3, "按钮")
	r.chat(250, "b-open", "b", "我在右边等", "", 0.3, "按钮")
	question := r.chat(500, "a-question", "a", "鱼选左边吗", "fish", 1, "按钮")
	last := r.chat(750, "b-follow", "b", "我走右边", "", 0.3, "按钮")
	r.tick(1000, "双人交错", true, 1)
	first := r.reply(question, attention.StatusCompleted, 1, 2)
	r.checkModelEvidence(first, last.Text, "")
	if strings.Contains(replaySection(first.Rendered, "本轮触发"), last.Text) {
		t.Fatal("乙的发言可以是背景，不能进入甲的触发段")
	}

	// 画面与普通弹幕组成同一个梗。
	r.observe(10000, "vision-crown", "空纸箱扣成一顶歪王冠", "audio-crown", "现场有人笑了")
	crownA := r.adapterChat(10200, "a-crown", "a", "这顶歪王冠要滑下来了")
	crownB := r.adapterChat(10400, "b-crown", "b", "歪王冠今天有点忙")
	r.tick(11000, "无人点名的画面梗", true, 1)
	r.roomReply(crownA, crownB)
	r.tick(11500, "同一组证据再次评估", true, 0)
	r.noExtraWork(2, 2, 2, 2)

	// 辅助请求占据真实 worker。释放后让该请求终止，避免其确认事件与下一个任务争抢场景更新。
	gate := r.chat(20000, "a-blocker", "a", replayGate, "fish", 1, "")
	r.tick(20000, "占用 worker", false, 1)
	select {
	case <-r.entered:
	case <-ctx.Done():
		t.Fatal("阻塞请求没有到达假模型")
	}
	queued := r.chat(20500, "b-queued", "b", replayOldJoke, "", 0.85, "纸箱王")
	r.tick(20500, "普通接梗进入队列", false, 1)
	pending := r.opportunity(queued, attention.StatusClaimed)
	if app.Workers.QueueDepth() != 1 || app.Workers.Inflight() != 1 ||
		r.modelCount(pending.ID) != 0 || !pending.Deadline.Equal(start.Add(22500*time.Millisecond)) {
		t.Fatalf("排队现场不符，queue=%d inflight=%d deadline=%s",
			app.Workers.QueueDepth(), app.Workers.Inflight(), pending.Deadline)
	}
	r.note("排队已证实，inflight=1 queue=1，该机会尚无模型请求")
	switchEvent := r.chat(21000, "b-switch", "b", replaySwitch, "", 0.3, "拼图")
	r.observe(21200, "vision-puzzle", "桌面已换成拼图", "audio-puzzle", "主持人宣布拼图开始")
	newScene := r.scene()
	if !slices.ContainsFunc(newScene.Topics, func(topic scene.Topic) bool {
		return topic.Name == "拼图" && slices.Contains(topic.SourceEventIDs, switchEvent.ID)
	}) {
		t.Fatal("新话题没有进入现场")
	}
	r.at(24500)
	release()
	r.wait()
	r.note("同步用辅助请求收到脚本永久失败，释放 worker")
	r.reply(gate, attention.StatusDead, 1, 1)
	expired := r.opportunity(queued, attention.StatusExpired)
	if expired.Kind != attention.KindLiveJoke {
		t.Fatalf("普通接梗的机会类型不符：%s", expired.Kind)
	}
	r.expired(expired)
	r.noExtraWork(4, 3, 3, 2)

	// 临时模型故障，观察未到期 tick、重试和已确认后的又一次 tick。
	retry := r.chat(32000, "a-retry", "a", replayRetry, "fish", 1, "")
	r.tick(32000, "直接提问首次模型失败", true, 1)
	failed := r.reply(retry, attention.StatusRetryWait, 1, 2)
	waiting, err := app.Stores.Attention.GetOpportunity(ctx, failed.Manifest.Opportunity)
	if err != nil || waiting.Kind != attention.KindDirect || waiting.Attempts != 1 || waiting.LastError != "llm_retryable" || waiting.NextRetryAt == nil ||
		!waiting.NextRetryAt.Equal(start.Add(34*time.Second)) {
		t.Fatalf("首次失败后的机会状态不符：%+v，%v", waiting, err)
	}
	r.tick(33000, "重试未到期", true, 0)
	r.noExtraWork(5, 4, 4, 2)
	r.tick(35000, "直接提问超过原截止后重试", true, 1)
	retried := r.reply(retry, attention.StatusCompleted, 2, 2)
	if retried.Manifest.Opportunity != waiting.ID || retried.ID == failed.ID || !retried.CreatedAt.After(waiting.Deadline) {
		t.Fatal("直接提问应在超过原截止后沿用同一机会并保存新快照")
	}
	if original, err := app.Stores.Contexts.GetSnapshot(ctx, failed.ID); err != nil || original.Rendered != failed.Rendered {
		t.Fatalf("重试后应保留首次快照：%v", err)
	}
	r.tick(36000, "重试确认后再评估", true, 0)
	r.noExtraWork(5, 5, 5, 3)

	// 音频从前一轮可用变为失败，视频仍有新观察。
	r.observe(42000, "vision-puzzle-now", "拼图剩最后一块蓝色", "", "")
	watch := app.WatchStatus()
	if watch.LastAudioAt == nil || !watch.LastAudioAt.Equal(start.Add(21200*time.Millisecond)) {
		t.Fatal("最近一次成功的音频采集时间应停在中断前")
	}
	visible := r.chat(42500, "b-vision", "b", "鱼，画面里还剩哪块？", "fish", 1, "拼图")
	r.tick(43000, "ASR 中断时回应视觉问题", true, 1)
	vision := r.reply(visible, attention.StatusCompleted, 1, 2)
	if r.modelInput(vision).req.Purpose != "tool_react" || len(vision.ToolEvidence) != 0 {
		t.Fatal("视觉问题应使用已有感知摘要结束工具循环")
	}
	r.checkModelEvidence(vision, "拼图剩最后一块蓝色", "该模态没有观察")
	r.checkModelEvidence(vision, "主持人宣布拼图开始", "")
	r.noExtraWork(6, 6, 6, 4)
	return r.trace
}

func TestQueuedLiveRoomExpiresAndDoesNotReopen(t *testing.T) {
	r, release, closeApp := newCompanionReplay(t)
	t.Cleanup(closeApp)
	gate := r.chat(0, "gate", "a", replayGate, "fish", 1, "")
	r.tick(0, "占用 worker", false, 1)
	select {
	case <-r.entered:
	case <-r.ctx.Done():
		t.Fatal("辅助请求未到达模型")
	}
	r.observe(200, "vision", "桌上滚过一顶猫耳帽", "", "")
	r.adapterChat(400, "early-a", "a", "猫耳帽好像要掉了")
	r.adapterChat(600, "early-b", "b", "这顶猫耳帽真可爱")
	r.tick(800, "房间机会入队", false, 1)
	rows, err := r.app.Stores.Attention.ListOpportunities(r.ctx, attention.StatusClaimed, 10)
	if err != nil {
		t.Fatal(err)
	}
	index := slices.IndexFunc(rows, func(op attention.Opportunity) bool { return op.Kind == attention.KindLiveRoom })
	if index < 0 || r.app.Workers.QueueDepth() != 1 {
		t.Fatalf("未观察到排队的房间机会：%+v", rows)
	}
	r.at(3500)
	release()
	r.wait()
	r.reply(gate, attention.StatusDead, 1, 1)
	expired, err := r.app.Stores.Attention.GetOpportunity(r.ctx, rows[index].ID)
	if err != nil {
		t.Fatal(err)
	}
	r.expired(expired)
	r.noExtraWork(2, 1, 1, 0)

	// 同一存储恢复场景，此时观察和两条弹幕仍在 12 秒证据窗口内。
	if err := r.app.Close(r.ctx); err != nil {
		t.Fatal(err)
	}
	restarted, err := NewDemo(r.ctx, DemoOptions{Backend: r.backend, Now: r.clock.Now, Sender: r.sender, LiveRoomProactive: true})
	if err != nil {
		t.Fatal(err)
	}
	defer restarted.Close(r.ctx)
	if err := restarted.Room.Warm(r.ctx); err != nil {
		t.Fatal(err)
	}
	if tick, err := restarted.Tick(r.ctx); err != nil || tick.Threads != 1 || tick.Opportunities != 0 || r.sender.Stats().Attempts != 0 {
		t.Fatalf("恢复后过期证据不应再生成或投递：%+v，%v", tick, err)
	}
}

type companionReplay struct {
	t       *testing.T
	ctx     context.Context
	start   time.Time
	clock   *mutableClock
	app     *App
	backend *inmem.Backend
	watch   *replayModalityWatch
	sender  *dryrun.Sender
	entered chan struct{}
	release chan struct{}

	mu    sync.Mutex
	calls []replayModelCall
	trace []string
}

type replayModelCall struct {
	at  time.Time
	req reasoner.Request
}

func (r *companionReplay) at(ms int64) {
	r.clock.Advance(r.start.Add(time.Duration(ms) * time.Millisecond).Sub(r.clock.Now()))
}

func (r *companionReplay) ms(at time.Time) int64 { return at.Sub(r.start).Milliseconds() }

func (r *companionReplay) note(format string, args ...any) {
	r.trace = append(r.trace, fmt.Sprintf("+%05dms %s", r.ms(r.clock.Now()), fmt.Sprintf(format, args...)))
}

func (r *companionReplay) generate(req reasoner.Request) (reasoner.Response, error) {
	r.mu.Lock()
	r.calls = append(r.calls, replayModelCall{r.clock.Now(), req})
	r.mu.Unlock()
	switch {
	case strings.Contains(req.User, "给房间里的人接一句"):
		return reasoner.Response{Text: "这顶王冠自己会找角度。"}, nil
	case strings.Contains(req.User, "需要回应的本轮消息："+replayGate):
		close(r.entered)
		select {
		case <-r.release:
		case <-r.ctx.Done():
			return reasoner.Response{}, r.ctx.Err()
		}
		return reasoner.Response{}, &reasoner.Error{Code: "replay_blocker", Retryable: false}
	case strings.Contains(req.User, "需要回应的本轮消息："+replayRetry):
		if r.modelCount(req.TraceID) == 1 {
			return reasoner.Response{}, &reasoner.Error{Code: "timeout", Retryable: true, Cause: context.DeadlineExceeded}
		}
		return reasoner.Response{Text: "我在，收到啦。"}, nil
	case strings.Contains(req.User, "需要回应的本轮消息："+replayOldJoke):
		return reasoner.Response{Text: "纸箱王回来了。"}, nil
	case req.Purpose == "tool_react":
		return reasoner.Response{Text: `{"action":"final","final":"剩一块蓝色的。"}`}, nil
	default:
		return reasoner.Response{Text: "我选左边。"}, nil
	}
}

func (r *companionReplay) modelCount(traceID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	count := 0
	for _, call := range r.calls {
		if call.req.TraceID == traceID {
			count++
		}
	}
	return count
}

func (r *companionReplay) chat(ms int64, id, actor, text, addressee string, salience float64, topic string) event.Event {
	r.t.Helper()
	return r.ingestChat(ms, id, actor, text, event.MessageHints{AddresseeID: addressee, Salience: salience, Tags: []string{topic}})
}

func (r *companionReplay) adapterChat(ms int64, id, actor, text string) event.Event {
	r.t.Helper()
	// 直播适配器同样用 ClassifyMessage 提取正文提示。本段不注入额外话题标签。
	return r.ingestChat(ms, id, actor, text, event.ClassifyMessage(text, "fish", "鱼", false))
}

func (r *companionReplay) ingestChat(ms int64, id, actor, text string, hints event.MessageHints) event.Event {
	r.t.Helper()
	r.at(ms)
	names := map[string]string{"a": "甲", "b": "乙"}
	row, err := r.app.Ingest(r.ctx, event.Event{
		ID: id, Source: "synthetic-replay", ThreadID: replayRoom, Channel: event.ChannelLive,
		ActorID: actor, ActorName: names[actor], Text: text, AddresseeID: hints.AddresseeID,
		Kind: event.KindMessage, Scope: event.ScopePublic, Salience: hints.Salience, Tags: hints.Tags,
		OccurredAt: r.clock.Now(), ReceivedAt: r.clock.Now(),
	})
	if err != nil || !row.Inserted {
		r.t.Fatalf("回放弹幕 %s 写入失败：%v", id, err)
	}
	sc := r.scene()
	if sc.LastSeq != row.Event.Seq || !slices.ContainsFunc(sc.Recent, func(e scene.RecentEvent) bool {
		return e.ID == id && e.Text == text && e.ActorID == actor && e.At.Equal(r.clock.Now())
	}) {
		r.t.Fatalf("场景未同步弹幕 %s", id)
	}
	r.note("弹幕 %s seq=%d actor=%s target=%q salience=%.2f tags=%v %q", id, row.Event.Seq, actor, hints.AddresseeID, hints.Salience, row.Event.Tags, text)
	return row.Event
}

func (r *companionReplay) scene() scene.Scene {
	r.t.Helper()
	if err := r.app.Room.Wait(r.ctx, replayRoom); err != nil {
		r.t.Fatal(err)
	}
	sc, err := r.app.Room.Snapshot(r.ctx, replayRoom)
	if err != nil {
		r.t.Fatal(err)
	}
	return sc
}

func (r *companionReplay) tick(ms int64, label string, wait bool, want int) {
	r.t.Helper()
	r.at(ms)
	sc := r.scene()
	run := r.app.Evaluate
	if wait {
		run = r.app.Tick
	}
	result, err := run(r.ctx)
	if err != nil || result.Opportunities != want || result.Busy != 0 {
		r.t.Fatalf("%s：评估=%+v，%v", label, result, err)
	}
	r.note("%s scene=%d seq=%d 提交=%d 检查=%d 合并=%d 延后=%d 丢弃=%d", label, sc.Version, sc.LastSeq,
		result.Opportunities, result.Examined, result.Merged, result.Deferred, result.Dropped)
}

func (r *companionReplay) wait() {
	r.t.Helper()
	if err := r.app.WaitIdle(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	r.scene()
}

func (r *companionReplay) opportunity(e event.Event, status attention.Status) attention.Opportunity {
	r.t.Helper()
	rows, err := r.app.Stores.Attention.ListOpportunities(r.ctx, "", 100)
	if err != nil {
		r.t.Fatal(err)
	}
	var found []attention.Opportunity
	for _, op := range rows {
		if slices.Contains(op.EventIDs, e.ID) {
			found = append(found, op)
		}
	}
	if len(found) != 1 || found[0].Status != status || found[0].AddresseeID != e.ActorID ||
		!slices.Equal(found[0].EventIDs, []string{e.ID}) || len(found[0].Triggers) == 0 {
		r.t.Fatalf("弹幕 %s 的机会不符合基线：%+v", e.ID, found)
	}
	op := found[0]
	for _, trigger := range op.Triggers {
		if trigger.EventID != e.ID || trigger.ActorID != e.ActorID || trigger.Text != e.Text || !trigger.OccurredAt.Equal(e.OccurredAt) {
			r.t.Fatalf("机会的触发证据不匹配：%+v", trigger)
		}
	}
	retry := ""
	if op.NextRetryAt != nil {
		retry = fmt.Sprintf(" retry_at=+%dms error=%s", r.ms(*op.NextRetryAt), op.LastError)
	}
	reason := op.Reason
	if reason == "" {
		reason = "不可观测"
	}
	r.note("机会 %s target=%s mode=%s status=%s reason=%q created=+%dms deadline=+%dms failures=%d%s",
		e.ID, op.AddresseeID, op.Mode, op.Status, reason, r.ms(op.CreatedAt), r.ms(op.Deadline), op.Attempts, retry)
	return op
}

func replaySection(rendered, title string) string {
	_, body, ok := strings.Cut(rendered, "## "+title+"\n")
	if !ok {
		return ""
	}
	section, _, _ := strings.Cut(body, "\n\n## ")
	return section
}
