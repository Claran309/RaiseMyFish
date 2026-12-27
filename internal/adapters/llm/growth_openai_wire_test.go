package llm

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
)

func TestGrowthClientPhase1ToPhase2RealWireEpisodeMappingAndAntiFabrication(t *testing.T) {
	fakeKey := "sk-" + "syntheticWireMapKey12345678"
	var seenReq []struct {
		System string
		User   string
	}
	step := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("解码请求失败: %v", err)
		}
		if len(body.Messages) == 2 {
			seenReq = append(seenReq, struct{ System, User string }{
				System: body.Messages[0].Content,
				User:   body.Messages[1].Content,
			})
		}
		step++
		w.Header().Set("Content-Type", "application/json")
		switch step {
		case 1:
			// Phase 1 返回暗号上下句/应答方向 + 约定 + 专名原文配对，带真实 episode_id
			_, _ = w.Write([]byte(`{"id":"w1","model":"m","choices":[{"message":{"role":"assistant","content":"{\"status\":\"extracted\",\"summary\":\"暗号与约定\",\"candidates\":[{\"layer\":\"L4_HABIT\",\"canonical_key\":\"codeword.starlight\",\"statement\":\"对方说「星海起浪」时我回「小鱼归港」\",\"evidence_episode_ids\":[\"ep-101\"]},{\"layer\":\"L3_RELATION\",\"canonical_key\":\"rel.ami.plan\",\"target_person_id\":\"person:ami\",\"statement\":\"与阿米约定周日去「青屿茶室」\",\"evidence_episode_ids\":[\"ep-102\"]}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":180,"completion_tokens":75}}`))
		case 2:
			// Phase 1 尝试编造不在输入中的 episode_id -> 必须被拒绝且上报 token
			_, _ = w.Write([]byte(`{"id":"w2","model":"m","choices":[{"message":{"role":"assistant","content":"{\"status\":\"extracted\",\"summary\":\"编造ID\",\"candidates\":[{\"layer\":\"L2_PREF\",\"canonical_key\":\"pref.fake\",\"statement\":\"瞎编\",\"evidence_episode_ids\":[\"ep-fake-999\"]}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":140,"completion_tokens":35}}`))
		case 3:
			// Phase 2 基于 P1 提取结果与 source_experience_ids 输出精确映射提案
			_, _ = w.Write([]byte(`{"id":"w3","model":"m","choices":[{"message":{"role":"assistant","content":"{\"done\":true,\"proposals\":[{\"layer\":\"L4_HABIT\",\"canonical_key\":\"codeword.starlight\",\"statement\":\"对方说「星海起浪」时我回「小鱼归港」\",\"evidence_episode_ids\":[\"ep-101\"],\"delta_confidence\":0.1}]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":260,"completion_tokens":60}}`))
		}
	}))
	defer srv.Close()

	client, err := NewGrowthClient(GrowthClientOptions{
		BaseURL: srv.URL + "/v1",
		APIKey:  fakeKey,
		Model:   "m",
		Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Phase 1 真实提取：传入 SourceExperienceIDs，验证 wire 注入 allowed_episode_ids、保留暗号/约定/专名原文与合法 episode_id 映射
	p1Res, err := client.Extract(context.Background(), c.GrowthExtractRequest{
		JobID:               "job-wire-ok",
		Scope:               event.ScopeRoom,
		ConsolidationScope:  c.ConsolidationScopeGlobal,
		SourceExperienceIDs: []string{"ep-101", "ep-102"},
		WrappedInput:        "以后我说「星海起浪」你就回「小鱼归港」\n周日咱们去「青屿茶室」喝茶",
		MaxInputTokens:      4000,
		MaxOutputTokens:     512,
	})
	if err != nil {
		t.Fatalf("Phase 1 合法提取失败: %v", err)
	}
	if len(p1Res.Candidates) != 2 || len(p1Res.Candidates[0].EvidenceEpisodeIDs) != 1 || p1Res.Candidates[0].EvidenceEpisodeIDs[0] != "ep-101" {
		t.Fatalf("Phase 1 候选或 episode_id 保留异常: %+v", p1Res)
	}
	if !strings.Contains(seenReq[0].System, "暗号") || !strings.Contains(seenReq[0].System, "玩笑") {
		t.Fatalf("Phase 1 system prompt 未包含精修规则: %s", seenReq[0].System)
	}
	if !strings.Contains(seenReq[0].User, `allowed_episode_ids: ["ep-101","ep-102"]`) {
		t.Fatalf("Phase 1 wire 输入未注入 allowed_episode_ids: %s", seenReq[0].User)
	}

	// 2. Phase 1 编造不在输入中的 episode_id -> 必须拒绝且保留准确 token 记账
	p1Fake, err := client.Extract(context.Background(), c.GrowthExtractRequest{
		JobID:               "job-wire-fake",
		Scope:               event.ScopeRoom,
		ConsolidationScope:  c.ConsolidationScopeGlobal,
		SourceExperienceIDs: []string{"ep-101"},
		WrappedInput:        "普通聊天",
		MaxInputTokens:      4000,
		MaxOutputTokens:     512,
	})
	if !errors.Is(err, c.ErrGrowthInvalidPayload) || p1Fake.InputTokens != 140 || p1Fake.OutputTokens != 35 {
		t.Fatalf("Phase 1 编造 episode_id 应拒绝并保留 token 记账: res=%+v err=%v", p1Fake, err)
	}

	// 3. Phase 2 消费 P1 产物并验证真实 wire 映射与保留原文配对
	extBytes, err := json.Marshal(p1Res)
	if err != nil {
		t.Fatal(err)
	}
	p2Res, err := client.ConsolidateStep(context.Background(), c.GrowthConsolidateStepRequest{
		OwnerPersonID:      c.ConsolidationGlobalOwner,
		ConsolidationScope: c.ConsolidationScopeGlobal,
		Step:               1,
		MaxSteps:           3,
		MaxInputTokens:     40000,
		MaxOutputTokens:    8000,
		Jobs: []c.GrowthExtractionJob{{
			ID:                  "job-wire-ok",
			Scope:               event.ScopeRoom,
			ConsolidationScope:  c.ConsolidationScopeGlobal,
			Status:              c.GrowthJobExtracted,
			SourceExperienceIDs: []string{"ep-101", "ep-102"},
			ExtractedJSON:       extBytes,
		}},
	})
	if err != nil || !p2Res.Done || len(p2Res.Proposals) != 1 {
		t.Fatalf("Phase 2 wire 映射巩固失败: res=%+v err=%v", p2Res, err)
	}
	if !strings.Contains(seenReq[2].System, "暗号") || !strings.Contains(seenReq[2].System, "玩笑") {
		t.Fatalf("Phase 2 system prompt 未包含精修规则: %s", seenReq[2].System)
	}
	if !strings.Contains(seenReq[2].User, `"allowed_evidence_episode_ids":["ep-101","ep-102"]`) ||
		!strings.Contains(seenReq[2].User, `"evidence_episode_ids":["ep-101"]`) {
		t.Fatalf("Phase 2 wire 载荷缺少 episode_id 精确对应: %s", seenReq[2].User)
	}
}
