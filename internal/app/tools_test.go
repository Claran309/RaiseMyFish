package app

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type failingEmbedder struct{}

func (failingEmbedder) Model() string { return "failing-embed" }

func (failingEmbedder) Embed(context.Context, []string) ([][]float32, error) {
	return nil, errors.New("embedding service down")
}

func TestRetrievalToolsRegistrationAndSchema(t *testing.T) {
	backend := inmem.New()
	shadow := backend.Shadow()
	loop, err := buildToolLoop(toolDeps{
		Model: llm.NewFake(llm.RuleReplier(nil, "ok")),
		Stores: Stores{
			Events:      backend.EventLog,
			Experiences: shadow,
		},
		Now: func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) },
	})
	if err != nil {
		t.Fatalf("buildToolLoop 失败: %v", err)
	}

	if loop.HasTool("history_search") {
		t.Fatal("旧玩具 history_search 必须已彻底移除")
	}
	if !loop.HasTool("search_commitments") {
		t.Fatal("M2 必须注册有仓储支持的 search_commitments")
	}
	for _, name := range []string{"recall_experiences", "get_person_context", "get_recent_timeline"} {
		if !loop.HasTool(name) {
			t.Fatalf("缺少必需的 PG17 检索工具: %s", name)
		}
	}

	schemaText := loop.SchemaText()
	for _, must := range []string{
		"search_commitments",
		"recall_experiences", `"required":["query"]`,
		"get_person_context", `"name_or_handle"`,
		"get_recent_timeline", `"thread_id"`,
	} {
		if !strings.Contains(schemaText, must) {
			t.Fatalf("工具 Schema 缺少关键定义 %q:\n%s", must, schemaText)
		}
	}

	// 验证每个 schema 都是合法 JSON
	for _, raw := range []json.RawMessage{recallExperiencesSchema, getPersonContextSchema, getRecentTimelineSchema} {
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err != nil {
			t.Fatalf("工具 JSON Schema 非法: %v (%s)", err, string(raw))
		}
	}
}

