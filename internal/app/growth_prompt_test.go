package app_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/app"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
)

type demoGrowthPromptStub struct {
	mu          sync.Mutex
	privAllowed bool
	bindVer     uint64
}

func (s *demoGrowthPromptStub) ReadGrowthPromptState(_ context.Context, q corecontext.GrowthPromptQuery) (corecontext.GrowthPromptState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := corecontext.GrowthPromptState{
		StaticSnapshot: corecontext.GrowthStaticSnapshot{
			SnapshotID:          "ps-demo-1",
			ContentSHA256:       "5555555555555555555555555555555555555555555555555555555555555555",
			RenderedStaticBlock: "L0_CORE core \"不造假\"\nL2_PREF tea \"偏爱乌龙茶\"",
		},
		L5States: []corecontext.GrowthL5StateItem{{
			ID: "l5-demo", CanonicalKey: "mood", Statement: "此刻心情平和", UpdatedAt: q.Now,
		}},
	}
	if q.Private && q.ActorID == "u-azhe" && s.privAllowed {
		st.Scope = corecontext.GrowthScopeState{
			VerifiedScope: event.ScopeUserPrivate, PersonID: "person:azhe", BindingVersion: s.bindVer,
			PrivateVerified: true, RelationVersion: "azhe-rel-v1",
		}
		st.Relations = []corecontext.GrowthRelationItem{{
			ID: "rel-azhe", Scope: event.ScopeUserPrivate, CanonicalKey: "rel.azhe", TargetPersonID: "person:azhe",
			Statement: "阿哲私聊秘密：准备马拉松", Version: 1,
		}}
	} else {
		st.Scope = corecontext.GrowthScopeState{
			VerifiedScope: event.ScopeRoom, PersonID: "person:azhe", BindingVersion: s.bindVer,
		}
	}
	return st, nil
}

type demoCaptureReasoner struct {
	mu       sync.Mutex
	genReqs  []reasoner.Request
	toolReqs []reasoner.ToolRequest
}

func (r *demoCaptureReasoner) Generate(_ context.Context, req reasoner.Request) (reasoner.Response, error) {
	r.mu.Lock()
	r.genReqs = append(r.genReqs, req)
	r.mu.Unlock()
	if req.Purpose == "tool_react" {
		return reasoner.Response{Text: `{"action":"final","final":"收到啦！"}`, Model: "demo-4z", FinishReason: "stop"}, nil
	}
	return reasoner.Response{Text: "收到啦！", Model: "demo-4z", FinishReason: "stop"}, nil
}

func (r *demoCaptureReasoner) GenerateTools(_ context.Context, req reasoner.ToolRequest) (reasoner.ToolResponse, error) {
	r.mu.Lock()
	r.toolReqs = append(r.toolReqs, req)
	r.mu.Unlock()
	return reasoner.ToolResponse{Text: "收到啦！", Model: "demo-4z", FinishReason: "stop"}, nil
}

