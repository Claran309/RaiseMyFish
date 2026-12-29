package contextproviders

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/llmmeta"
)

type memoryProvider struct{ dep Deps }

func (memoryProvider) Section() corecontext.Section { return corecontext.SectionMemory }

func (p memoryProvider) Provide(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	data, err := p.legacy(ctx, req)
	if err != nil || p.dep.CoreMemory == nil {
		return data, err
	}
	front, err := (CoreMemoryIndexProvider{Source: p.dep.CoreMemory}).Provide(ctx, req)
	if err != nil {
		return data, err
	}
	if front.Text != "" {
		data.Section = front.Section
		data.Lines = append(front.Lines, data.Lines...)
		data.Text = strings.Join(data.Lines, "\n")
		data.Items = append(front.Items, data.Items...)
		data.Truncated = data.Truncated || front.Truncated
	}
	return data, nil
}
func (p memoryProvider) legacy(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	if p.dep.Memory == nil || req.Audience.Private && !req.PrivateMemoryAuthorized {
		return corecontext.SectionData{}, nil
	}
	queryText := ""
	if req.Opportunity != nil {
		parts := make([]string, 0, len(req.Opportunity.Triggers))
		for _, trigger := range req.Opportunity.Triggers {
			parts = append(parts, trigger.Text)
		}
		queryText = strings.Join(parts, " ")
	}
	for i := len(req.Scene.Recent) - 1; i >= 0 && len([]rune(queryText)) < 120; i-- {
		queryText = req.Scene.Recent[i].Text + " " + queryText
	}
	queryText = strings.TrimSpace(queryText)
	var queryVector []float32
	if p.dep.Embedder != nil && queryText != "" {
		embedCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		embedCtx = llmmeta.WithCall(embedCtx, llmmeta.Call{
			Purpose:       llmmeta.PurposeEmbedQuery,
			CorrelationID: llmmeta.SafeCorrelationID(req.SnapshotID),
		})
		vectors, err := p.dep.Embedder.Embed(embedCtx, []string{queryText})
		cancel()
		if err == nil && len(vectors) == 1 {
			queryVector = vectors[0]
		} else {
			p.dep.warnFallback("embedding")
		}
	}
	brief, err := memory.BuildBrief(ctx, p.dep.Memory, nil, memory.Query{
		Audience: req.Audience, ThreadID: req.ThreadID, OwnerID: req.Audience.ActorID,
		Text: queryText, Embedding: queryVector, Limit: 24, Now: req.Now,
	}, 8)
	if err != nil {
		return corecontext.SectionData{}, err
	}
	if len(brief.Items) == 0 && !brief.Degraded {
		return corecontext.SectionData{Section: corecontext.SectionMemory, Payload: brief}, nil
	}
	lines := make([]string, 0, len(brief.Items)+1)
	items := make([]corecontext.ItemRef, 0, len(brief.Items))
	zone := time.FixedZone("UTC+8", 8*60*60)
	for _, item := range brief.Items {
		stamp := "时间未知"
		if !item.At.IsZero() {
			stamp = item.At.In(zone).Format(time.RFC3339)
		}
		lines = append(lines, fmt.Sprintf("[%s][%s][主体=%s][来源=%s/%s] %s", item.Authority, stamp, cmp.Or(item.Subject, "未知"), item.Kind, item.SourceID, item.Text))
		items = append(items, corecontext.ItemRef{Kind: item.Kind, ID: item.SourceID})
	}
	if brief.Degraded {
		lines = append(lines, "记忆检索降级："+brief.DegradedReason)
	}
	return corecontext.SectionData{
		Section: corecontext.SectionMemory, Text: strings.Join(lines, "\n"), Payload: brief, Lines: lines, Items: items,
	}, nil
}
