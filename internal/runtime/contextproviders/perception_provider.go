package contextproviders

import (
	"context"
	"fmt"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
)

type perceptionProvider struct{ dep Deps }

func (perceptionProvider) Section() corecontext.Section { return corecontext.SectionPerception }

func (p perceptionProvider) Provide(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	observations := append([]perception.Observation(nil), req.Perception...)
	if len(observations) == 0 && p.dep.Perception != nil {
		ttl := p.dep.PerceptionTTL
		if ttl <= 0 {
			ttl = 2 * time.Hour
		}
		recent, err := p.dep.Perception.RecentObservations(ctx, req.ThreadID, req.Now.Add(-ttl), 5)
		if err != nil {
			return corecontext.SectionData{}, err
		}
		observations = recent
	}
	lines := make([]string, 0, len(observations))
	items := make([]corecontext.ItemRef, 0, len(observations))
	filtered := make([]perception.Observation, 0, len(observations))
	for _, observation := range observations {
		if !event.Visible(observation.Scope, observation.OwnerID, req.Audience) {
			continue
		}
		if strings.TrimSpace(observation.Summary) == "" {
			continue
		}
		filtered = append(filtered, observation)
		lines = append(lines, fmt.Sprintf("%s（%s，置信%.2f）：%s",
			observation.Modality, observation.Source, observation.Confidence, observation.Summary))
		items = append(items, corecontext.ItemRef{Kind: "observation", ID: observation.ID})
	}
	return corecontext.SectionData{
		Section: corecontext.SectionPerception, Text: strings.Join(lines, "\n"),
		Payload: filtered, Items: items,
	}, nil
}
