package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/attention"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/runtime/toolruntime"
	"RaiseMyFish/internal/runtime/worker"
)

type callbackModel struct{ reasoner.Reasoner }

func (callbackModel) HasPromptUsageCallback() bool { return true }
func TestRoutingUsageCallback(t *testing.T) {
	r := &routingObservedReasoner{base: callbackModel{}}
	if c, ok := any(r).(interface{ HasPromptUsageCallback() bool }); !ok || !c.HasPromptUsageCallback() {
		t.Fatal("包装丢失回调标志，会重复观测")
	}
}

func TestMicroDebounce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		s := inmem.NewShadowStore()
		if err := s.EnsureOwnerPrivateTrust(ctx, event.ChannelQQ, []string{"peer"}); err != nil {
			t.Fatal(err)
		}
		model := llm.NewFake(llm.RuleReplier(nil, "```json\n"+`{"key":"tea","quote":"晚上喝红茶"}`+"\n```"))
		a := App{Stores: Stores{Experiences: s}, Config: config.Default(), LLMEnabled: true, Reasoner: model, Now: time.Now}
		a.Config.ShadowMemory.Enabled = true
		done := make(chan struct{})
		go func() { defer close(done); a.runMicro(ctx, time.Second) }()
		ev := event.Event{ID: "first", Source: "onebot", Channel: event.ChannelQQ, ThreadID: "qq:test:private:peer", Scope: event.ScopeUserPrivate, ActorID: "peer", Text: "我晚上喝红茶", Kind: event.KindMessage, OccurredAt: time.Now()}
		a.queueMicro(event.AppendResult{Event: ev, Inserted: true})
		time.Sleep(20 * time.Second)
		ev.ID = "second"
		ev.Text = "白天不喝"
		a.queueMicro(event.AppendResult{Event: ev, Inserted: true})
		ev.Source = "external"
		ev.ID = "other"
		ev.ThreadID = "qq:another:private:peer"
		a.queueMicro(event.AppendResult{Event: ev, Inserted: true})
		time.Sleep(44 * time.Second)
		synctest.Wait()
		if model.Calls() != 0 {
			t.Fatal("防抖前触发")
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		u := person.Audience{Account: person.Account{Channel: event.ChannelQQ, ExternalUserID: "peer"}, ThreadID: "qq:test:private:peer", PersonID: person.OwnerID, IsPrivate: true, AllowPrivateChannel: true}
		ident, ok, err := s.LookupIdentity(ctx, u.Account)
		if err != nil || !ok {
			t.Fatal(err)
		}
		u.PersonID = ident.PersonID
		rows, err := s.ListCoreMemory(ctx, u, 8)
		if err != nil || model.Calls() != 1 || len(rows) != 1 || rows[0].Origin != "micro_extract" || rows[0].Summary != "晚上喝红茶" || rows[0].ValidFrom.IsZero() {
			t.Fatalf("微提取 %v %d %+v", err, model.Calls(), rows)
		}
		cancel()
		<-done
	})
}

func TestStartupToolsAndCQR(t *testing.T) {
	cfg := config.Default()
	cfg.Tools.WebSearchURL = "https://search.invalid"
	cfg.Tools.WebSearchKeyEnv = "RMF_TEST_SEARCH"
	t.Setenv(cfg.Tools.WebSearchKeyEnv, "")
	m := llm.NewFake(llm.RuleReplier(nil, "红茶"))
	b := inmem.New()
	d := toolDeps{Config: &cfg, Model: m, Stores: Stores{Memory: b.Memory, Experiences: b.Shadow()}, WebSearch: queryEcho{}}
	cfg.ShadowMemory.Enabled = true
	loop, err := buildToolLoop(d)
	if err != nil {
		t.Fatal(err)
	}
	before := loop.SchemaText()
	if strings.Contains(before, "web_search") || slices.Contains((&App{Config: cfg}).buildCapabilityManifest().Features, "feature:web_search") {
		t.Fatal("缺少密钥仍注册搜索")
	}
	t.Setenv(cfg.Tools.WebSearchKeyEnv, "fixture")
	next, err := buildToolLoop(d)
	if err != nil || !strings.Contains(next.SchemaText(), "web_search") || !slices.Contains((&App{Config: cfg}).buildCapabilityManifest().Features, "feature:web_search") {
		t.Fatalf("搜索槽位 %v", err)
	}
	for _, tool := range buildTools(d) {
		if tool.Name != "memory_search" && tool.Name != "recall_experiences" {
			continue
		}
		s := toolruntime.Scope{ThreadID: "qq:group:test", ActorID: "peer"}
		s.ContextRequest.Audience = event.Audience{ThreadID: s.ThreadID, Channel: event.ChannelQQ, ActorID: s.ActorID}
		n := m.Calls()
		if _, err := tool.Run(t.Context(), `{"query":"红茶"}`, s); err != nil || m.Calls() != n {
			t.Fatalf("直白问句 %s %v", tool.Name, err)
		}
		if _, err := tool.Run(t.Context(), `{"query":"那个呢"}`, s); err != nil || m.Calls() != n+1 {
			t.Fatalf("指代改写 %s %v", tool.Name, err)
		}
	}
	if m.Calls() != 2 || loop.SchemaText() != before {
		t.Fatal("工具目录变化或改写次数错误")
	}
}

