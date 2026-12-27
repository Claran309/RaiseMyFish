package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
)

// 模拟供应商故意在二次改写时返回旧话题。以入站幂等键核对实际确认的回复。
func TestM49PrivateReplyKeepsCurrentTurn(t *testing.T) {
	for _, backend := range []string{"inmem", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			if backend == "postgres" && os.Getenv("FISH_REFACTOR_DSN") == "" {
				t.Skip("需要隔离 PostgreSQL")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			turns := []struct{ question, answer string }{
				{"我们的接头口令呢？", "“蓝帆出海”——接上了。"},
				{"我上次什么时候离开的？", "昨晚九点左右，大概十三小时。"},
				{"听说我去看鲸了？", "“听说”后面呢？看鲸的事我还不知道。"},
			}
			var turn, rewrites atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Messages []struct{ Content string } }
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) == 0 {
					http.Error(w, "消息为空", 400)
					return
				}
				tc := turns[turn.Load()]
				answer := tc.answer
				last := req.Messages[len(req.Messages)-1].Content
				if strings.Contains(last, "即将发送的回复草稿") {
					rewrites.Add(1)
					answer = "旧口令，接上了。"
				} else if !strings.Contains(last, tc.question) {
					t.Errorf("末条任务缺本轮问题 %q", tc.question)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"model":"m49","choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`, answer)
			}))
			defer server.Close()
			self := "fish-m49-" + fmt.Sprint(time.Now().UnixNano())
			clock := newSafeTestClock(time.Now().UTC())
			var a *App
			var err error
			if backend == "postgres" {
				cfg := postgresTestConfig(t)
				cfg.Identity.SelfID = self
				cfg.Action.AutoApproveDM = true
				cfg.Watch.Enabled = false
				cfg.LLM.Enabled = true
				cfg.LLM.BaseURL = server.URL + "/v1"
				cfg.LLM.Model = "m49"
				cfg.LLM.APIKeyEnv = "FISH_M49_MOCK_KEY"
				t.Setenv(cfg.LLM.APIKeyEnv, "synthetic")
				a, err = New(ctx, cfg)
			} else {
				client, e := llm.NewOpenAI(llm.OpenAIOptions{BaseURL: server.URL + "/v1", APIKey: "synthetic", Model: "m49", Timeout: 5 * time.Second})
				if e != nil {
					t.Fatal(e)
				}
				a, err = NewDemo(ctx, DemoOptions{Now: clock.Now, SelfID: self, SelfName: "鱼", Reasoner: client, LLMEnabled: true, AutoApproveDM: true})
			}
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close(ctx)

			for i, tc := range turns {
				turn.Store(int32(i))
				key := fmt.Sprintf("turn-%d", i)
				// 内存用可控时钟连续换话题，PG 实钟用独立会话避免触发同一人的 8 秒冷却。
				peer := "peer-m49"
				now := time.Now().UTC()
				if backend == "postgres" {
					peer += key
				} else {
					clock.Advance(time.Minute)
					now = clock.Now()
				}
				thread := "dm:" + self + ":" + peer
				ev := event.MarkDMInboundEligible(event.Event{ID: thread + ":" + key, ThreadID: thread, Channel: event.ChannelDM, ActorID: peer, AddresseeID: self, Kind: event.KindMessage, Text: tc.question, Scope: event.ScopeUserPrivate, Salience: 1, OccurredAt: now, ReceivedAt: now}, self, peer, key)
				ingest(t, ctx, a, ev)
				if err := a.Room.Wait(ctx, thread); err != nil {
					t.Fatal(err)
				}
				if _, err := a.Tick(ctx); err != nil {
					t.Fatal(err)
				}
				k, _ := event.DMReplyIdempotencyKey(ev)
				got, err := a.Stores.Actions.GetByKey(ctx, k)
				if err != nil || got.Status != action.StatusAcked || got.Text != tc.answer || got.ReplyToEventID != ev.ID {
					t.Errorf("第%d轮回复错误 status=%s text=%q err=%v", i, got.Status, got.Text, err)
				}
			}
			if n := rewrites.Load(); n != 0 {
				t.Errorf("合规私聊稿触发 %d 次改写", n)
			}
		})
	}
}
