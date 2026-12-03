//go:build live_shadow && (windows || unix)

package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"

	"github.com/pelletier/go-toml/v2"
)

type shadowFixture struct {
	Room    string                     `json:"room"`
	SelfID  string                     `json:"self_uid"`
	Stages  map[string][]shadowMessage `json:"stages"`
	Visuals map[string]shadowVisual    `json:"visuals"`
}

type shadowMessage struct {
	ID   string `json:"msg_id"`
	UID  string `json:"from_id"`
	Name string `json:"from_name"`
	Text string `json:"text"`
}

type shadowVisual struct {
	ID         string `json:"id"`
	Summary    string `json:"summary"`
	AgeSeconds int    `json:"age_seconds"`
}

type shadowReplay struct {
	t       *testing.T
	dir     string
	fixture shadowFixture
	thread  string
	store   *postgres.Store
	panel   string
}

func TestLiveShadowSystem(t *testing.T) {
	dir := t.TempDir()
	fixtures := "testdata/live_shadow"
	for _, name := range []string{"scenes.json", "collector.mjs", "send-probe.mjs"} {
		data, err := os.ReadFile(filepath.Join(fixtures, name))
		shadowOK(t, err)
		shadowOK(t, os.WriteFile(filepath.Join(dir, name), data, 0600))
	}
	raw, err := os.ReadFile(filepath.Join(fixtures, "scenes.json"))
	shadowOK(t, err)
	var fixture shadowFixture
	shadowOK(t, json.Unmarshal(raw, &fixture))
	node, err := exec.LookPath("node")
	shadowOK(t, err)
	root, err := filepath.Abs("../..")
	shadowOK(t, err)
	binary := filepath.Join(dir, "fishd")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	shadowCommand(t, 2*time.Minute, root, shadowEnvironment(), "go", "build", "-buildvcs=false", "-o", binary, "./cmd/fishd")
	dsn, stopPG := startShadowPostgres(t, dir)
	model := startShadowModel(t, fixture.Stages["blocker"][0].Text)
	probe := filepath.Join(dir, "send.hit")
	cfg := shadowConfig(root, dir, node, model.server.URL, shadowFreeAddress(t), fixture)
	configPath := filepath.Join(dir, "fishd.toml")
	encoded, err := toml.Marshal(cfg)
	shadowOK(t, err)
	shadowOK(t, os.WriteFile(configPath, encoded, 0600))
	env := append(shadowEnvironment(),
		cfg.DB.DSNEnv+"="+dsn, cfg.LLM.APIKeyEnv+"=synthetic",
		cfg.Channels.Live.CookieEnv+"=SESSDATA=synthetic",
	)
	checkShadowProbe(t, node, cfg.Channels.Live.SendScriptPath, dir)
	shadowCommand(t, 30*time.Second, root, env, binary, "-config", configPath, "migrate")
	store, err := postgres.Open(t.Context(), dsn, 3*time.Second, postgres.PoolOptions{})
	shadowOK(t, err)
	t.Cleanup(func() { _ = store.Close() })

	fish := startShadowProcess(t, root, filepath.Join(dir, "fishd.log"), env, true,
		binary, "-config", configPath, "run")
	replay := shadowReplay{t: t, dir: dir, thread: "live:" + fixture.Room, panel: "http://" + cfg.Web.Addr, fixture: fixture, store: store}
	var collectorPID int
	shadowEventually(t, "假采集子进程启动", func() bool {
		if fish.exited() {
			t.Fatalf("fishd 提前退出：%v", fish.err)
		}
		pid, err := os.ReadFile(filepath.Join(dir, "collector.pid"))
		if err != nil || len(pid) == 0 {
			return false
		}
		collectorPID, err = strconv.Atoi(string(pid))
		shadowOK(t, err)
		return true
	})
	collectorExited := shadowWatchCollector(t, collectorPID)
	shadowEventually(t, "fishd 面板就绪", func() bool { return replay.panelGet("/readyz") != "" })

	ordinary := replay.stage("ordinary")
	directs := replay.stage("direct")
	snapshots := make([]corecontext.Snapshot, 0, 4)
	for _, message := range directs {
		snapshots = append(snapshots, replay.confirm(attention.KindDirect, message.ActorID, "", message))
	}

	stale := replay.observe("stale")
	oldChat := replay.stage("stale")
	if oldChat[0].OccurredAt.Sub(stale.End) <= attention.LiveEvidenceWindow {
		t.Fatal("旧画面在既有证据窗内，夹具失效")
	}
	fresh := replay.observe("fresh")
	crown := replay.stage("fresh")
	roomSnap := replay.confirm(attention.KindLiveRoom, "", fresh.ID, crown...)
	if !slices.ContainsFunc(roomSnap.Perception, func(o perception.Observation) bool {
		return o.ID == fresh.ID && o.ThreadID == replay.thread && o.Summary == fresh.Summary
	}) || !slices.ContainsFunc(roomSnap.Manifest.Items, func(item corecontext.ItemRef) bool {
		return item.Kind == "observation" && item.ID == fresh.ID
	}) || !strings.Contains(shadowSection(roomSnap.Rendered, "最近感知"), fresh.Summary) {
		t.Fatal("房间回复的快照、来源清单或模型输入缺少指定视觉观察")
	}
	snapshots = append(snapshots, roomSnap)

	blocker := replay.stage("blocker")[0]
	select {
	case <-model.entered:
	case <-time.After(8 * time.Second):
		t.Fatal("占用 worker 的请求没有到达假模型")
	}
	queued := replay.stage("queued")[0]
	if queued.AddresseeID != "" {
		t.Fatal("排队接梗被当成了直接点名")
	}
	var pending attention.Opportunity
	shadowEventually(t, "可放弃的接梗进入队列", func() bool {
		opportunities := replay.opportunities(queued.ID)
		if len(opportunities) == 1 && opportunities[0].Status == attention.StatusClaimed &&
			strings.Contains(replay.panelGet("/metrics"), "fish_queue_depth 1\n") {
			pending = opportunities[0]
			return true
		}
		return false
	})
	if pending.Kind != attention.KindLiveJoke || !time.Now().Before(pending.Deadline) {
		t.Fatalf("排队机会类型或期限不符：%s / %s", pending.Kind, pending.Deadline)
	}
	replay.noOutput(pending.ID)
	shadowEventually(t, "排队机会截止", func() bool { return !time.Now().Before(pending.Deadline) })
	model.unblock()
	snapshots = append(snapshots, replay.confirm(attention.KindDirect, blocker.ActorID, "", blocker))
	shadowEventually(t, "接梗从队列收口为 expired", func() bool {
		opportunities := replay.opportunities(queued.ID)
		return len(opportunities) == 1 && opportunities[0].ID == pending.ID &&
			opportunities[0].Status == attention.StatusExpired
	})
	expired := replay.opportunities(queued.ID)[0]
	if expired.LastError != attention.ExpiredBeforeContext || expired.UpdatedAt.Before(expired.Deadline) {
		t.Fatalf("过期原因或时间不符：%s", expired.LastError)
	}
	replay.noOutput(expired.ID)
	if !strings.Contains(replay.panelGet("/api/status"), attention.ExpiredBeforeContext) {
		t.Fatal("状态 API 缺少过期原因")
	}

	if collectorExited() || !shadowListening(cfg.Web.Addr) {
		t.Fatal("关停前假采集或面板已退出")
	}
	// 先证实动作回执的下游入账，再对仍在运行的独立控制台发 Ctrl+C。
	shadowEventually(t, "模拟确认写回事件账本", func() bool {
		return replay.count("SELECT count(*) FROM event_log WHERE thread_id=? AND kind='action_sent' AND source='action_ledger'", replay.thread) == len(snapshots)
	})
	shadowInterrupt(t, fish.pid)
	fish.requireExit(t)
	shadowEventually(t, "假采集和面板随 fishd 退出", func() bool {
		return collectorExited() && !shadowListening(cfg.Web.Addr)
	})

	for _, message := range append(ordinary, oldChat...) {
		if len(replay.opportunities(message.ID)) != 0 ||
			replay.count("SELECT count(*) FROM action WHERE reply_to_event_id=? OR ?=ANY(evidence_event_ids)", message.ID, message.ID) != 0 {
			t.Errorf("应沉默的输入产生了机会或动作：%s", message.ID)
		}
	}
	replay.checkTotals(len(snapshots))
	checkShadowModel(t, model.inputs(), snapshots)
	if _, err := os.Stat(probe); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run 发送探针状态不符：%v", err)
	}
	model.close()
	shadowEventually(t, "假模型端口关闭", func() bool { return !shadowListening(strings.TrimPrefix(model.server.URL, "http://")) })
	shadowOK(t, store.Close())
	stopPG()
	t.Log("账本按入站 ID 对齐：普通与过期画面沉默，甲乙各确认一次，房间机会一次，排队接梗过期；4 条模拟回执，发送探针 0 次")
	t.Log("Ctrl+C 关停：fishd 退出码 0，假采集退出，面板、假模型和隔离 PostgreSQL 端口关闭")
}

