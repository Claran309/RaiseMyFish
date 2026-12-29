package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/config"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/policy"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/operator"
	"RaiseMyFish/internal/runtime/worker"
)

func TestPG17OneBotMemoryAndVision(t *testing.T) {
	if os.Getenv("FISH_REFACTOR_DSN") == "" {
		t.Skip("需要隔离 PG17")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		if strings.Contains(string(b), "仅总结历史资料") {
			wrapped := "<think>测试</think>\n```json\n{\"Summary\":\"泡茶记录\"}\n```"
			_, _ = fmt.Fprintf(w, `{"model":"wave-summary","usage":{"prompt_tokens":19,"completion_tokens":7},"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, wrapped)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if !strings.Contains(string(b), "memory_upsert") {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"好呀"}}]}`)
			return
		}
		calls = append(calls, string(b))
		switch len(calls) {
		case 1:
			http.Error(w, "unsupported", 400)
		case 2:
			args := `{"canonical_key":"drink","content":"晚上喝红茶","origin":"user","shared_cross_channel":false}`
			_, _ = fmt.Fprintf(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"write","type":"function","function":{"name":"memory_upsert","arguments":%q}}]}}]}`, args)
		case 3:
			args := `{"action_summary":"下次聊红茶","kind":"conversation","shared_cross_channel":false}`
			_, _ = fmt.Fprintf(w, `{"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"promise","type":"function","function":{"name":"commitment_upsert","arguments":%q}}]}}]}`, args)
		default:
			_, _ = io.WriteString(w, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"好呀。"}}]}`)
		}
	}))
	defer srv.Close()
	cfg := config.Default()
	cfg.Web.Enabled = false
	cfg.Context.CompactionSoftWatermark = 100
	cfg.Channels.Live.Enabled = false
	cfg.Channels.Comment.Enabled = false
	cfg.Channels.DM.Enabled = false
	cfg.Watch.VisionEnabled = false
	cfg.Watch.Enabled = false
	cfg.Channels.QQ.Enabled = true
	cfg.Channels.QQ.SelfID = "wave-fish"
	cfg.Channels.QQ.WebhookAddr = freeLocalAddr(t)
	cfg.Channels.QQ.Endpoint = srv.URL
	cfg.Channels.QQ.TokenEnv = ""
	cfg.Identity.SelfID = "wave-fish"
	cfg.Identity.SelfName = "鱼"
	cfg.Identity.OwnerIDs = []string{"wave-peer"}
	cfg.ShadowMemory.Enabled = true
	cfg.Growth.Enabled = true
	cfg.Persona.Dir = writeLargeSyntheticPersona(t)
	cfg.Action.DryRun = true
	cfg.Action.AutoApproveDM = true
	cfg.LLM.Enabled = true
	cfg.LLM.Model = "fixture"
	cfg.LLM.BaseURL = srv.URL
	cfg.LLM.APIKeyEnv = "RMF_TEST_MODEL"
	t.Setenv(cfg.LLM.APIKeyEnv, "mock")
	cfg.Skills.Enabled = true
	cfg.Skills.Dir = t.TempDir()
	dir := filepath.Join(cfg.Skills.Dir, "tea")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: tea\ndescription: 试泡红茶\nversion: 1\n---\n技能正文"), 0600); err != nil {
		t.Fatal(err)
	}
	a, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(ctx)
	ch := a.Channels[0]
	run, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = ch.Start(run, a) }()
	defer func() { stop(); _ = ch.Close(); <-done }()
	client := http.Client{Timeout: 2 * time.Second}
	thread := "qq:wave-fish:private:wave-peer"
	// 预填已落库的本人历史，不生成额外回复机会。
	for i := 0; i < 16; i++ {
		e := event.Event{ID: fmt.Sprintf("wave-history-%d", i), ThreadID: thread, Source: "onebot", Channel: event.ChannelQQ, ActorID: "wave-peer", Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: fmt.Sprintf("这是第%d天的泡茶记录", i), OccurredAt: time.Now().Add(time.Duration(i-20) * time.Minute)}
		if _, err := a.Stores.Events.Append(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	payload := `{"post_type":"message","message_type":"private","self_id":"wave-fish","user_id":"wave-peer","message_id":"wave-msg","raw_message":"记住我晚上喝红茶，下次聊红茶 [CQ:image,url=https://img.invalid/tea]"}`
	for {
		resp, err := client.Post("http://"+cfg.Channels.QQ.WebhookAddr+"/onebot/event", "application/json", strings.NewReader(payload))
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatal(resp.StatusCode)
			}
			break
		}
		if ctx.Err() != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := a.Room.Wait(ctx, thread); err != nil {
		t.Fatal(err)
	}
	// 使用本轮入站后的状态，避免断言绑定到空状态或后续动作改变的状态。
	state, err := a.State.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	summary := state.ProactiveRestReason()
	if summary == "" && state.Mood >= 0.68 && state.Engagement >= 0.65 {
		summary = "心情轻快"
	}
	anchor := worker.BuildAAnchor(summary)
	if _, err := a.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) < 4 {
		t.Fatalf("工具链仅 %d 步", len(calls))
	}
	var schema string
	for i, raw := range calls {
		var req struct {
			Tools    json.RawMessage
			Messages []struct{ Content json.RawMessage }
		}
		if err := json.Unmarshal([]byte(raw), &req); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			schema = string(req.Tools)
		}
		if string(req.Tools) != schema || !strings.Contains(schema, "skill_read_file") || strings.Contains(schema, "web_search") {
			t.Fatal("目录异常")
		}
		if strings.Contains(raw, "https://img.invalid/tea") != (i == 0) || strings.Contains(raw, `"image_url"`) != (i == 0) {
			t.Fatalf("多模态或降级异常 %d", i)
		}
		if len(req.Messages) == 0 || !strings.Contains(string(req.Messages[0].Content), "tea 试泡红茶") {
			t.Fatal("静态目录缺失")
		}
		if strings.Contains(string(req.Messages[0].Content), anchor) || !strings.Contains(raw, anchor) {
			t.Fatal("实时锚点缺失或进入静态前缀")
		}
	}
	audit, err := a.Stores.Audit.ListAudit(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"memory_upsert", "commitment_upsert"} {
		for _, action := range []string{"tool_authorized", "tool_executed"} {
			if !slices.ContainsFunc(audit, func(e obs.AuditEntry) bool { return e.Subject == tool && e.Action == action }) {
				t.Fatal(tool, action)
			}
		}
	}
	s := a.Stores.Experiences.(microSource)
	u := person.Audience{Account: person.Account{Channel: event.ChannelQQ, ExternalUserID: "wave-peer"}, IsPrivate: true, AllowPrivateChannel: true, ThreadID: thread}
	id, ok, err := s.LookupIdentity(ctx, u.Account)
	if err != nil || !ok {
		t.Fatal(err)
	}
	u.PersonID = id.PersonID
	denied := operator.NewToolGateway(policy.DefaultToolPolicy(), nil, nil, nil)
	call := operator.ToolCall{Tool: "memory_upsert", Channel: string(u.Channel), ThreadID: thread, Actor: u.ExternalUserID, Private: true, Authorized: true}
	result, err := denied.ExecuteLocal(ctx, call, func(run context.Context) (string, error) {
		receipt, err := s.UpsertCoreMemory(run, u, memory.CoreMemoryInput{CanonicalKey: "audit-missing", Summary: "不应写入", SourceEventID: "wave-history-0"})
		return receipt.ReceiptID, err
	})
	if err != nil || result.Status != "denied" || result.Code != "local_denied" {
		t.Fatal("缺审计未拒绝", err)
	}
	rows, err := s.ListCoreMemory(ctx, u, 8)
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(rows, func(r memory.CoreMemoryIndex) bool { return r.CanonicalKey == "audit-missing" }) {
		t.Fatal("缺审计仍写入")
	}
	for _, row := range rows {
		if row.Summary == "晚上喝红茶" && row.Scope == event.ScopeUserPrivate && row.SourceReceiptID != "" && strings.Contains(calls[2], row.SourceReceiptID) && strings.Contains(calls[2], "committed") && strings.Contains(calls[3], "promise-") {
			checkPGFold(t, ctx, a, u)
			return
		}
	}
	t.Fatalf("未找到真实写回执，条目 %d，回执次数 %d", len(rows), strings.Count(calls[3], "committed"))
}

func checkPGFold(t *testing.T, ctx context.Context, a *App, u person.Audience) {
	t.Helper()
	k := cc.RuntimeKey{Scope: event.ScopeUserPrivate, Channel: u.Channel, ThreadID: u.ThreadID, OwnerID: u.PersonID}
	deadline := time.Now().Add(5 * time.Second)
	for {
		x, ok, err := a.Stores.Compactions.LatestCompaction(ctx, u, k)
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			if x.SummaryText != "泡茶记录" {
				t.Fatal("压缩结果未清理包装")
			}
			break
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			t.Fatal("压缩快照未落库")
		}
		time.Sleep(20 * time.Millisecond)
	}
	rows, err := a.Stores.Usage.ListUsage(ctx, obs.UsageQuery{Purpose: "session_compaction", Model: "wave-summary", Limit: 5})
	if err != nil || len(rows) != 1 || rows[0].PromptTokens == nil || *rows[0].PromptTokens != 19 {
		t.Fatalf("压缩账本 %d %v", len(rows), err)
	}
	v := a.Metrics.Snapshot().LLMTokens[obs.MetricsPurpose("session_compaction")]
	if v.Prompt != 19 || v.Completion != 7 {
		t.Fatal("压缩计量异常")
	}
}
