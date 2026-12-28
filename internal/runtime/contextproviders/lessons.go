package contextproviders

import (
	"context"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/llmmeta"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type channelRulesProvider struct{ dep Deps }

func (channelRulesProvider) Section() corecontext.Section { return corecontext.SectionChannelRules }

// Provide 输出 Tier 1 渠道格式契约与房间固定规则（包含人格包渠道口径与渠道预算裁剪），与 Tier 0 严格解耦。
func (p channelRulesProvider) Provide(_ context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	parts := []string{"跨线程可见边界：仅能引用当前对话和已提供的授权资料，不能自行查看其他群或私信；不得向其他线程转述私密内容。"}
	if req.Scene.Channel == event.ChannelQQ || req.Audience.Channel == event.ChannelQQ {
		parts = append(parts, "QQ 通道当前仅支持文本、不支持查看图片。")
	} else {
		parts = append(parts, "输入能力：文本；图片和画面仅限本轮明确提供的识别结果。")
	}
	isPrivateScene := req.Scene.Channel == event.ChannelDM ||
		(req.Scene.Channel == event.ChannelQQ && req.Scene.PeerID != "" && req.Scene.Kind == scene.KindDM)
	if channelCtx, err := p.dep.Persona.ContextFor(string(req.Scene.Channel), isPrivateScene); err == nil {
		if trimmed := strings.TrimSpace(channelCtx); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if custom := strings.TrimSpace(req.ChannelRules); custom != "" {
		parts = append(parts, custom)
	} else if def := strings.TrimSpace(p.dep.ChannelRules); def != "" {
		parts = append(parts, def)
	}
	text := strings.Join(parts, "\n\n")
	limit := 2000
	if req.Scene.Channel == event.ChannelLive {
		limit = 1000
	}
	text, truncated := truncateToTokenBudget(text, limit)
	return corecontext.SectionData{
		Section:   corecontext.SectionChannelRules,
		Text:      text,
		Truncated: truncated,
	}, nil
}

type lessonProvider struct{ dep Deps }

func (lessonProvider) Section() corecontext.Section { return corecontext.SectionProceduralLessons }

// Provide 仅经由受控 LessonRetriever 检索当前受众可见经验并注入 Tier 2 动态尾部；
// 若已配置 Embedder，则先计算查询向量以执行精确余弦召回，向量失败或维度不符时优雅降级为纯文本检索。
func (p lessonProvider) Provide(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	d := corecontext.SectionData{Section: corecontext.SectionProceduralLessons}
	if p.dep.Lessons == nil {
		return d, nil
	}
	aud, err := p.resolveAudience(ctx, req)
	if err != nil {
		return d, err
	}
	queryText, _ := triggerOrLatestText(req, p.dep.SelfID)
	queryText = strings.TrimSpace(queryText)

	var queryVector []float32
	if p.dep.Embedder != nil && queryText != "" {
		embedCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		embedCtx = llmmeta.WithCall(embedCtx, llmmeta.Call{
			Purpose:       llmmeta.PurposeEmbedQuery,
			CorrelationID: llmmeta.SafeCorrelationID(req.SnapshotID),
		})
		vectors, embedErr := p.dep.Embedder.Embed(embedCtx, []string{queryText})
		cancel()
		if embedErr == nil && len(vectors) == 1 && len(vectors[0]) == 1024 {
			if norm, normErr := c.NormalizeLessonEmbedding(vectors[0]); normErr == nil {
				queryVector = norm
			}
		}
	}

	res, err := p.dep.Lessons.RetrieveLessons(ctx, aud, c.LessonQuery{
		QueryText: queryText,
		Embedding: queryVector,
		Limit:     corecontext.MaxPromptLessons,
		Now:       req.Now,
	})
	if err != nil {
		return d, err
	}
	if len(res.Lessons) == 0 {
		return d, nil
	}
	views := make([]corecontext.ProceduralLessonView, 0, len(res.Lessons))
	for _, hit := range res.Lessons {
		views = append(views, corecontext.ProceduralLessonView{
			ID:               hit.Lesson.ID,
			RuleKey:          hit.Lesson.RuleKey,
			TrustTier:        string(hit.Lesson.TrustTier),
			Title:            hit.Lesson.Title,
			AppliesWhen:      hit.Lesson.AppliesWhen,
			DoesNotApplyWhen: hit.Lesson.DoesNotApplyWhen,
			Guidance:         hit.Lesson.Guidance,
		})
	}
	text, lines, items, capped := corecontext.FormatProceduralLessons(views)
	if text == "" {
		return d, nil
	}
	d.Text = text
	d.Lines = lines
	d.Items = items
	d.Payload = capped
	return d, nil
}

func (p lessonProvider) resolveAudience(ctx context.Context, req corecontext.Request) (person.Audience, error) {
	reader := p.dep.LessonIdentity
	if reader == nil && p.dep.Temporal != nil {
		reader = p.dep.Temporal
	}
	if reader != nil {
		return toolruntime.TemporalAudience(ctx, reader, req)
	}
	// 无身份仓储时严格 fail-closed：公开/房间受众永不开启私聊标记。
	return person.Audience{
		Account:  person.Account{Channel: req.Audience.Channel, ExternalUserID: req.Audience.ActorID},
		ThreadID: req.ThreadID,
	}, nil
}