func TestWaveConfigAndPrefix(t *testing.T) {
	d := config.Default()
	if d.Memory.MicroExtractDebounceSeconds != 45 || !*d.Memory.CQREnabled || !*d.Channels.QQ.NativeVisionEnabled || d.Skills.AllowScripts {
		t.Fatal("默认开关错误")
	}
	path := filepath.Join(t.TempDir(), "wave.toml")
	if err := os.WriteFile(path, []byte(`[skills]
enabled=true
dir="fixtures"
allowed=["tea"]
allow_scripts=false
[memory]
micro_extract_debounce_seconds=30
cqr_enabled=false
[channels.qq]
trusted_owner_rooms=["qq:group:small"]
native_vision_enabled=false
`), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil || !cfg.Skills.Enabled || *cfg.Memory.CQREnabled || *cfg.Channels.QQ.NativeVisionEnabled || len(cfg.Channels.QQ.TrustedOwnerRooms) != 1 {
		t.Fatalf("配置加载 %v", err)
	}
	for _, n := range []int{29, 30, 60, 61} {
		cfg.Memory.MicroExtractDebounceSeconds = n
		if (cfg.Validate() == nil) != (n >= 30 && n <= 60) {
			t.Fatalf("微提取区间 %d", n)
		}
	}
	r := cc.Request{MaxPromptTokens: 4000, SkillsCatalog: strings.Repeat("s", 80)}
	var prefix string
	for _, state := range []string{"好奇", "开心"} {
		r.AAnchor = worker.BuildAAnchor(state)
		p := cc.BuildFourZonePrompt(r, []cc.SectionData{{Section: cc.SectionTrigger, Text: state}}, cc.FourZoneAuthState{})
		if p.Zone1Static != r.SkillsCatalog || !strings.Contains(p.RenderDynamicTurn(""), r.AAnchor) || strings.Contains(string(p.PrefixBytesBeforeBreakpoint2("")), r.AAnchor) {
			t.Fatal("目录或动态区错位")
		}
		if prefix != "" && prefix != string(p.PrefixBytesBeforeBreakpoint1("")) {
			t.Fatal("前缀漂移")
		}
		prefix = string(p.PrefixBytesBeforeBreakpoint1(""))
	}
	r.SkillsCatalog += "s"
	if cc.BuildFourZonePrompt(r, nil, cc.FourZoneAuthState{}).Zone1Static != "" {
		t.Fatal("目录超出 2%")
	}
}

func TestLocalWriteProof(t *testing.T) {
	ctx := t.Context()
	b := inmem.New()
	shadow := b.Shadow()
	if err := shadow.EnsureOwnerPrivateTrust(ctx, event.ChannelQQ, []string{"peer"}); err != nil {
		t.Fatal(err)
	}
	w := newRuntimeWriter(Stores{Events: b.EventLog, Attention: b.Attention, Experiences: shadow}, "fish", time.Now)
	e := event.Event{ID: "source", Channel: event.ChannelQQ, ThreadID: "qq:fish:private:peer", ActorID: "peer", Source: "onebot", Kind: event.KindMessage, Scope: event.ScopeUserPrivate, Text: "我喜欢红茶", OccurredAt: time.Now()}
	if _, err := b.EventLog.Append(ctx, e); err != nil {
		t.Fatal(err)
	}
	s := toolruntime.WriteSubject{OpportunityID: "first", EventIDs: []string{e.ID}, Audience: event.Audience{ActorID: e.ActorID, ThreadID: e.ThreadID, Channel: e.Channel, Private: true}}
	op := attention.Opportunity{ID: s.OpportunityID, Channel: e.Channel, ThreadID: e.ThreadID, AddresseeID: e.ActorID, EventIDs: s.EventIDs, Status: attention.StatusClaimed}
	if err := b.Attention.SaveOpportunity(ctx, op); err != nil {
		t.Fatal(err)
	}
	in := toolruntime.MemoryInput{CanonicalKey: "drink", Content: e.Text, Origin: "user"}
	receipt, err := w.UpsertMemory(ctx, s, in)
	if err != nil || receipt == "" {
		t.Fatalf("同步写 %v", err)
	}
	again, err := w.UpsertMemory(ctx, s, in)
	if err != nil || again != receipt {
		t.Fatalf("重放 %v", err)
	}
	for _, change := range []func(*toolruntime.WriteSubject, *toolruntime.MemoryInput){
		func(v *toolruntime.WriteSubject, _ *toolruntime.MemoryInput) { v.Audience.ActorID = "other" },
		func(v *toolruntime.WriteSubject, _ *toolruntime.MemoryInput) {
			v.Audience.Private = false
			v.Audience.ThreadID = "qq:group:test"
		},
		func(v *toolruntime.WriteSubject, _ *toolruntime.MemoryInput) { v.EventIDs = []string{"forged"} },
		func(_ *toolruntime.WriteSubject, q *toolruntime.MemoryInput) { q.Origin = "external" },
		func(_ *toolruntime.WriteSubject, q *toolruntime.MemoryInput) { q.SharedCrossChannel = true },
	} {
		v, q := s, in
		change(&v, &q)
		if got, err := w.UpsertMemory(ctx, v, q); err == nil || got != "" {
			t.Fatal("越权写入")
		}
	}
}
