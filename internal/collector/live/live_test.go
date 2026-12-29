package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/event"
	"go.uber.org/zap"
)

func TestNormalizeStableIdentityAndSafety(t *testing.T) {
	frame := wireFrame{Protocol: 1, Type: "event", RoomID: "99", MsgID: "platform-123", FromID: "7", FromName: "观众", Text: "你好", At: "2026-11-01T08:00:00Z"}
	ev, keep, err := normalize(frame, "99", "8")
	if err != nil || !keep || ev.ID != "live:99:platform-123" || ev.Status != event.StatusPending || ev.Private || ev.Dir != event.DirIn {
		t.Fatal("归一化错误", err)
	}
	self := frame
	self.FromID = "8"
	if _, keep, err := normalize(self, "99", "8"); err != nil || keep {
		t.Fatal("自身消息未过滤")
	}
	for _, mutate := range []func(*wireFrame){func(f *wireFrame) { f.MsgID = "" }, func(f *wireFrame) { f.MsgID = "bad:id" }, func(f *wireFrame) { f.RoomID = "other" }, func(f *wireFrame) { f.FromID = "" }, func(f *wireFrame) { f.At = "bad" }, func(f *wireFrame) { f.Text = "" }, func(f *wireFrame) { f.Protocol = 2 }} {
		bad := frame
		mutate(&bad)
		if _, _, err := normalize(bad, "99", "8"); err == nil {
			t.Fatal("坏事件未拒绝")
		}
	}
	frame.Text = strings.Repeat("鱼", 4001)
	ev, keep, err = normalize(frame, "99", "8")
	if err != nil || !keep || len([]rune(ev.Text)) != 4000 {
		t.Fatal("字符截断错误", err)
	}
	var meta struct {
		Truncated bool `json:"truncated"`
		Original  int  `json:"original_runes"`
	}
	if err := json.Unmarshal(ev.Meta, &meta); err != nil || !meta.Truncated || meta.Original != 4001 {
		t.Fatal("缺截断依据", err)
	}
}

func TestNormalizeStructuredReplyMention(t *testing.T) {
	frame := wireFrame{Protocol: 1, Type: "event", RoomID: "99", MsgID: "reply-1", FromID: "7", FromName: "布衣哒", Text: "宝宝，摸摸你的尾巴[dog]", ReplyToID: "3706975560927413", ReplyToName: "不吃白饭的大肥鱼459", At: "2026-11-01T08:00:00Z"}
	ev, keep, err := normalize(frame, "99", "8")
	if err != nil || !keep {
		t.Fatal("结构化回复帧被拒绝", err)
	}
	if ev.Text != frame.Text {
		t.Fatal("解析回复目标时改写了正文")
	}
	var meta struct {
		ReplyToID   string `json:"reply_to_id"`
		ReplyToName string `json:"reply_to_name"`
	}
	if err := json.Unmarshal(ev.Meta, &meta); err != nil || meta.ReplyToID != frame.ReplyToID || meta.ReplyToName != frame.ReplyToName {
		t.Fatalf("结构化回复目标未入库：%+v err=%v", meta, err)
	}
	onlyName := frame
	onlyName.ReplyToID = ""
	onlyName.ReplyToName = " 大肥鱼 "
	ev, keep, err = normalize(onlyName, "99", "8")
	if err != nil || !keep || !strings.Contains(string(ev.Meta), `"reply_to_name":"大肥鱼"`) || strings.Contains(string(ev.Meta), `"reply_to_id"`) {
		t.Fatalf("仅名字的回复目标处理错误：%s err=%v", ev.Meta, err)
	}
	for _, mutate := range []func(*wireFrame){
		func(f *wireFrame) { f.ReplyToID = "bad:id" },
		func(f *wireFrame) { f.ReplyToID = "0" },
		func(f *wireFrame) { f.ReplyToName = "line\nbreak" },
		func(f *wireFrame) { f.ReplyToName = strings.Repeat("鱼", 129) },
	} {
		bad := frame
		mutate(&bad)
		if _, _, err := normalize(bad, "99", "8"); err == nil {
			t.Fatal("非法结构化回复目标未拒绝")
		}
	}
}