func TestRetrievalToolsFormatPrivacyAndGracefulDegradation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC) // UTC+8 为 12-20 18:00
	backend := inmem.New()
	shadow := backend.Shadow()

	// 写入公开房间经历与私聊经历
	pubAcc := person.Account{Channel: event.ChannelLive, ExternalUserID: "u_public"}
	dmAcc := person.Account{Channel: event.ChannelDM, ExternalUserID: "u_secret"}

	pubIdent, err := shadow.ResolveOrCreate(ctx, pubAcc)
	if err != nil {
		t.Fatal(err)
	}
	dmIdent, err := shadow.ResolveOrCreate(ctx, dmAcc)
	if err != nil {
		t.Fatal(err)
	}
	// 授权 dmAcc 允许私聊并写入敏感关系摘要
	dmIdent, err = shadow.Bind(ctx, person.Change{
		Account: dmAcc, Version: dmIdent.Version, Operator: person.OwnerID, Reason: "allow_dm", At: now,
	}, dmIdent.PersonID, true)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := shadow.Relationship(ctx, dmIdent.PersonID)
	if err != nil {
		t.Fatal(err)
	}
	rel.TrustBoundary = "绝密私聊边界"
	rel.InteractionStyle = "私聊撒娇风格"
	rel.SharedTopics = []string{"私聊秘密计划"}
	rel.LastSeenByChannel = map[event.Channel]time.Time{
		event.ChannelDM:   now,
		event.ChannelLive: now,
	}
	if err := shadow.SaveRelationship(ctx, rel); err != nil {
		t.Fatal(err)
	}

	if _, err := shadow.IngestExperience(ctx, cognition.ExperienceIngestInput{
		ID: "exp-pub-1", SourceEventID: "ev-pub-1", SourceSeq: 1,
		OccurredAt:   now.Add(-1 * time.Hour), // UTC 09:00 -> UTC+8 17:00
		Original:     pubAcc,
		Access:       person.Access{Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:room-a"},
		IngestSource: cognition.IngestInboundEvent,
		Body:         "今天直播间里看到一只猫",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := shadow.IngestExperience(ctx, cognition.ExperienceIngestInput{
		ID: "exp-dm-1", SourceEventID: "ev-dm-1", SourceSeq: 2,
		OccurredAt:   now.Add(-30 * time.Minute), // UTC 09:30 -> UTC+8 17:30
		Original:     dmAcc,
		Access:       person.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: dmIdent.PersonID},
		IngestSource: cognition.IngestInboundEvent,
		Body:         "私聊机密：我的猫叫绝密团子",
	}); err != nil {
		t.Fatal(err)
	}

	// 构造带 failingEmbedder 的工具循环，验证 Embedder 失败时优雅降级为纯文本检索
	callStep := 0
	model := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			callStep++
			switch callStep {
			case 1:
				return reasoner.Response{Text: `{"action":"recall_experiences","args":"{\"query\":\"猫\",\"limit\":5}"}`}, nil
			case 2:
				return reasoner.Response{Text: `{"action":"get_recent_timeline","args":"{\"hours\":24,\"limit\":8}"}`}, nil
			default:
				return reasoner.Response{Text: `{"action":"final","final":"查到了直播间里的猫。"}`}, nil
			}
		}
		return reasoner.Response{Text: "fallback"}, nil
	})
	loop, err := buildToolLoop(toolDeps{
		Model:    model,
		Stores:   Stores{Experiences: shadow},
		Embedder: failingEmbedder{},
		Now:      func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	publicScope := toolruntime.Scope{
		ThreadID: "live:room-a",
		ActorID:  "u_public",
		ContextRequest: corecontext.Request{
			ThreadID: "live:room-a",
			Now:      now,
			Audience: event.Audience{
				Channel:  event.ChannelLive,
				ThreadID: "live:room-a",
				ActorID:  "u_public",
				Private:  false,
			},
		},
	}

	res := loop.Run(ctx, toolruntime.Request{
		System: "s", Context: "c", Question: "刚才聊了什么猫？",
		Scope: publicScope,
	})
	if res.Text != "查到了直播间里的猫。" || len(res.Evidence) != 2 {
		t.Fatalf("公开房间工具检索失败: %+v", res)
	}
	for _, ev := range res.Evidence {
		if strings.Contains(ev.Summary, "绝密团子") {
			t.Fatalf("公开房间严禁泄露私聊经历: %s", ev.Summary)
		}
		if !strings.Contains(ev.Summary, "[12-20 17:00 | live | u_public/"+pubIdent.PersonID+"]") {
			t.Fatalf("输出缺少规范 [MM-DD HH:MM | 渠道 | 说话人/身份] 格式: %s", ev.Summary)
		}
	}

	// 验证公开房间调用 get_person_context 查纯私聊人物不泄露，连续两次无命中触发熔断
	missStep := 0
	missModel := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			missStep++
			if missStep == 1 {
				return reasoner.Response{Text: `{"action":"get_person_context","args":"{\"name_or_handle\":\"u_secret\"}"}`}, nil
			}
			return reasoner.Response{Text: `{"action":"recall_experiences","args":"{\"query\":\"绝对不存在的词\"}"}`}, nil
		}
		return reasoner.Response{Text: "没查到相关记录。"}, nil
	})
	missLoop, err := buildToolLoop(toolDeps{
		Model:  missModel,
		Stores: Stores{Experiences: shadow},
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	missRes := missLoop.Run(ctx, toolruntime.Request{
		System: "s", Context: "c", Question: "查查 u_secret",
		Scope: publicScope,
	})
	if !missRes.Degraded || missRes.Reason != "no_progress_empty" || missRes.Text != "没查到相关记录。" {
		t.Fatalf("公开房间查纯私聊主体应返回空并在连续 2 次无命中后触发熔断: %+v", missRes)
	}
	for _, ev := range missRes.Evidence {
		if strings.Contains(ev.Summary, "绝密") || strings.Contains(ev.Summary, "私聊") {
			t.Fatalf("公开房间 get_person_context 不得泄露私聊关系或经历: %s", ev.Summary)
		}
	}

	// 验证授权私聊本人调用 get_person_context 可见本人私聊关系与经历
	dmStep := 0
	dmModel := llm.NewFake(func(req reasoner.Request) (reasoner.Response, error) {
		if req.Purpose == "tool_react" {
			dmStep++
			if dmStep == 1 {
				return reasoner.Response{Text: `{"action":"get_person_context","args":"{}"}`}, nil
			}
			return reasoner.Response{Text: `{"action":"final","final":"记得你家绝密团子。"}`}, nil
		}
		return reasoner.Response{Text: "fallback"}, nil
	})
	dmLoop, err := buildToolLoop(toolDeps{
		Model:  dmModel,
		Stores: Stores{Experiences: shadow},
		Now:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	dmScope := toolruntime.Scope{
		ThreadID: "dm:u_secret",
		ActorID:  "u_secret",
		ContextRequest: corecontext.Request{
			ThreadID: "dm:u_secret",
			Now:      now,
			Audience: event.Audience{
				Channel:  event.ChannelDM,
				ThreadID: "dm:u_secret",
				ActorID:  "u_secret",
				Private:  true,
			},
		},
	}
	dmRes := dmLoop.Run(ctx, toolruntime.Request{
		System: "s", Context: "c", Question: "你还记得我吗？",
		Scope: dmScope,
	})
	if len(dmRes.Evidence) != 1 || !strings.Contains(dmRes.Evidence[0].Summary, "绝密团子") ||
		!strings.Contains(dmRes.Evidence[0].Summary, "私聊撒娇风格") ||
		!strings.Contains(dmRes.Evidence[0].Summary, "[12-20 17:30 | dm | u_secret/"+dmIdent.PersonID+"]") {
		t.Fatalf("授权私聊本人应可见私聊关系与经历: %+v", dmRes.Evidence)
	}
}

func TestScopeToPersonAudienceBlocksPublicPrivilegeEscalation(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	backend := inmem.New()
	shadow := backend.Shadow()

	// 为 live、comment、qq 三个账号都绑定 AllowPrivateChannel=true，并写入私域机密经历
	accounts := []person.Account{
		{Channel: event.ChannelLive, ExternalUserID: "u_esc_live"},
		{Channel: event.ChannelComment, ExternalUserID: "u_esc_comment"},
		{Channel: event.ChannelQQ, ExternalUserID: "u_esc_qq"},
	}
	var seq int64 = 1
	for _, acc := range accounts {
		ident, err := shadow.ResolveOrCreate(ctx, acc)
		if err != nil {
			t.Fatal(err)
		}
		ident, err = shadow.Bind(ctx, person.Change{
			Account: acc, Version: ident.Version, Operator: person.OwnerID, Reason: "allow_priv", At: now,
		}, ident.PersonID, true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := shadow.IngestExperience(ctx, cognition.ExperienceIngestInput{
			ID: "exp-priv-" + acc.ExternalUserID, SourceEventID: "ev-priv-" + acc.ExternalUserID, SourceSeq: seq,
			OccurredAt: now.Add(-10 * time.Minute), Original: acc,
			Access:       person.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: ident.PersonID},
			IngestSource: cognition.IngestInboundEvent, Body: "绝密提权测试内容",
		}); err != nil {
			t.Fatal(err)
		}
		seq++
	}

	// 即使误传 Private=true，live / comment / QQ 群聊（Scene.Kind=KindQQ 或 threadID 含 :group:）也必须强制非私聊
	blockedCases := []struct {
		name  string
		scope toolruntime.Scope
	}{
		{
			name: "live_with_private_true",
			scope: toolruntime.Scope{
				ThreadID: "live:room-1", ActorID: "u_esc_live",
				ContextRequest: corecontext.Request{
					ThreadID: "live:room-1", Now: now,
					Scene:    scene.Scene{Kind: scene.KindRoom, Channel: event.ChannelLive},
					Audience: event.Audience{Channel: event.ChannelLive, ThreadID: "live:room-1", ActorID: "u_esc_live", Private: true},
				},
			},
		},
		{
			name: "comment_with_private_true",
			scope: toolruntime.Scope{
				ThreadID: "comment:bv1", ActorID: "u_esc_comment",
				ContextRequest: corecontext.Request{
					ThreadID: "comment:bv1", Now: now,
					Scene:    scene.Scene{Kind: scene.KindThread, Channel: event.ChannelComment},
					Audience: event.Audience{Channel: event.ChannelComment, ThreadID: "comment:bv1", ActorID: "u_esc_comment", Private: true},
				},
			},
		},
		{
			name: "qq_group_by_scene_kind",
			scope: toolruntime.Scope{
				ThreadID: "qq:1001", ActorID: "u_esc_qq",
				ContextRequest: corecontext.Request{
					ThreadID: "qq:1001", Now: now,
					Scene:    scene.Scene{Kind: scene.KindQQ, Channel: event.ChannelQQ},
					Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:1001", ActorID: "u_esc_qq", Private: true},
				},
			},
		},
		{
			name: "qq_group_by_thread_id",
			scope: toolruntime.Scope{
				ThreadID: "qq:group:2002", ActorID: "u_esc_qq",
				ContextRequest: corecontext.Request{
					ThreadID: "qq:group:2002", Now: now,
					Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:group:2002", ActorID: "u_esc_qq", Private: true},
				},
			},
		},
	}

	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			aud, err := scopeToPersonAudience(ctx, shadow, tc.scope)
			if err != nil {
				t.Fatalf("scopeToPersonAudience 报错: %v", err)
			}
			if aud.IsPrivate || aud.AllowPrivateChannel {
				t.Fatalf("非私聊通道误传 Private=true 不得提权: %+v", aud)
			}
			hits, err := shadow.RecallExperiences(ctx, aud, cognition.RecallQuery{Query: "绝密提权", Now: now})
			if err != nil {
				t.Fatalf("RecallExperiences 报错: %v", err)
			}
			if len(hits) != 0 {
				t.Fatalf("非私聊通道严禁泄露私域经历: %+v", hits)
			}
		})
	}

	// 真正的 QQ 私聊（Scene.Kind=KindDM 且非 :group: 线程）允许合法读取本人私域
	qqPrivateScope := toolruntime.Scope{
		ThreadID: "qq:dm:u_esc_qq", ActorID: "u_esc_qq",
		ContextRequest: corecontext.Request{
			ThreadID: "qq:dm:u_esc_qq", Now: now,
			Scene:    scene.Scene{Kind: scene.KindDM, Channel: event.ChannelQQ},
			Audience: event.Audience{Channel: event.ChannelQQ, ThreadID: "qq:dm:u_esc_qq", ActorID: "u_esc_qq", Private: true},
		},
	}
	qqAud, err := scopeToPersonAudience(ctx, shadow, qqPrivateScope)
	if err != nil {
		t.Fatal(err)
	}
	if !qqAud.IsPrivate || !qqAud.AllowPrivateChannel {
		t.Fatalf("合法 QQ 私聊受众应正常放行: %+v", qqAud)
	}
	qqHits, err := shadow.RecallExperiences(ctx, qqAud, cognition.RecallQuery{Query: "绝密提权", Now: now})
	if err != nil || len(qqHits) != 1 {
		t.Fatalf("合法 QQ 私聊应可见本人私域经历: hits=%+v err=%v", qqHits, err)
	}
}
