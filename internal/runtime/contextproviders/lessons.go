package contextproviders

import (
	"context"
	"strings"

	c "RaiseMyFish/internal/core/cognition"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/toolruntime"
)

type channelRulesProvider struct{ dep Deps }

func (channelRulesProvider) Section() corecontext.Section { return corecontext.SectionChannelRules }

func (p channelRulesProvider) Provide(_ context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	text := strings.TrimSpace(req.ChannelRules)
	if text == "" {
		text = strings.TrimSpace(p.dep.ChannelRules)
	}
	return corecontext.SectionData{
		Section: corecontext.SectionChannelRules,
		Text:    text,
	}, nil
}

type lessonProvider struct{ dep Deps }

func (lessonProvider) Section() corecontext.Section { return corecontext.SectionProceduralLessons }

func (p lessonProvider) Provide(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	d := corecontext.SectionData{Section: corecontext.SectionProceduralLessons}
	var views []corecontext.ProceduralLessonView
	if len(req.ProceduralLessons) > 0 {
		views = req.ProceduralLessons
	} else if p.dep.Lessons != nil {
		aud, err := p.resolveAudience(ctx, req)
		if err != nil {
			return d, err
		}
		queryText, _ := triggerOrLatestText(req, p.dep.SelfID)
		res, err := p.dep.Lessons.RetrieveLessons(ctx, aud, c.LessonQuery{
			QueryText: queryText,
			Limit:     corecontext.MaxPromptLessons,
			Now:       req.Now,
		})
		if err != nil {
			return d, err
		}
		views = make([]corecontext.ProceduralLessonView, 0, len(res.Lessons))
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
	}
	if len(views) == 0 {
		return d, nil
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
