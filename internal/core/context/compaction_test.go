package context

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func TestCompactionProjection(t *testing.T) {
	r := Request{ThreadID: "room", Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: "room"}}
	var turns []RecentTurn
	auth := FourZoneAuthState{Active: true}
	build := func() *FourZonePrompt {
		return BuildFourZonePrompt(r, []SectionData{{Section: SectionPersona, Text: "核心与样例"}, {Section: SectionToolSchemas, Text: "工具定义"}, {Section: SectionRecent, Payload: turns}}, auth)
	}
	var prev []byte
	for i := 1; i <= 60; i++ {
		r.Now = time.Unix(int64(i), 0)
		for _, self := range []bool{false, true} {
			seq := int64(len(turns) + 1)
			turns = append(turns, RecentTurn{At: r.Now, Seq: seq, EventID: fmt.Sprint(seq), Self: self, Scope: event.ScopeRoom, Text: fmt.Sprintf("消息%d", seq)})
		}
		p := build()
		if len(p.Zone3History) != 2*i || !bytes.HasPrefix(p.PrefixBytesBeforeBreakpoint2(""), prev) || strings.Contains(p.Zone1Static, "工具定义") {
			t.Fatal(i)
		}
		prev = p.PrefixBytesBeforeBreakpoint2("")
	}
	head, tail := PlanCompactionSplit(turns, 0)
	if len(head) != 92 || len(tail) != 28 || tail[0].Seq != 93 {
		t.Fatal(len(head), len(tail))
	}
	r.Compaction = &CompactionSnapshot{RuntimeKey: RuntimeKey{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "room"}, StartSeq: 1, EndSeq: 92, SummaryText: "主线", SideConstraints: []SideConstraint{{Content: "称呼"}, {Content: "约定"}, {Content: "群规"}}}
	turns = append(turns, RecentTurn{Seq: 121, Attempt: true, Text: "草稿"}, RecentTurn{Seq: 122, Kind: "assistant_attempt", Text: "草稿"})
	p := build()
	before, after, ok := strings.Cut(p.Zone2Session, "<side_constraints>")
	if !ok || !strings.Contains(before, "主线") || strings.Contains(after, "主线") || len(p.Zone3History) != 28 || !strings.Contains(p.Zone3History[0].Content, `<retained_user_message original_time="1970-01-01T00:00:47Z" seq="93">`) {
		t.Fatal(p)
	}
	for _, v := range []string{"称呼", "约定", "群规"} {
		if !strings.Contains(after, v) {
			t.Fatal(v)
		}
	}
	r.Compaction.EndSeq = 2
	r.Compaction.ThrashCount = 3
	if len(build().Zone3History) != 28 {
		t.Fatal("熔断后未保留最新14轮")
	}
	r.Compaction.ThreadID = "foreign"
	if p := build(); p.Zone2Session != "" || len(p.Zone3History) != 120 {
		t.Fatal("跨线程快照生效")
	}
}

func TestToolPairSplit(t *testing.T) {
	turns := []RecentTurn{{Text: "旧"}, {Self: true, Text: "回答"}, {Text: "请求"}, {ToolCalls: []HistoryToolCall{{ID: "a"}, {ID: "b"}}}, {ToolCallID: "b", Text: "结果"}, {ToolCallID: "a", Text: "结果"}, {Self: true, Text: "回答"}}
	for i := 0; i < 13; i++ {
		turns = append(turns, RecentTurn{Text: "下一轮"}, RecentTurn{Text: "回答", Self: true})
	}
	for i := range turns {
		turns[i].Scope = event.ScopePublic
	}
	head, tail := PlanCompactionSplit(turns, 14)
	if len(head) != 2 || len(tail) != 31 {
		t.Fatal(len(head), len(tail))
	}
	p := BuildFourZonePrompt(Request{}, []SectionData{{Section: SectionRecent, Payload: tail}}, FourZoneAuthState{Active: true})
	msgs, _ := p.BuildMessages("", "")
	if len(msgs) < 5 || len(msgs[2].ToolCalls) != 2 || msgs[3].ToolCallID != "b" || msgs[4].ToolCallID != "a" {
		t.Fatal(msgs)
	}
	for budget := 1; budget <= p.Zone3Tokens; budget++ {
		got, _, used := budgetHistory(p.Zone3History, budget, nil)
		if used > budget || len(got) > 26 && len(got) != 31 {
			t.Fatal(budget, got)
		}
	}
}

func TestThrashAndCalibration(t *testing.T) {
	s := ThrashState{Count: 2}
	s, alarm := s.Observe(100, 80)
	if alarm || s.Count != 0 {
		t.Fatal(s)
	}
	for i := 1; i <= 4; i++ {
		s, alarm = s.Observe(100, 81)
		if alarm != (i == 3) || s.ThrashTripped != (i >= 3) {
			t.Fatal(s)
		}
	}
	var cal TokenCalibrator
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Go(func() { cal.Observe(100, 200); cal.Estimate("中文") })
	}
	wg.Wait()
	if cal.Factor() < 1.99 || cal.Factor() > 2 {
		t.Fatal(cal.Factor())
	}
	for range 100 {
		cal.Observe(1, 10000)
	}
	if cal.Factor() > 2.5 {
		t.Fatal(cal.Factor())
	}
}

func TestElasticLimits(t *testing.T) {
	turns := []RecentTurn{{Scope: event.ScopePublic, Text: strings.Repeat("字", 6000)}}
	data := []SectionData{{Section: SectionRecent, Payload: turns}, {Section: SectionScene, Text: strings.Repeat("景", 4000)}}
	p := BuildFourZonePrompt(Request{}, data, FourZoneAuthState{Active: true})
	if p.Zone3Tokens < 3000 || p.Zone4Tokens < 1900 {
		t.Fatal(p.Zone3Tokens, p.Zone4Tokens)
	}
	p = BuildFourZonePrompt(Request{MaxPromptTokens: 3500, Zone2MaxTokens: 3100, Zone3MaxTokens: 600}, data, FourZoneAuthState{Active: true})
	if p.Zone3Tokens+p.Zone4Tokens > 3500 || p.Zone3Tokens < 3000 || p.Zone4Budget > 498 {
		t.Fatal(p.Zone3Tokens, p.Zone4Tokens)
	}
}