func helperOptions() Options {
	o := DefaultOptions()
	o.RoomID = "1"
	o.SelfID = "8"
	o.Cookie = "SESSDATA=credential-canary"
	o.ScriptPath = "unused-fixture.mjs"
	o.BackoffMin = time.Millisecond
	o.BackoffMax = 4 * time.Millisecond
	o.MaxFailures = 4
	return o
}
func newHelper(t *testing.T, mode string) *Collector {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c, err := New(helperOptions(), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	c.command = func(ctx context.Context) *exec.Cmd {
		// #nosec G204 -- 仅执行当前测试二进制的固定helper，不使用消息/凭据作为命令参数。
		cmd := exec.CommandContext(ctx, executable, "-test.run=TestLiveChildHelper")
		cmd.Env = append(os.Environ(), "FISH_TEST_LIVE_CHILD="+mode)
		return cmd
	}
	return c
}

func TestLiveChildHelper(t *testing.T) {
	mode := os.Getenv("FISH_TEST_LIVE_CHILD")
	if mode == "" {
		return
	}
	if mode == "offline" {
		fmt.Println(`{"protocol":1,"type":"offline","live_status":0}`)
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	if mode == "silent" {
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	if mode == "auth" {
		fmt.Println(`{"protocol":1,"type":"error","kind":"auth","fatal":true}`)
		os.Exit(10)
	}
	if mode == "rate" {
		fmt.Println(`{"protocol":1,"type":"error","kind":"rate_limit","fatal":false,"retryable":true}`)
		os.Exit(11)
	}
	fmt.Println(`{"protocol":1,"type":"ready","room_id":"99","self_id":"8"}`)
	if mode == "hold" {
		fmt.Println(`{"protocol":1,"type":"live_started"}`)
		fmt.Println(`{"protocol":1,"type":"live_ended"}`)
	}
	if mode == "reply" {
		data, _ := json.Marshal(wireFrame{Protocol: 1, Type: "event", RoomID: "99", MsgID: "reply", FromID: "7", FromName: "观众", Text: "宝宝，摸摸你的尾巴[dog]", ReplyToID: "3747574135655903", ReplyToName: "Claranの大肥鱼", At: "2026-11-01T08:00:00Z"})
		fmt.Println(string(data))
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	if mode == "long" {
		data, _ := json.Marshal(wireFrame{Protocol: 1, Type: "event", RoomID: "99", MsgID: "long", FromID: "7", FromName: "观众", Text: strings.Repeat("a", 600000), At: "2026-11-01T08:00:00Z"})
		fmt.Println(string(data))
		time.Sleep(10 * time.Second)
		os.Exit(0)
	}
	if mode == "bad" {
		fmt.Println("private-cookie-canary not json")
	}
	fmt.Println(`{"protocol":1,"type":"event","room_id":"99","msg_id":"self","from_id":"8","from_name":"鱼","text":"自己","at":"2026-11-01T08:00:00Z"}`)
	for range 2 {
		fmt.Println(`{"protocol":1,"type":"event","room_id":"99","msg_id":"same","from_id":"7","from_name":"观众","text":"普通观众消息","at":"2026-11-01T08:00:00Z"}`)
	}
	if mode == "hold" {
		time.Sleep(10 * time.Second)
	}
	os.Exit(0)
}

func TestProcessMessagesHealthAndCancellation(t *testing.T) {
	c := newHelper(t, "hold")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan event.Event, 2)
	errc := make(chan error, 4)
	finished := make(chan error, 1)
	go func() { finished <- c.Start(ctx, out, errc) }()
	for range 2 {
		select {
		case ev := <-out:
			if ev.ID != "live:99:same" {
				t.Fatal("自身消息或错误键")
			}
		case <-time.After(2 * time.Second):
			t.Fatal("没有子进程消息")
		}
	}
	for _, want := range []int{1, 0} {
		select {
		case got := <-c.LiveUpdates():
			if got != want {
				t.Fatal(got)
			}
		default:
			t.Fatal("未收到直播状态帧")
		}
	}
	h := c.Health()
	if !h.OK || h.LastEventAt.IsZero() {
		t.Fatal("健康状态缺失")
	}
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("取消未终止并等待子进程")
	}
	if c.Health().OK {
		t.Fatal("退出仍显示健康")
	}
}

func TestProcessStructuredReplyFrame(t *testing.T) {
	c := newHelper(t, "reply")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan event.Event, 1)
	errc := make(chan error, 4)
	finished := make(chan error, 1)
	go func() { finished <- c.Start(ctx, out, errc) }()
	select {
	case ev := <-out:
		var meta struct {
			ReplyToID   string `json:"reply_to_id"`
			ReplyToName string `json:"reply_to_name"`
		}
		if err := json.Unmarshal(ev.Meta, &meta); err != nil || meta.ReplyToID != "3747574135655903" || meta.ReplyToName != "Claranの大肥鱼" {
			cancel()
			t.Fatalf("子进程协议的结构化回复未进入Meta：%+v err=%v", meta, err)
		}
		if ev.Text != "宝宝，摸摸你的尾巴[dog]" {
			cancel()
			t.Fatalf("正文被改写：%q", ev.Text)
		}
		cancel()
		if err := <-finished; err != nil {
			t.Fatal(err)
		}
	case err := <-finished:
		t.Fatal("子进程提前退出", err)
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("未收到结构化回复事件")
	}
}

func TestOfflineFrameKeepsWaitingWithoutReconnect(t *testing.T) {
	c := newHelper(t, "offline")
	c.options.MaxFailures = 1
	c.options.OfflinePoll = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan event.Event, 1)
	errc := make(chan error, 4)
	finished := make(chan error, 1)
	go func() { finished <- c.Start(ctx, out, errc) }()

	deadline := time.Now().Add(2 * time.Second)
	for !c.Health().Offline && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !c.Health().Offline {
		t.Fatal("未进入等待开播状态")
	}
	if c.Health().Reconnects != 0 {
		t.Fatalf("未开播不应计重连：%d", c.Health().Reconnects)
	}
	select {
	case err := <-finished:
		t.Fatalf("未开播不应退出：%v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if c.Health().Offline {
		t.Fatal("退出后仍标记等待开播")
	}
}

func TestReconnectBackoffBoundAndAuthPause(t *testing.T) {
	c := newHelper(t, "close")
	var delays []time.Duration
	c.pause = func(ctx context.Context, d time.Duration) error { delays = append(delays, d); return ctx.Err() }
	out := make(chan event.Event, 16)
	errc := make(chan error, 32)
	err := c.Start(context.Background(), out, errc)
	if err == nil || len(delays) != 3 || delays[0] != time.Millisecond || delays[1] != 2*time.Millisecond || delays[2] != 4*time.Millisecond || c.Health().Reconnects != 3 {
		t.Fatal("退避或上限错误", delays, err)
	}
	c = newHelper(t, "auth")
	err = c.Start(context.Background(), out, errc)
	var ce *Error
	if !errors.As(err, &ce) || ce.Kind != KindAuth || c.Health().Reconnects != 0 {
		t.Fatal("鉴权失败仍重连", err)
	}
}

func TestMalformedOutputDoesNotLeakAndBlockedOutputCancels(t *testing.T) {
	c := newHelper(t, "bad")
	ctx, cancel := context.WithCancel(context.Background())
	out := make(chan event.Event, 4)
	errc := make(chan error, 8)
	finished := make(chan error, 1)
	go func() { finished <- c.Start(ctx, out, errc) }()
	select {
	case err := <-errc:
		if strings.Contains(err.Error(), "canary") {
			t.Fatal("解析错误泄漏子进程正文")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未报告解析失败")
	}
	cancel()
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	c = newHelper(t, "hold")
	ctx, cancel = context.WithCancel(context.Background())
	blocked := make(chan event.Event, 1)
	finished = make(chan error, 1)
	go func() { finished <- c.Start(ctx, blocked, errc) }()
	// 等第一条实际填满有界输出，再取消；不靠任意sleep假设子进程已经启动。
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for c.Health().LastEventAt.IsZero() {
		select {
		case err := <-finished:
			cancel()
			t.Fatal("子进程在背压前退出", err)
		case <-deadline.C:
			cancel()
			t.Fatal("未进入有界输出状态")
		case <-tick.C:
		}
	}
	if len(blocked) != 1 {
		cancel()
		t.Fatal("输出未填满")
	}
	cancel()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("背压时取消未退出")
	}
}

func TestSubprocessEnvironmentOmitsOtherSecrets(t *testing.T) {
	t.Setenv("FISH_DB_DSN", "database-secret-canary")
	t.Setenv("FISH_LLM_KEY", "model-secret-canary")
	t.Setenv("NODE_OPTIONS", "--require malicious")
	c, err := New(helperOptions(), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	cmd := c.buildCommand(context.Background())
	joined := strings.Join(cmd.Env, "\n")
	if strings.Contains(joined, "database-secret-canary") || strings.Contains(joined, "model-secret-canary") || strings.Contains(joined, "NODE_OPTIONS") {
		t.Fatal("继承了非采集秘密或Node注入参数")
	}
	if strings.Contains(strings.Join(cmd.Args, " "), "credential-canary") {
		t.Fatal("凭据出现在命令行")
	}
}

func TestHealthConcurrentReads(t *testing.T) {
	c := newHelper(t, "hold")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan event.Event, 4)
	errc := make(chan error, 4)
	done := make(chan error, 1)
	go func() { done <- c.Start(ctx, out, errc) }()
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() {
			for range 500 {
				_ = c.Health()
			}
		})
	}
	wg.Wait()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestNodeOutputLimitReachesRuneTruncation(t *testing.T) {
	c := newHelper(t, "long")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out := make(chan event.Event, 1)
	errc := make(chan error, 16)
	finished := make(chan error, 1)
	go func() { finished <- c.Start(ctx, out, errc) }()
	select {
	case ev := <-out:
		if len([]rune(ev.Text)) != 4000 {
			t.Fatal("没有字符截断")
		}
		cancel()
		if err := <-finished; err != nil {
			t.Fatal(err)
		}
	case err := <-finished:
		t.Fatal("Node合法大小输出在Go扫描层丢失", err)
	case <-ctx.Done():
		if err := <-finished; err != nil {
			t.Error(err)
		}
		t.Fatal("未收到Node合法大小输出")
	}
}