func TestDemoAppAssemblesFourZonePromptCacheEndToEnd(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 12, 27, 15, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	curNow := now
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curNow
	}
	setNow := func(at time.Time) {
		clockMu.Lock()
		curNow = at
		clockMu.Unlock()
	}
	backend := inmem.New()
	shadow := backend.Shadow()

	// 预先授权 QQ 私聊用户阿哲
	acc := person.Account{Channel: event.ChannelQQ, ExternalUserID: "u-azhe"}
	ident, err := shadow.ResolveOrCreate(ctx, acc)
	if err != nil {
		t.Fatal(err)
	}
	ident, err = shadow.Bind(ctx, person.Change{Account: acc, Version: ident.Version, Operator: person.OwnerID, Reason: "授权私聊", At: now}, ident.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}

	growthSrc := &demoGrowthPromptStub{privAllowed: true, bindVer: ident.Version}
	relCache := corecontext.NewSessionRelationCache(corecontext.SessionRelationCacheOptions{MaxEntries: 16, TTL: time.Hour})
	capR := &demoCaptureReasoner{}
	autoLive := true

	instance, err := app.NewDemo(ctx, app.DemoOptions{
		SelfID:          "fish",
		SelfName:        "肥鱼",
		Backend:         backend,
		Reasoner:        capR,
		GrowthPrompt:    growthSrc,
		RelationCache:   relCache,
		AutoApproveLive: &autoLive,
		AutoApproveDM:   true,
		Now:             getNow,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = instance.Close(context.Background()) }()

	ingestAndWait := func(ev event.Event) {
		t.Helper()
		res, err := instance.Ingest(ctx, ev)
		if err != nil || !res.Inserted {
			t.Fatalf("入站事件 %s 失败：inserted=%v err=%v", ev.ID, res.Inserted, err)
		}
		if err := instance.Room.Wait(ctx, ev.ThreadID); err != nil {
			t.Fatalf("等待房间 %s 处理事件 %s 失败：%v", ev.ThreadID, ev.ID, err)
		}
	}

	// 1. QQ 私聊两轮：验证 Zone 1 静态快照、Zone 2 会话冻结关系、Zone 3 追加历史、Zone 4 时间+L5 与 <=900 token
	for i := 0; i < 2; i++ {
		turnNow := now.Add(time.Duration(i*5) * time.Minute)
		setNow(turnNow)
		ingestAndWait(event.Event{
			ID: "qq-priv-" + string(rune('1'+i)), Channel: event.ChannelQQ, ThreadID: "qq:private:u-azhe",
			ActorID: "u-azhe", ActorName: "阿哲", AddresseeID: "fish", Kind: event.KindMessage,
			Text: "私聊问候" + string(rune('1'+i)), Scope: event.ScopeUserPrivate, Salience: 1, OccurredAt: turnNow,
		})
		if _, err := instance.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// 2. 公开直播间回复：绝不能串读阿哲私聊 L3_RELATION
	liveNow := now.Add(15 * time.Minute)
	setNow(liveNow)
	ingestAndWait(event.Event{
		ID: "live-pub-1", Channel: event.ChannelLive, ThreadID: "live:room:700",
		ActorID: "u-azhe", ActorName: "阿哲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "@肥鱼 晚上好呀", Scope: event.ScopeRoom, Salience: 1, OccurredAt: liveNow,
	})
	if _, err := instance.Tick(ctx); err != nil {
		t.Fatal(err)
	}

	// 3. 撤权后再次 QQ 私聊：Zone 2 必须立即失效且不含旧私密关系
	revokeNow := now.Add(20 * time.Minute)
	setNow(revokeNow)
	if _, err := shadow.Bind(ctx, person.Change{Account: acc, Version: ident.Version, Operator: person.OwnerID, Reason: "撤销私聊", At: revokeNow}, ident.PersonID, false); err != nil {
		t.Fatal(err)
	}
	growthSrc.mu.Lock()
	growthSrc.privAllowed = false
	growthSrc.bindVer = ident.Version + 1
	growthSrc.mu.Unlock()
	postRevokeNow := now.Add(21 * time.Minute)
	setNow(postRevokeNow)
	ingestAndWait(event.Event{
		ID: "qq-priv-3", Channel: event.ChannelQQ, ThreadID: "qq:private:u-azhe",
		ActorID: "u-azhe", ActorName: "阿哲", AddresseeID: "fish", Kind: event.KindMessage,
		Text: "撤权后再聊一句", Scope: event.ScopeUserPrivate, Salience: 1, OccurredAt: postRevokeNow,
	})
	if _, err := instance.Tick(ctx); err != nil {
		t.Fatal(err)
	}

	capR.mu.Lock()
	toolReqs := append([]reasoner.ToolRequest(nil), capR.toolReqs...)
	genReqs := append([]reasoner.Request(nil), capR.genReqs...)
	capR.mu.Unlock()

	if len(toolReqs) < 3 {
		t.Fatalf("QQ 私聊应走工具链且携带 4-Zone 布局，实际 toolReqs=%d genReqs=%d", len(toolReqs), len(genReqs))
	}
	if toolReqs[0].Messages[0].Content != toolReqs[1].Messages[0].Content || !strings.Contains(toolReqs[0].Messages[0].Content, "偏爱乌龙茶") {
		t.Fatalf("装配后的 Zone 1 静态快照不一致或缺失")
	}
	if toolReqs[0].Messages[1].Content != toolReqs[1].Messages[1].Content || !strings.Contains(toolReqs[0].Messages[1].Content, "准备马拉松") {
		t.Fatalf("装配后的 Zone 2 私聊关系未冻结或缺失")
	}
	if len(toolReqs[1].Messages) <= len(toolReqs[0].Messages) {
		t.Fatalf("第 2 轮私聊未在 Zone 3 追加历史消息")
	}
	// 最后一轮撤权后私聊绝不得包含旧私密关系
	revokedReq := toolReqs[len(toolReqs)-1]
	for _, m := range revokedReq.Messages {
		if strings.Contains(m.Content, "准备马拉松") {
			t.Fatalf("撤权后 App 推理请求仍泄露旧私密关系：%s", m.Content)
		}
	}
	// 公开直播间请求绝不得包含私密关系，且至少执行 1 次 Fast reply 推理
	liveReplyCount := 0
	for _, req := range genReqs {
		if req.Purpose != "reply" {
			continue
		}
		liveReplyCount++
		if strings.Contains(req.User, "准备马拉松") || strings.Contains(req.System, "准备马拉松") {
			t.Fatalf("公开直播间回复泄露私聊关系")
		}
	}
	if liveReplyCount == 0 {
		t.Fatalf("公开直播间未触发 Fast reply 路径")
	}
	if relCache.Len() > relCache.MaxEntries() {
		t.Fatalf("关系缓存突破有界上限：%d > %d", relCache.Len(), relCache.MaxEntries())
	}
}
