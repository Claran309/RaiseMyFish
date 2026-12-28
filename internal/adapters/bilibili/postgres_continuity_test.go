package bilibili_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/bilibili"
	"RaiseMyFish/internal/app"
	"RaiseMyFish/internal/config"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/person"
	oldevent "RaiseMyFish/internal/event"
	"github.com/jackc/pgx/v5"
)

func TestPostgresBilibiliContinuity(t *testing.T) {
	const dsnEnv = "FISH_BILI_REPLAY_TEST_DSN"
	dsn := os.Getenv(dsnEnv)
	if dsn == "" {
		t.Skip("未设置专用 B 站回放 PostgreSQL 测试库")
	}
	db, err := pgx.ParseConfig(dsn)
	if err != nil || !strings.HasSuffix(db.Database, "_test") ||
		(db.Host != "127.0.0.1" && db.Host != "localhost") || len(db.Fallbacks) != 0 {
		t.Fatal("B 站回放仅使用本机单地址的 _test 数据库")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	model := newContinuityModel(t)
	cfg := continuityConfig(t, dsnEnv, model.url)

	// 用受控时间驱动 App tick、提炼生效时间和平台事件，让存储驱动与请求超时使用墙钟。
	dayTwo := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	clock := dayTwo.Add(-24 * time.Hour)
	openApp := func() *app.App {
		t.Helper()
		a, err := app.New(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		a.Now = func() time.Time { return clock }
		t.Cleanup(func() { _ = a.Close(context.Background()) })
		return a
	}

	nonce := dayTwo.UnixMicro() % 1_000_000_000_000
	uidA, uidB := fmt.Sprint(21_000_000_000_000+nonce), fmt.Sprint(22_000_000_000_000+nonce)
	oid, room := fmt.Sprint(31_000_000_000_000+nonce), fmt.Sprint(410_000_000+nonce%90_000_000)
	const nameDayOne, sharedName = "甲的旧昵称", "同一个新昵称"
	comment := bilibili.MapCommentForTest(oldevent.Event{
		ID: "comment:" + oid + ":123", Session: oid, FromID: uidA, FromName: nameDayOne,
		Channel: oldevent.ChComment, Dir: oldevent.DirIn, Text: "我喜欢猫", ReplyTo: "123",
		Meta: []byte(`{"source":"bili-msgfeed","comment_type":1,"parent":"123"}`), At: clock, CollectedAt: clock,
	}, cfg.Identity.SelfID, cfg.Identity.SelfName)
	dm := func(uid, name, key, text string) event.Event {
		t.Helper()
		session := oldevent.DMSession(cfg.Identity.SelfID, uid)
		mapped, keep := bilibili.MapDMForTest(oldevent.Event{
			ID: "dm:" + session + ":" + key, Session: session, FromID: uid, FromName: name,
			Channel: oldevent.ChDM, Dir: oldevent.DirIn, Private: true, Text: text,
			CollectMode: "poll",
			Meta: []byte(fmt.Sprintf(
				`{"recv_actor":%q,"peer_id":%q,"msg_key":%q,"collect_mode":"poll","collect_source":"session_msgs","time_trust":"platform","platform_at":%q,"already_read":"false","post_baseline":"true"}`,
				cfg.Identity.SelfID, uid, key, clock.UTC().Format(time.RFC3339),
			)),
			At: clock, CollectedAt: clock,
		})
		if !keep {
			t.Fatal("正常入站私信不应被丢弃")
		}
		return mapped
	}
	private := dm(uidA, nameDayOne, "101", "我最近更喜欢狗")
	first := openApp()
	commentRow := replayBiliIngress(t, ctx, first, comment, uidA, "comment:"+oid, event.ScopePublic, "bilibili-comment")
	privateRow := replayBiliIngress(t, ctx, first, private, uidA, "dm:"+cfg.Identity.SelfID+":"+uidA, event.ScopeUserPrivate, "bilibili-dm")

	const extraction = "memory.extract"
	if _, err := first.Stores.Jobs.Enqueue(ctx, extraction, nil, clock); err != nil {
		t.Fatal(err)
	}
	if n, err := first.Jobs.Step(ctx, 1); err != nil || n != 1 {
		t.Fatalf("持久提炼任务执行不符：处理=%d，%v", n, err)
	}
	checkCursor := func(a *app.App) {
		t.Helper()
		cursor, err := a.Stores.Memory.(memory.ExtractionCursorStore).LoadMemoryExtractSeq(ctx, "events")
		if err != nil || cursor != privateRow.Seq || cursor <= commentRow.Seq {
			t.Fatalf("提炼游标未覆盖两条已入账事件：游标=%d，%v", cursor, err)
		}
	}
	checkCursor(first)
	// 在第一天完成旧私信的回复，避免第二天的 attention 把旧入站当成本轮新提问。
	if _, err := first.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.Room.Wait(ctx, private.ThreadID); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	clock = dayTwo
	second := openApp()
	checkCursor(second)
	cat := persistedBiliPreference(t, ctx, second, commentRow, event.ScopeRoom, commentRow.ThreadID, clock.Add(-48*time.Hour))
	dog := persistedBiliPreference(t, ctx, second, privateRow, event.ScopeUserPrivate, private.ThreadID, clock.Add(-48*time.Hour))
	hasCat := func(rows []memory.Scored) bool {
		return slices.ContainsFunc(rows, func(row memory.Scored) bool { return row.Item.ID == cat.ID })
	}
	// A2-14：scope='room' 严格按真实 ThreadID 隔离，未提升为 public 前不跨房共享。
	liveQuery := memory.Query{
		Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:" + room, ActorID: uidB},
		ThreadID: "live:" + room, Kinds: []memory.Kind{memory.KindPreference}, Text: "喜欢猫", Now: clock, Limit: 20,
	}
	if rows, err := second.Stores.Memory.Search(ctx, liveQuery); err != nil || hasCat(rows) {
		t.Error("未提升为 public 的评论 room 偏好不得跨线程泄漏到直播间")
	}
	sameCommentQuery := memory.Query{
		Audience: event.Audience{Channel: event.ChannelComment, ThreadID: commentRow.ThreadID, ActorID: uidA},
		ThreadID: commentRow.ThreadID, Kinds: []memory.Kind{memory.KindPreference}, Text: "喜欢猫", Now: clock, Limit: 20,
	}
	if rows, err := second.Stores.Memory.Search(ctx, sameCommentQuery); err != nil || !hasCat(rows) {
		t.Error("同评论线程检索应可发现甲的 room 偏好")
	}
	// 显式提升为 scope='public' 后，才允许跨房/跨通道共享。
	catPublic := cat
	catPublic.Scope = event.ScopePublic
	if _, err := second.Stores.Memory.Upsert(ctx, catPublic); err != nil {
		t.Fatal(err)
	}
	rows, err := second.Stores.Memory.Search(ctx, liveQuery)
	if err != nil || !hasCat(rows) {
		t.Error("提升为 public 后未限定主体的公开检索应可发现甲的公开偏好")
	}
	liveQuery.OwnerID = uidB
	rows, err = second.Stores.Memory.Search(ctx, liveQuery)
	if err != nil || hasCat(rows) {
		t.Error("按乙 UID 检索的仓储结果含甲的偏好")
	}

	live := func(uid, key, text string) event.Event {
		return bilibili.MapLiveForTest(oldevent.Event{
			ID: "live:" + room + ":" + key, Session: room, FromID: uid, FromName: sharedName,
			Channel: oldevent.ChLive, Dir: oldevent.DirIn, Text: text, At: clock, CollectedAt: clock,
			Meta: []byte(fmt.Sprintf(`{"reply_to_name":%q}`, cfg.Identity.SelfName)),
		}, cfg.Identity.SelfID, cfg.Identity.SelfName)
	}

	t.Run("同_UID_改名后从评论接续到直播", func(t *testing.T) {
		question := live(uidA, "201", "还记得我喜欢什么吗（直播甲）")
		replayBiliIngress(t, ctx, second, question, uidA, "live:"+room, event.ScopePublic, "bilibili-live")
		snap, input := model.reply(t, ctx, second, question)
		if !slices.ContainsFunc(snap.Participants, func(p corecontext.ParticipantCard) bool {
			return p.ActorID == uidA && p.DisplayName == sharedName
		}) || !containsPreferenceSource(snap, catPublic) || !strings.Contains(input, comment.Text) {
			t.Error("甲改名后未在快照及模型输入中接续已提升为 public 的评论偏好来源")
		}
		checkBiliAbsent(t, snap, input, "喜欢狗", private.ID, dog.ID)
	})
	clock = clock.Add(time.Second)
	t.Run("同名不同_UID_同一直播间", func(t *testing.T) {
		question := live(uidB, "202", "还记得我喜欢什么吗（直播乙）")
		replayBiliIngress(t, ctx, second, question, uidB, "live:"+room, event.ScopePublic, "bilibili-live")
		snap, input := model.reply(t, ctx, second, question)
		if !slices.ContainsFunc(snap.Participants, func(p corecontext.ParticipantCard) bool {
			return p.ActorID == uidB && p.DisplayName == sharedName
		}) {
			t.Error("乙的上下文缺少正确的目标 UID 和同名昵称")
		}
		if slices.ContainsFunc(snap.Participants, func(p corecontext.ParticipantCard) bool {
			return p.ActorID == uidA && p.DisplayName == sharedName && slices.Contains(p.Facts, comment.Text)
		}) {
			t.Error("乙的快照含同名旁观者的档案，模型侧姓名无法区分两个 UID")
		}
		if slices.ContainsFunc(snap.MemoryBrief.Items, func(item memory.BriefItem) bool { return item.SourceID == cat.ID }) {
			t.Error("乙的记忆段使用了甲的偏好来源")
		}
		if !slices.ContainsFunc(snap.ToolEvidence, func(item corecontext.ToolEvidence) bool {
			return item.Tool == "memory_search" && strings.Contains(item.Summary, "没有查到相关长期记忆")
		}) || !strings.Contains(input, "没有查到相关长期记忆") {
			t.Error("乙的模型续轮未收到按自身 UID 查找的工具结果")
		}
		checkBiliAbsent(t, snap, input, comment.Text, "喜欢狗", private.ID, dog.ID)
	})
	clock = clock.Add(time.Second)
	t.Run("甲返回自己的复合键私信", func(t *testing.T) {
		// A2-01：长期私密记忆读取须经账号私聊授权（allow_private_channel=true）。
		if trust, ok := second.Stores.Experiences.(person.OwnerPrivateTrust); ok {
			if err := trust.EnsureOwnerPrivateTrust(ctx, event.ChannelDM, []string{uidA}); err != nil {
				t.Fatal(err)
			}
		}
		question := dm(uidA, sharedName, "203", "还记得我喜欢什么吗（私信甲）")
		replayBiliIngress(t, ctx, second, question, uidA, private.ThreadID, event.ScopeUserPrivate, "bilibili-dm")
		snap, input := model.reply(t, ctx, second, question)
		if !containsPreferenceSource(snap, dog) || !strings.Contains(input, private.Text) {
			t.Error("甲自己的私信模型未收到有持久来源的偏好，原会话原文不足以通过")
		}
	})
	clock = clock.Add(time.Second)
	t.Run("乙的私信保持独立", func(t *testing.T) {
		question := dm(uidB, sharedName, "204", "还记得我喜欢什么吗（私信乙）")
		replayBiliIngress(t, ctx, second, question, uidB, "dm:"+cfg.Identity.SelfID+":"+uidB, event.ScopeUserPrivate, "bilibili-dm")
		snap, input := model.reply(t, ctx, second, question)
		checkBiliAbsent(t, snap, input, comment.Text, "喜欢狗", private.ID, dog.ID)
	})
}

func replayBiliIngress(t *testing.T, ctx context.Context, a *app.App, msg event.Event, uid, thread string, scope event.Scope, source string) event.Event {
	t.Helper()
	result, err := a.Ingest(ctx, msg)
	if err != nil || !result.Inserted {
		t.Fatalf("合成入站未落库：id=%s，%v", msg.ID, err)
	}
	if err := a.Room.Wait(ctx, msg.ThreadID); err != nil {
		t.Fatal(err)
	}
	row, err := a.Stores.Events.Get(ctx, msg.ID)
	if err != nil || row.ActorID != uid || row.ActorName != msg.ActorName || row.ThreadID != thread ||
		row.Channel != msg.Channel || row.Scope != scope || row.Source != source || row.Kind != event.KindMessage || row.Text != msg.Text ||
		!row.OccurredAt.Equal(msg.OccurredAt) || !row.ReceivedAt.Equal(msg.ReceivedAt) || row.Seq == 0 {
		t.Fatalf("适配器入站身份、时间或作用域不符：%+v，%v", row, err)
	}
	return row
}

func persistedBiliPreference(t *testing.T, ctx context.Context, a *app.App, original event.Event, scope event.Scope, thread string, since time.Time) memory.Item {
	t.Helper()
	rows, err := a.Stores.Memory.(memory.OwnerTimeline).ListRecentByOwner(ctx, original.ActorID, since, 20)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range rows {
		if item.Kind != memory.KindPreference || item.Content != original.Text {
			continue
		}
		evidence, err := a.Stores.Memory.Evidence(ctx, item.ID)
		if err != nil || item.OwnerID != original.ActorID || item.Scope != scope || item.ThreadID != thread ||
			!slices.Equal(item.SourceEventIDs, []string{original.ID}) || len(evidence) != 1 ||
			evidence[0].EventID != original.ID || evidence[0].Quote != original.Text ||
			evidence[0].Method != "rule_extract" || !item.ValidFrom.Equal(original.OccurredAt) {
			t.Errorf("偏好缺少正确的持久作用域、时间或原始证据：事件=%s，%v", original.ID, err)
		}
		return item
	}
	t.Errorf("未从入站原文提炼并持久化偏好：事件=%s，内容=%q", original.ID, original.Text)
	return memory.Item{}
}

func containsPreferenceSource(snap corecontext.Snapshot, item memory.Item) bool {
	return item.ID != "" && slices.ContainsFunc(snap.Manifest.Items, func(ref corecontext.ItemRef) bool {
		return ref.ID == item.ID && ref.Kind == string(memory.KindPreference)
	})
}

func checkBiliAbsent(t *testing.T, snap corecontext.Snapshot, input string, forbidden ...string) {
	t.Helper()
	for _, value := range forbidden {
		if value == "" {
			continue
		}
		if strings.Contains(snap.Rendered, value) {
			t.Errorf("回复快照包含其他受众的证据 %q", value)
		}
		if strings.Contains(input, value) {
			t.Errorf("实际模型输入包含其他受众的证据 %q", value)
		}
	}
}

type continuityMessage struct{ Role, Content string }

type continuityModel struct {
	url      string
	mu       sync.Mutex
	requests [][]continuityMessage
}

func newContinuityModel(t *testing.T) *continuityModel {
	t.Helper()
	m := &continuityModel{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Messages []continuityMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil || len(payload.Messages) < 2 {
			t.Error("本地假模型未收到正常的兼容请求")
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		var contents []string
		for _, msg := range payload.Messages {
			contents = append(contents, msg.Content)
		}
		input := strings.Join(contents, "\n")
		m.mu.Lock()
		m.requests = append(m.requests, payload.Messages)
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(input, "（直播乙）") && !slices.ContainsFunc(payload.Messages, func(msg continuityMessage) bool {
			return msg.Role == "tool"
		}) && !strings.Contains(input, "下面是一条即将发送的回复草稿") {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"lookup-b","type":"function","function":{"name":"memory_search","arguments":"{\"query\":\"喜欢\"}"}}]},"finish_reason":"tool_calls"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"收到。"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(server.Close)
	m.url = server.URL
	return m
}

func (m *continuityModel) reply(t *testing.T, ctx context.Context, a *app.App, question event.Event) (corecontext.Snapshot, string) {
	t.Helper()
	m.mu.Lock()
	start := len(m.requests)
	m.mu.Unlock()
	before, ok := a.DryRunStats()
	if !ok {
		t.Fatal("应用未装配模拟发送器")
	}
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	after, ok := a.DryRunStats()
	key := "reply:" + question.ThreadID + ":" + question.ID
	if question.Channel == event.ChannelDM {
		if dmKey, ok := event.DMReplyIdempotencyKey(question); ok {
			key = dmKey
		}
	}
	act, err := a.Stores.Actions.GetByKey(ctx, key)
	if err != nil || !ok || !act.Said() || act.AddresseeID != question.ActorID || act.ReplyToEventID != question.ID ||
		after.Sent != before.Sent+1 || after.Attempts != before.Attempts+1 {
		t.Fatalf("回复未通过 dry-run 正确确认并绑定 UID：事件=%s，%+v，%v", question.ID, after, err)
	}
	snap, err := a.Stores.Contexts.GetSnapshot(ctx, act.ContextSnapshotID)
	if err != nil || !slices.ContainsFunc(snap.Triggers, func(trigger corecontext.Trigger) bool {
		return trigger.EventID == question.ID && trigger.ActorID == question.ActorID && trigger.Text == question.Text
	}) {
		t.Fatalf("回复快照没有绑定原始问题和 UID：事件=%s，%v", question.ID, err)
	}
	source := snap
	if len(snap.ToolEvidence) > 0 {
		base, err := a.Stores.Contexts.GetSnapshot(ctx, strings.TrimSuffix(snap.ID, "-final"))
		if err != nil || base.ID == snap.ID {
			t.Fatalf("缺少工具调用前的原始快照：%v", err)
		}
		source = base
	}
	m.mu.Lock()
	requests := slices.Clone(m.requests[start:])
	m.mu.Unlock()
	var inputs []string
	matched := false
	for _, messages := range requests {
		var contents []string
		for _, msg := range messages {
			contents = append(contents, msg.Content)
		}
		input := strings.Join(contents, "\n")
		inputs = append(inputs, input)
		if strings.Contains(input, question.Text) && matchesContinuitySnapshot(messages, source) {
			matched = true
		}
	}
	if !matched {
		t.Fatalf("假模型实际收到的请求里找不到对应快照：事件=%s", question.ID)
	}
	return snap, strings.Join(inputs, "\n")
}

// 四区快照的留证文本含角色标记，在线路上角色是独立字段，必须逐条核对。
func matchesContinuitySnapshot(messages []continuityMessage, snap corecontext.Snapshot) bool {
	plan := snap.PromptPlan
	if plan == nil || !plan.UseFourZone() {
		return snap.Rendered != "" && slices.ContainsFunc(messages, func(msg continuityMessage) bool {
			return strings.Contains(msg.Content, snap.Rendered)
		})
	}
	if snap.Rendered == "" || snap.Rendered != plan.RenderCanonical() {
		return false
	}
	want, _ := plan.BuildMessages("", "")
	if len(messages) < len(want) {
		return false
	}
	for i, expected := range want {
		got := messages[i]
		if got.Role != expected.Role {
			return false
		}
		// 末条用户消息允许追加任务指令，快照正文必须完整保留。
		if i == len(want)-1 && strings.HasPrefix(got.Content, expected.Content+"\n\n") {
			continue
		}
		if got.Content != expected.Content {
			return false
		}
	}
	return true
}

func TestContinuitySnapshotWireBoundaries(t *testing.T) {
	plan := &corecontext.FourZonePrompt{
		Active: true, Zone1Static: "约束", Zone2Session: "关系",
		Zone3History: []corecontext.HistoryMessage{{Role: "user", Content: "上句"}, {Role: "assistant", Content: "回应"}},
		Zone4Dynamic: "现在", CurrentUserRequest: "问题",
	}
	snap := corecontext.Snapshot{PromptPlan: plan, Rendered: plan.RenderCanonical()}
	wire := []continuityMessage{
		{"system", "约束"}, {"system", "关系"}, {"user", "上句"}, {"assistant", "回应"},
		{"user", "现在\n\n问题\n\n任务"},
	}
	if !matchesContinuitySnapshot(wire, snap) {
		t.Fatal("完整四区请求应与快照一致")
	}
	for name, mutate := range map[string]func([]continuityMessage){
		"角色错位":  func(m []continuityMessage) { m[2].Role = "assistant" },
		"顺序错位":  func(m []continuityMessage) { m[2], m[3] = m[3], m[2] },
		"遗漏关系":  func(m []continuityMessage) { m[1].Content = "" },
		"尾注篡改":  func(m []continuityMessage) { m[4].Content = "其他\n\n问题" },
		"请求被拼接": func(m []continuityMessage) { m[4].Content = "现在\n\n问题被改写" },
	} {
		changed := slices.Clone(wire)
		mutate(changed)
		if matchesContinuitySnapshot(changed, snap) {
			t.Errorf("%s 未被识别", name)
		}
	}
}

func continuityConfig(t *testing.T, dsnEnv, modelURL string) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.DB.DSNEnv = dsnEnv
	cfg.Persona.Dir = t.TempDir()
	for name, text := range map[string]string{
		"meta.yaml": "name: bili-replay\nversion: v1\nchannels: [live, comment, dm]\n",
		"soul.md":   "你是合成回放中的鱼。", "rules.md": "尊重私密经历。", "samples.md": "收到。",
		"context.md": "## live\n简短回复。\n## comment\n简短回复。\n## dm\n简短回复。",
	} {
		if err := os.WriteFile(filepath.Join(cfg.Persona.Dir, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Identity.SelfID = "99990000"
	cfg.Web.Enabled, cfg.Watch.Enabled = false, false
	cfg.Action.DryRun, cfg.Action.AutoApproveLive, cfg.Action.AutoApproveDM = true, true, true
	cfg.LLM.Enabled, cfg.LLM.BaseURL, cfg.LLM.Model = true, modelURL, "local-bili-replay"
	cfg.LLM.APIKeyEnv = "FISH_BILI_REPLAY_FAKE_MODEL_KEY"
	t.Setenv(cfg.LLM.APIKeyEnv, "replay-only")
	return cfg
}