func shadowConfig(root, dir, node, modelURL, panel string, fixture shadowFixture) config.Config {
	cfg := config.Default()
	cfg.DB.DSNEnv, cfg.DB.MigrateOnStart = "FISH_SHADOW_TEST_DSN", false
	cfg.Log.Dir = filepath.Join(dir, "logs")
	cfg.Identity.SelfID, cfg.Identity.SelfName = fixture.SelfID, "鱼"
	cfg.Persona.Dir = filepath.Join(root, "personas", "dafeiyu")
	cfg.Runtime.AttentionTickMS, cfg.Runtime.ShutdownTimeoutSeconds = 80, 5
	cfg.Attention.LiveRoomProactive = true
	cfg.Worker.Count = 1
	cfg.Action.DryRun, cfg.Action.AutoApproveLive = true, true
	cfg.Watch.Enabled, cfg.Watch.AutoStart = false, false
	cfg.Watch.VisionEnabled, cfg.Watch.AudioEnabled = false, false
	cfg.Web.Enabled, cfg.Web.Addr = true, panel
	cfg.Operator.TokenEnv = ""
	cfg.LLM.Enabled, cfg.LLM.BaseURL, cfg.LLM.Model = true, modelURL, "shadow-local"
	cfg.LLM.APIKeyEnv, cfg.LLM.TimeoutSeconds = "FISH_SHADOW_TEST_LLM_KEY", 20
	cfg.Memory.EmbeddingEnabled, cfg.Knowledge.Enabled = false, false
	cfg.Tools.WebSearchURL, cfg.Tools.WebSearchFallbacks = "", nil
	cfg.Channels = config.Channels{Live: config.BiliLive{
		Enabled: true, RoomID: fixture.Room, SelfID: fixture.SelfID,
		NodePath: node, CookieEnv: "FISH_SHADOW_TEST_COOKIE",
		ScriptPath: filepath.Join(dir, "collector.mjs"), SendScriptPath: filepath.Join(dir, "send-probe.mjs"),
	}}
	return cfg
}