func TestRetryableChildClassificationIsPreserved(t *testing.T) {
	c := newHelper(t, "rate")
	c.options.MaxFailures = 1
	err := c.Start(context.Background(), make(chan event.Event, 1), make(chan error, 4))
	var final *Error
	if !errors.As(err, &final) || final.Kind != KindExhausted {
		t.Fatal("缺少有界失败", err)
	}
	var cause *Error
	if !errors.As(errors.Unwrap(err), &cause) || cause.Kind != KindRate {
		t.Fatal("可重试限流被误归网络中断", err)
	}
}

func TestInteractionWire(t *testing.T) {
	for _, kind := range []string{"gift", "combo_gift", "guard", "super_chat"} {
		var f wireFrame
		if err := json.Unmarshal([]byte(`{"protocol":1,"type":"event","kind":"`+kind+`","room_id":"9","from_id":"2","from_name":"甲","text":"样例","msg_id":"x","at":"2026-11-01T08:00:00Z","price":30,"count":1,"gift_name":"样例","guard_level":3,"duration":60,"platform_id":"900719925474099312345"}`), &f); err != nil {
			t.Fatal(err)
		}
		e, keep, err := normalize(f, "9", "1")
		if err != nil || !keep || !strings.Contains(string(e.Meta), `"price":30`) || !strings.Contains(string(e.Meta), "900719925474099312345") {
			t.Error(kind, err, string(e.Meta))
		}
		f.Price = -1
		if _, keep, err := normalize(f, "9", "1"); keep || err == nil {
			t.Fatal("负价格未拒绝")
		}
	}
	var combo wireFrame
	if err := json.Unmarshal([]byte(`{"protocol":1,"type":"event","kind":"combo_gift","room_id":"9","from_id":"2","from_name":"甲","text":"送出花 × 5","msg_id":"combo_abc","at":"2026-11-01T08:00:00Z","price":10,"count":5,"gift_name":"花","platform_id":"batch:gift:123.45"}`), &combo); err != nil {
		t.Fatal(err)
	}
	if _, keep, err := normalize(combo, "9", "1"); err != nil || !keep {
		t.Fatalf("含冒号和小数点的连击 platform_id 应通过：keep=%v err=%v", keep, err)
	}
}
