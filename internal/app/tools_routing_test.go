package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type fullRecallFixture struct{ stubExperienceRetriever }

func (fullRecallFixture) RecallExperiences(_ context.Context, _ person.Audience, q cognition.RecallQuery) ([]cognition.RecalledExperience, error) {
	rows := make([]cognition.RecalledExperience, q.NormalizedLimit())
	for i := range rows {
		rows[i].Experience = cognition.ExperienceEvent{ID: "exp", Body: "茶"}
	}
	return rows, nil
}

func (fullRecallFixture) RecallCoreMemory(context.Context, person.Audience, cognition.RecallQuery) ([]memory.CoreMemoryIndex, error) {
	return []memory.CoreMemoryIndex{{ID: "core", CoreMemoryInput: memory.CoreMemoryInput{Summary: "茉莉茶"}}}, nil
}

func TestRecallReservesCoreSlot(t *testing.T) {
	for _, tool := range buildTools(toolDeps{Stores: Stores{Experiences: fullRecallFixture{}}, Now: time.Now}) {
		if tool.Name != "recall_experiences" {
			continue
		}
		for limit, source := range map[int]string{1: "core", 2: "exp"} {
			out, err := tool.Run(t.Context(), fmt.Sprintf(`{"query":"茶","limit":%d}`, limit), toolruntime.Scope{})
			if err != nil || out.SourceID != source || strings.Count(out.Summary, "\n") != limit-1 || !strings.Contains(out.Summary, "核心记忆：茉莉茶") {
				t.Errorf("limit=%d 返回 %+v, %v", limit, out, err)
			}
		}
		return
	}
	t.Fatal("召回工具未注册")
}

type stubExperienceRetriever struct{}

func (stubExperienceRetriever) RecallExperiences(context.Context, person.Audience, cognition.RecallQuery) ([]cognition.RecalledExperience, error) {
	return nil, nil
}
func (stubExperienceRetriever) PersonContext(context.Context, person.Audience, cognition.PersonContextQuery) (cognition.PersonContextResult, error) {
	return cognition.PersonContextResult{}, nil
}
func (stubExperienceRetriever) RecentTimeline(context.Context, person.Audience, cognition.TimelineQuery) ([]cognition.ExperienceEvent, error) {
	return nil, nil
}

func TestBuildTieredToolLoopsStaticPrefixByteIdentity(t *testing.T) {
	backend := inmem.New()
	fastModel := llm.NewFake(llm.RuleReplier(nil, "fast"))
	strongModel := llm.NewFake(llm.RuleReplier(nil, "strong"))

	fastLoop, strongLoop, err := buildTieredToolLoops(toolDeps{
		Model: fastModel,
		Stores: Stores{
			Self:        backend.Self,
			Memory:      backend.Memory,
			Viewer:      backend.Viewer,
			Perception:  backend.Perception,
			Experiences: stubExperienceRetriever{},
		},
		SelfID:        "fish",
		Now:           time.Now,
		DefaultModel:  "fast-chat",
		ProviderScope: "llm:fast",
	}, strongModel, "strong-chat", "llm:strong")
	if err != nil {
		t.Fatalf("buildTieredToolLoops 失败：%v", err)
	}
	if fastLoop == nil || strongLoop == nil {
		t.Fatal("fastLoop 与 strongLoop 均不应为 nil")
	}

	qq, err := buildQQFastLoop(toolDeps{Model: fastModel, Stores: Stores{Experiences: backend.Shadow()}, Now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"recall_experiences", "get_person_context", "get_recent_timeline", "search_commitments"} {
		if !qq.HasTool(name) {
			t.Fatalf("QQ Fast 缺少 %s", name)
		}
	}
	// Fast 档仅包含精简固定工具目录
	if !fastLoop.HasTool("live_status") || !fastLoop.HasTool("get_recent_timeline") {
		t.Fatal("Fast 档应包含 live_status 与 get_recent_timeline")
	}
	if fastLoop.HasTool("recall_experiences") || fastLoop.HasTool("get_person_context") || fastLoop.HasTool("memory_search") {
		t.Fatal("Fast 档不应包含 Strong 档重型检索工具")
	}

	// Strong 档包含完整只读检索目录（3 个 PG17 工具 + 状态工具）
	for _, name := range []string{"recall_experiences", "get_person_context", "get_recent_timeline", "live_status", "presence_history"} {
		if !strongLoop.HasTool(name) {
			t.Fatalf("Strong 档缺少工具：%s", name)
		}
	}

	// 跨轮多次序列化校验静态前缀字节级完全一致
	fastSchema1 := fastLoop.SchemaText()
	fastSchema2 := fastLoop.SchemaText()
	if fastSchema1 != fastSchema2 {
		t.Fatal("Fast SchemaText 跨轮不一致")
	}
	strongSchema1 := strongLoop.SchemaText()
	strongSchema2 := strongLoop.SchemaText()
	if strongSchema1 != strongSchema2 {
		t.Fatal("Strong SchemaText 跨轮不一致")
	}
	fastDefs1, _ := json.Marshal(fastLoop.ToolDefinitions())
	fastDefs2, _ := json.Marshal(fastLoop.ToolDefinitions())
	if !bytes.Equal(fastDefs1, fastDefs2) {
		t.Fatal("Fast ToolDefinitions 跨轮字节不一致")
	}
	strongDefs1, _ := json.Marshal(strongLoop.ToolDefinitions())
	strongDefs2, _ := json.Marshal(strongLoop.ToolDefinitions())
	if !bytes.Equal(strongDefs1, strongDefs2) {
		t.Fatal("Strong ToolDefinitions 跨轮字节不一致")
	}
	if bytes.Equal(fastDefs1, strongDefs1) {
		t.Fatal("Fast 与 Strong 工具定义不应相同")
	}
}