func checkShadowProbe(t *testing.T, node, script, dir string) {
	t.Helper()
	control := filepath.Join(dir, "probe-positive-control")
	shadowOK(t, os.Mkdir(control, 0700))
	code, err := os.ReadFile(script)
	shadowOK(t, err)
	path := filepath.Join(control, filepath.Base(script))
	shadowOK(t, os.WriteFile(path, code, 0600))
	ctx, cancel := shadowCallContext(t)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, path)
	cmd.Env = shadowEnvironment()
	var exit *exec.ExitError
	if err := cmd.Run(); !errors.As(err, &exit) || exit.ExitCode() != 42 {
		t.Fatalf("发送探针正控未执行：%v", err)
	}
	raw, err := os.ReadFile(filepath.Join(control, "send.hit"))
	shadowOK(t, err)
	if string(raw) != "hit\n" {
		t.Fatal("发送探针正控应恰好写一次标记")
	}
}

func (r shadowReplay) panelGet(path string) string {
	client := http.Client{Timeout: time.Second}
	req, err := http.NewRequestWithContext(r.t.Context(), http.MethodGet, r.panel+path, nil)
	shadowOK(r.t, err)
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	body, err := io.ReadAll(resp.Body)
	shadowOK(r.t, err)
	return string(body)
}

