package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/self"
)

func TestSharedNarrativeIsolation(t *testing.T) {
	for _, backend := range []string{"inmem", "postgres"} {
		t.Run(backend, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			clock := newMutableClock(time.Now().UTC())
			var mu sync.Mutex
			var inputs []string
			const (
				private = "合成标记A私信发言"
				room    = "合成标记限定线程发言"
				public  = "合成标记允许共享发言"
				dmSeed  = "请确认这条合成私信"
				badDM   = "合成标记误标公开私信"
				pending = "合成标记未确认发言"
				other   = "合成标记其他身份"
			)
			record := func(input string) string {
				mu.Lock()
				inputs = append(inputs, input)
				mu.Unlock()
				switch {
				case strings.Contains(input, dmSeed) && !strings.Contains(input, "本轮验证"):
					return private
				case strings.Contains(input, "第一人称自我反思"):
					if strings.Contains(input, public) {
						return "反思引用：" + public
					}
					return "本轮没有公开发言可引用。"
				default:
					return "收到。"
				}
			}
			var a *App
			var err error
			if backend == "postgres" {
				if os.Getenv("FISH_REFACTOR_DSN") == "" {
					t.Skip("未设置 FISH_REFACTOR_DSN，跳过 PostgreSQL 共享自述集成测试")
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					var req struct {
						Messages []struct{ Content string }
					}
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						http.Error(w, "请求解码失败", http.StatusBadRequest)
						return
					}
					var content []string
					for _, msg := range req.Messages {
						content = append(content, msg.Content)
					}
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":%q},"finish_reason":"stop"}]}`,
						record(strings.Join(content, "\n")))
				}))
				defer server.Close()
				cfg := postgresTestConfig(t)
				cfg.Identity.SelfID = fmt.Sprintf("fish-narrative-%d", time.Now().UnixNano())
				cfg.Action.AutoApproveDM = true
				cfg.Watch.Enabled = false
				cfg.LLM.Enabled, cfg.LLM.BaseURL, cfg.LLM.Model = true, server.URL, "fake"
				cfg.LLM.APIKeyEnv = "FISH_NARRATIVE_TEST_LLM_KEY"
				t.Setenv(cfg.LLM.APIKeyEnv, "fake")
				a, err = New(ctx, cfg)
			} else {
				a, err = NewDemo(ctx, DemoOptions{
					AutoApproveDM: true, LLMEnabled: true, Now: clock.Now,
					Script: func(req reasoner.Request) (reasoner.Response, error) {
						text := record(req.System + "\n" + req.User)
						if req.Purpose == "tool_react" {
							text = fmt.Sprintf(`{"action":"final","final":%q}`, text)
						}
						return reasoner.Response{Text: text}, nil
					},
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			defer a.Close(ctx)
			a.Now = clock.Now
			// 集成库可以连续运行多次，确保本轮种下的旧记录和新结果依次成为最新归档。
			previous, err := a.Stores.Self.LatestNarrative(ctx, "")
			if err != nil && !errors.Is(err, self.ErrNotFound) {
				t.Fatal(err)
			}
			if err == nil && !previous.CreatedAt.Before(clock.Now()) {
				clock.Advance(previous.CreatedAt.Sub(clock.Now()) + time.Millisecond)
			}
			selfID := a.Config.Identity.SelfID
			suffix := fmt.Sprint(time.Now().UnixNano())
			dmA := "dm:narrative-a-" + suffix
			dmB := "dm:narrative-b-" + suffix
			live := "live:narrative-" + suffix
			source := "live:narrative-source-" + suffix
			ask := func(thread, peer, question string, ch event.Channel, scope event.Scope) {
				t.Helper()
				ev := event.Event{
					ThreadID: thread, Channel: ch, Scope: scope, ActorID: peer,
					AddresseeID: selfID, Kind: event.KindMessage, Text: question, Salience: 1, OccurredAt: clock.Now(),
				}
				if ch == event.ChannelDM {
					ev = event.MarkDMInboundEligible(ev, selfID, peer, fmt.Sprintf("msg-%d", clock.Now().UnixNano()))
				}
				ingest(t, ctx, a, ev)
				if err := a.Room.Wait(ctx, thread); err != nil {
					t.Fatal(err)
				}
				if _, err := a.Tick(ctx); err != nil {
					t.Fatal(err)
				}
			}
			ask(dmA, "u-a", dmSeed, event.ChannelDM, event.ScopeUserPrivate)
			confirmed, err := a.Stores.Events.List(ctx, event.Query{
				ThreadIDs: []string{dmA}, Kinds: []event.Kind{event.KindActionSent},
			})
			if err != nil || len(confirmed) != 1 || confirmed[0].Text != private || confirmed[0].Scope != event.ScopeUserPrivate {
				t.Fatalf("缺少 A 已确认的私信发言：%+v，%v", confirmed, err)
			}
			var payload struct {
				ActionID string `json:"action_id"`
			}
			if err := json.Unmarshal(confirmed[0].Payload, &payload); err != nil {
				t.Fatal(err)
			}
			acked, err := a.Stores.Actions.Get(ctx, payload.ActionID)
			if err != nil || acked.ThreadID != dmA || acked.Text != private || !acked.Said() {
				t.Fatalf("缺少 A 的已验证回执：%+v，%v", acked, err)
			}
			publicID := "narrative-public-" + suffix
			roomID := "narrative-room-" + suffix
			// 合成已确认事件。公开和线程限定发言来自同一个直播线程。
			for _, sent := range []event.Event{
				{ID: publicID, Scope: event.ScopePublic, Text: public},
				{ID: roomID, Scope: event.ScopeRoom, Text: room},
			} {
				sent.ThreadID, sent.Channel, sent.Kind, sent.ActorID = source, event.ChannelLive, event.KindActionSent, selfID
				sent.Source = confirmed[0].Source
				ingest(t, ctx, a, sent)
			}
			for _, e := range []event.Event{
				{ThreadID: dmA, Channel: event.ChannelDM, ActorID: selfID, Kind: event.KindActionSent, Text: badDM},
				{ThreadID: source, Channel: event.ChannelLive, ActorID: selfID, Kind: event.KindReceipt, Text: pending},
				{ThreadID: source, Channel: event.ChannelLive, ActorID: "other-fish", Kind: event.KindActionSent, Text: other},
			} {
				e.Scope = event.ScopePublic
				if _, err := a.Stores.Events.Append(ctx, e); err != nil {
					t.Fatal(err)
				}
			}

			checkReply := func(thread, peer, question string, ch event.Channel, scope event.Scope, wantNarrative string, absent ...string) {
				t.Helper()
				mu.Lock()
				before := len(inputs)
				mu.Unlock()
				ask(thread, peer, question, ch, scope)
				snaps, err := a.Stores.Contexts.ListSnapshots(ctx, thread, 20)
				if err != nil {
					t.Fatal(err)
				}
				var rendered, narrative string
				for _, snap := range snaps {
					if strings.Contains(snap.Rendered, question) {
						rendered, narrative = snap.Rendered, snap.SelfCard.Narrative
						break
					}
				}
				mu.Lock()
				modelInputs := slices.Clone(inputs[before:])
				mu.Unlock()
				modelText := strings.Join(modelInputs, "\n")
				if rendered == "" || !strings.Contains(modelText, question) {
					t.Fatalf("缺少 %s 的快照或模型请求，快照=%t，模型请求=%d", question, rendered != "", len(modelInputs))
				}
				for _, mark := range absent {
					if strings.Contains(rendered, mark) || strings.Contains(narrative, mark) {
						t.Errorf("%s 的快照含越权标记 %q", question, mark)
					}
					if strings.Contains(modelText, mark) {
						t.Errorf("%s 的模型输入含越权标记 %q", question, mark)
					}
				}
				if wantNarrative != "" && (!strings.Contains(narrative, wantNarrative) || !strings.Contains(modelText, wantNarrative)) {
					t.Errorf("%s 缺少可信共享自述 %q", question, wantNarrative)
				}
				if thread == dmA && (!strings.Contains(rendered, private) ||
					!strings.Contains(modelText, private) || strings.Contains(narrative, private)) {
					t.Errorf("A 私信发言应继续经原会话上下文进入模型")
				}
			}

			legacyMark := "历史合成标记无来源"
			stamp := clock.Now()
			if err := a.Stores.Self.SaveNarrative(ctx, self.Narrative{
				ID: "legacy-no-sources-" + suffix, PeriodKind: "day", PeriodStart: stamp, PeriodEnd: stamp,
				CreatedAt: stamp, Version: 1, Text: legacyMark,
			}); err != nil {
				t.Fatal(err)
			}
			checkReply("live:before-refresh-"+suffix, "u-live", "本轮验证升级后的首个回复",
				event.ChannelLive, event.ScopePublic, "", legacyMark)
			clock.Advance(time.Second)
			if err := a.RefreshNarrative(ctx); err != nil {
				t.Fatal(err)
			}
			day, err := a.Stores.Self.LatestNarrative(ctx, "day")
			if err != nil || !slices.Equal(day.SourceEventIDs, []string{publicID}) || !strings.Contains(day.Text, public) ||
				strings.Contains(day.Text, private) || strings.Contains(day.Text, room) {
				t.Errorf("确定性自述必须只含可共享发言，实际为 %+v，%v", day, err)
			}
			forbidden := []string{private, room, badDM, pending, other, legacyMark}
			checkReply(live, "u-live", "本轮验证直播隔离", event.ChannelLive, event.ScopePublic, public, forbidden...)
			checkReply(dmB, "u-b", "本轮验证乙的隔离", event.ChannelDM, event.ScopeUserPrivate, public, forbidden...)
			clock.Advance(10 * time.Second)
			checkReply(dmA, "u-a", "本轮验证甲原会话", event.ChannelDM, event.ScopeUserPrivate, public, room)

			oldCases := []struct {
				name      string
				version   int64
				ids       []string
				actionIDs []string
			}{
				{name: "公开来源无法证实全文", version: 1, ids: []string{publicID}},
				{name: "混有私信", version: 1, ids: []string{publicID, confirmed[0].ID}},
				{name: "混有线程记录", version: 1, ids: []string{publicID, roomID}},
				{name: "共享版本的来源已缺失", version: self.SharedNarrativeVersion, ids: []string{"missing-" + suffix}},
				{name: "共享版本混有私信", version: self.SharedNarrativeVersion, ids: []string{publicID, confirmed[0].ID}},
				{name: "共享版本混有线程记录", version: self.SharedNarrativeVersion, ids: []string{publicID, roomID}},
				{name: "未核验的动作来源", version: self.SharedNarrativeVersion, actionIDs: []string{"action-" + suffix}},
			}
			for i, tc := range oldCases {
				clock.Advance(time.Second)
				stamp := clock.Now()
				mark := "历史合成标记" + tc.name
				forbidden = append(forbidden, mark)
				id := "legacy-" + tc.name + "-" + suffix
				if err := a.Stores.Self.SaveNarrative(ctx, self.Narrative{
					ID: id, PeriodKind: "day", PeriodStart: stamp, PeriodEnd: stamp,
					CreatedAt: stamp, Version: tc.version, Text: mark, SourceEventIDs: tc.ids, SourceActionIDs: tc.actionIDs,
				}); err != nil {
					t.Fatal(err)
				}
				archived, err := a.Stores.Self.LatestNarrative(ctx, "")
				if err != nil || archived.ID != id {
					t.Fatalf("测试记录应保存在归档中并排在首位：%+v，%v", archived, err)
				}
				legacyLive := fmt.Sprintf("live:legacy-%d-%s", i, suffix)
				checkReply(legacyLive, "u-live", "本轮验证旧自述"+tc.name, event.ChannelLive, event.ScopePublic, public, forbidden...)
			}

			// 把周期任务时钟推进到旧自述之后，反思应写出并使用安全的新记录。
			stamp = clock.Now()
			if err := a.Stores.Self.SaveNarrative(ctx, self.Narrative{
				ID: "legacy-reflection-" + suffix, PeriodKind: "reflection", PeriodStart: stamp, PeriodEnd: stamp,
				CreatedAt: stamp, Version: 1, Text: private, SourceEventIDs: []string{confirmed[0].ID},
			}); err != nil {
				t.Fatal(err)
			}
			clock.Advance(time.Second)
			if err := a.handleReflectionJob(ctx, jobsJob()); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			var reflectionInput string
			for _, input := range inputs {
				if strings.Contains(input, "第一人称自我反思") {
					reflectionInput = input
				}
			}
			mu.Unlock()
			if !strings.Contains(reflectionInput, public) {
				t.Errorf("反思模型应只收到可共享发言，实际为 %q", reflectionInput)
			}
			for _, mark := range forbidden {
				if strings.Contains(reflectionInput, mark) {
					t.Errorf("反思模型输入含越权标记 %q", mark)
				}
			}
			reflection, err := a.Stores.Self.LatestNarrative(ctx, "")
			if err != nil || reflection.PeriodKind != "reflection" || !slices.Equal(reflection.SourceEventIDs, []string{publicID}) {
				t.Errorf("新反思应覆盖使用旧记录的机会，实际为 %+v，%v", reflection, err)
			}
			checkReply("live:after-reflection-"+suffix, "u-live", "本轮验证新反思", event.ChannelLive, event.ScopePublic,
				"反思引用："+public, forbidden...)
		})
	}
}