func (r shadowReplay) stage(name string) []event.Event {
	r.t.Helper()
	started := time.Now()
	shadowOK(r.t, os.WriteFile(filepath.Join(r.dir, name), nil, 0600))
	var rows []event.Event
	for _, sample := range r.fixture.Stages[name] {
		id := r.thread + ":" + sample.ID
		var e event.Event
		shadowEventually(r.t, "入站并投影 "+id, func() bool {
			var err error
			e, err = r.store.Events.Get(r.t.Context(), id)
			if errors.Is(err, event.ErrNotFound) {
				return false
			}
			shadowOK(r.t, err)
			return r.count("SELECT count(*) FROM room_scene WHERE thread_id=? AND last_seq>=?", r.thread, e.Seq) == 1
		})
		wantTarget := ""
		if strings.HasPrefix(sample.Text, "@鱼 ") {
			wantTarget = r.fixture.SelfID
		}
		if e.ID != id || e.DedupeKey != id || e.ActorID != sample.UID || e.ActorName != sample.Name ||
			e.AddresseeID != wantTarget || e.Text != sample.Text || e.Source != "bilibili-live" ||
			e.ThreadID != r.thread || e.Channel != event.ChannelLive || e.Kind != event.KindMessage || e.Scope != event.ScopePublic ||
			e.OccurredAt.Before(started.Truncate(time.Millisecond)) || e.ReceivedAt.Before(e.OccurredAt) {
			r.t.Fatalf("入站证据不符：%s", id)
		}
		rows = append(rows, e)
	}
	if len(rows) == 0 {
		r.t.Fatalf("空夹具片段：%s", name)
	}
	return rows
}

func (r shadowReplay) observe(stage string) perception.Observation {
	r.t.Helper()
	spec := r.fixture.Visuals[stage]
	end := time.Now().UTC().Add(-time.Duration(spec.AgeSeconds) * time.Second)
	value := perception.Observation{
		ID: spec.ID, Source: "shadow-local", Modality: perception.ModalityVideo, Scope: event.ScopeRoom,
		ThreadID: r.thread, StreamID: r.fixture.Room, Start: end.Add(-time.Second), End: end,
		Summary: spec.Summary, Confidence: .9, Salience: .95,
	}
	shadowOK(r.t, r.store.Perception.SaveObservation(r.t.Context(), value))
	stored, err := r.store.Perception.PublicVisualObservations(r.t.Context(), perception.VisualQuery{ID: value.ID, ThreadID: r.thread, Limit: 1})
	shadowOK(r.t, err)
	if len(stored) != 1 || stored[0].Summary != value.Summary || !stored[0].End.Equal(end.Truncate(time.Microsecond)) {
		r.t.Fatalf("视觉观察未按夹具的 ID、摘要和时间入账：%s", value.ID)
	}
	return stored[0]
}

func (r shadowReplay) count(query string, args ...any) int {
	r.t.Helper()
	ctx, cancel := shadowCallContext(r.t)
	defer cancel()
	var n int
	shadowOK(r.t, r.store.DB.WithContext(ctx).Raw(query, args...).Scan(&n).Error)
	return n
}

func (r shadowReplay) opportunities(eventID string) []attention.Opportunity {
	r.t.Helper()
	ctx, cancel := shadowCallContext(r.t)
	defer cancel()
	var ids []string
	shadowOK(r.t, r.store.DB.WithContext(ctx).Raw("SELECT opportunity_id FROM reply_opportunity_event WHERE event_id=?", eventID).Scan(&ids).Error)
	var result []attention.Opportunity
	for _, id := range ids {
		op, err := r.store.Attention.GetOpportunity(ctx, id)
		shadowOK(r.t, err)
		result = append(result, op)
	}
	return result
}

func (r shadowReplay) confirm(kind attention.OpportunityKind, target, observation string, messages ...event.Event) corecontext.Snapshot {
	r.t.Helper()
	var op attention.Opportunity
	shadowEventually(r.t, "机会已完成 "+messages[0].ID, func() bool {
		got := r.opportunities(messages[0].ID)
		if len(got) != 1 || got[0].Status != attention.StatusCompleted {
			return false
		}
		op = got[0]
		return true
	})
	var ids []string
	for _, message := range messages {
		ids = append(ids, message.ID)
	}
	if op.Kind != kind || op.AddresseeID != target || op.ObservationID != observation ||
		!slices.Equal(sortedShadowIDs(op.EventIDs), sortedShadowIDs(ids)) ||
		(kind == attention.KindLiveRoom && !strings.Contains(op.Reason, "歪王冠")) {
		r.t.Fatalf("机会的目标或触发来源不符：%s", op.ID)
	}
	if kind == attention.KindLiveRoom {
		visuals, err := r.store.Perception.PublicVisualObservations(r.t.Context(), perception.VisualQuery{
			ID: observation, ThreadID: r.thread, Since: op.CreatedAt.Add(-attention.LiveEvidenceWindow), Until: op.CreatedAt, Limit: 1,
		})
		shadowOK(r.t, err)
		if len(visuals) != 1 {
			r.t.Fatal("房间机会引用了证据窗以外的观察")
		}
		for _, message := range messages {
			if age := op.CreatedAt.Sub(message.OccurredAt); age < 0 || age > attention.LiveEvidenceWindow {
				r.t.Fatalf("房间机会的弹幕超出证据窗：%s", message.ID)
			}
		}
	}
	var actionIDs []string
	shadowOK(r.t, r.store.DB.WithContext(r.t.Context()).Raw("SELECT id FROM action WHERE opportunity_id=?", op.ID).Scan(&actionIDs).Error)
	if len(actionIDs) != 1 {
		r.t.Fatalf("机会的动作数量不符：%s 有 %d 个", op.ID, len(actionIDs))
	}
	act, err := r.store.Actions.Get(r.t.Context(), actionIDs[0])
	shadowOK(r.t, err)
	wantReply := messages[0].ID
	if target == "" {
		wantReply = ""
	}
	if act.Status != action.StatusAcked || act.ActorID != r.fixture.SelfID || act.AddresseeID != target ||
		act.ThreadID != r.thread || act.ReplyToEventID != wantReply ||
		!slices.Equal(sortedShadowIDs(act.EvidenceEventIDs), sortedShadowIDs(ids)) {
		r.t.Fatalf("动作绑定或状态不符：%s", act.ID)
	}
	if r.count("SELECT count(*) FROM receipt WHERE action_id=? AND verified AND evidence='dryrun' AND platform_msg_id=?", act.ID, "dry-"+act.ID) != 1 ||
		r.count("SELECT count(*) FROM delivery_attempt WHERE action_id=? AND number=1 AND status='sent'", act.ID) != 1 ||
		r.count("SELECT count(*) FROM delivery_attempt WHERE action_id=?", act.ID) != 1 {
		r.t.Fatalf("模拟回执或尝试次数不符：%s", act.ID)
	}
	snapshot, err := r.store.Contexts.GetSnapshot(r.t.Context(), act.ContextSnapshotID)
	shadowOK(r.t, err)
	triggerSection := shadowSection(snapshot.Rendered, "本轮触发")
	var triggers []string
	for _, trigger := range snapshot.Triggers {
		triggers = append(triggers, trigger.EventID)
		if !slices.ContainsFunc(messages, func(e event.Event) bool {
			return e.ID == trigger.EventID && e.ActorID == trigger.ActorID && e.Text == trigger.Text
		}) {
			r.t.Fatalf("快照的触发原文或作者不符：%s", trigger.EventID)
		}
	}
	for _, message := range messages {
		if !strings.Contains(triggerSection, message.Text) {
			r.t.Fatalf("模型的本轮触发段缺少弹幕原文：%s", message.ID)
		}
	}
	if snapshot.Manifest.Opportunity != op.ID || snapshot.ThreadID != r.thread ||
		!slices.Equal(slices.Compact(sortedShadowIDs(triggers)), sortedShadowIDs(ids)) {
		r.t.Fatalf("动作快照缺少本轮触发来源：%s", act.ContextSnapshotID)
	}
	return snapshot
}

func sortedShadowIDs(ids []string) []string {
	result := slices.Clone(ids)
	slices.Sort(result)
	return result
}

func shadowSection(rendered, title string) string {
	_, body, _ := strings.Cut(rendered, "## "+title+"\n")
	text, _, _ := strings.Cut(body, "\n## ")
	return text
}

func (r shadowReplay) noOutput(opportunityID string) {
	r.t.Helper()
	if r.count("SELECT count(*) FROM context_snapshot WHERE manifest->>'opportunity_id'=?", opportunityID) != 0 ||
		r.count("SELECT count(*) FROM action WHERE opportunity_id=?", opportunityID) != 0 ||
		r.count("SELECT count(*) FROM delivery_attempt d JOIN action a ON a.id=d.action_id WHERE a.opportunity_id=?", opportunityID) != 0 {
		r.t.Fatalf("排队接梗产生了快照、动作或投递：%s", opportunityID)
	}
}

func (r shadowReplay) checkTotals(replies int) {
	r.t.Helper()
	if r.count("SELECT count(*) FROM reply_opportunity") != replies+1 ||
		r.count("SELECT count(*) FROM reply_opportunity WHERE kind='live_room' AND status='completed'") != 1 ||
		r.count("SELECT count(*) FROM context_snapshot") != replies ||
		r.count("SELECT count(*) FROM action") != replies ||
		r.count("SELECT count(*) FROM receipt") != replies ||
		r.count("SELECT count(*) FROM delivery_attempt") != replies ||
		r.count("SELECT count(*) FROM event_log WHERE thread_id<>? OR channel<>'live'", r.thread) != 0 {
		r.t.Fatal("全局账本数量、房间去重或线程范围不符")
	}
	var messages int
	for _, stage := range r.fixture.Stages {
		messages += len(stage)
	}
	if r.count("SELECT count(*) FROM event_log WHERE source='bilibili-live' AND kind='message'") != messages {
		r.t.Fatal("入站夹具存在漏采或重复记账")
	}
}

func checkShadowModel(t *testing.T, prompts []string, snapshots []corecontext.Snapshot) {
	t.Helper()
	seen := make(map[string]int)
	var reflections int
	for _, prompt := range prompts {
		if strings.Contains(prompt, "请只用这些事实写一段第一人称自我反思") {
			reflections++
			continue
		}
		var matches int
		for _, snapshot := range snapshots {
			if strings.HasPrefix(prompt, strings.TrimSpace(snapshot.Rendered)+"\n\n## 本次任务\n") {
				seen[snapshot.ID]++
				matches++
			}
		}
		if matches != 1 {
			t.Fatal("有回复模型请求无法唯一对应已确认动作的上下文快照")
		}
	}
	if reflections != 1 {
		t.Fatalf("启动反思的独立请求次数不符：%d", reflections)
	}
	for _, snapshot := range snapshots {
		if seen[snapshot.ID] != 1 {
			t.Fatalf("回复快照应发给模型一次：%s", snapshot.ID)
		}
	}
}
