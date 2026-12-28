package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/viewer"
	"RaiseMyFish/internal/runtime/jobs"
)

const memoryExtractKey = "events"

func (a *App) enqueueMemoryExtract(ctx context.Context) error {
	if a.Stores.Jobs == nil || a.Stores.Memory == nil || a.Stores.Events == nil {
		return nil
	}
	cursorStore, ok := a.Stores.Memory.(memory.ExtractionCursorStore)
	if !ok {
		return nil
	}
	cursor, err := cursorStore.LoadMemoryExtractSeq(ctx, memoryExtractKey)
	if err != nil {
		return err
	}
	last, err := a.Stores.Events.LastSeq(ctx)
	if err != nil {
		return err
	}
	if last <= cursor {
		return nil
	}
	return a.enqueueKeyedJob(ctx, jobExtract, fmt.Sprintf("extract:%d", last),
		[]byte(fmt.Sprintf(`{"after_seq":%d}`, cursor)), a.Now().UTC())
}

func (a *App) handleExtractJob(ctx context.Context, _ jobs.Job) error {
	return a.extractMemoryBatch(ctx, 200)
}

type extractStats struct {
	Scanned  int
	Inserted int
	Skipped  int
	Budgeted int
	Episodes int
	Profiles int
	LastSeq  int64
}

func (a *App) extractMemoryBatch(ctx context.Context, limit int) error {
	var stats extractStats
	if a.Stores.Memory == nil || a.Stores.Events == nil {
		return nil
	}
	cursorStore, ok := a.Stores.Memory.(memory.ExtractionCursorStore)
	if !ok {
		return nil
	}
	cursor, err := cursorStore.LoadMemoryExtractSeq(ctx, memoryExtractKey)
	if err != nil {
		return err
	}
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	events, err := a.Stores.Events.List(ctx, event.Query{AfterSeq: cursor, Limit: limit})
	if err != nil {
		return err
	}
	if len(events) == 0 {
		return nil
	}
	stats.Scanned = len(events)

	budget := newExtractBudget(a.Stores.Memory, a.Config.Identity.OwnerIDs, a.Now().UTC())
	selfIDs := a.allSelfIDs()
	for _, e := range events {
		if e.Seq > stats.LastSeq {
			stats.LastSeq = e.Seq
		}
		for _, candidate := range memory.ExtractEvent(e, a.Config.Identity.OwnerIDs, selfIDs...) {
			inserted, budgeted, err := a.persistExtraction(ctx, candidate, budget)
			if err != nil {
				return err
			}
			if budgeted {
				stats.Budgeted++
				continue
			}
			if !inserted {
				stats.Skipped++
				continue
			}
			stats.Inserted++
			if candidate.Stable {
				ok, err := a.updateViewerProfile(ctx, e, candidate)
				if err != nil {
					return err
				}
				if ok {
					stats.Profiles++
				}
			}
		}
	}
	for _, candidate := range memory.ExtractEpisodes(events, a.Config.Identity.OwnerIDs, selfIDs...) {
		inserted, budgeted, err := a.persistExtraction(ctx, candidate, budget)
		if err != nil {
			return err
		}
		if budgeted {
			stats.Budgeted++
			continue
		}
		if inserted {
			stats.Inserted++
			stats.Episodes++
		}
	}
	if stats.LastSeq > 0 {
		if err := cursorStore.SaveMemoryExtractSeq(ctx, memoryExtractKey, stats.LastSeq); err != nil {
			return err
		}
	}
	if a.Metrics != nil {
		a.Metrics.AddMemoryExtract(stats.Inserted, stats.Budgeted, stats.Skipped, stats.Episodes)
	}
	return nil
}

func (a *App) persistExtraction(ctx context.Context, candidate memory.ExtractionCandidate, budget *extractBudget) (bool, bool, error) {
	if strings.TrimSpace(candidate.Content) == "" {
		return false, false, nil
	}
	if candidate.Kind == memory.KindPreference || candidate.Kind == memory.KindFact ||
		candidate.Kind == memory.KindClaim || candidate.Kind == memory.KindEpisode {
		if budget != nil && !budget.Allow(ctx, candidate) {
			return false, true, nil
		}
	}
	scope := candidate.Scope
	if scope == "" {
		scope = event.ScopeRoom
	}
	hash := sha256.Sum256([]byte(string(candidate.Kind) + "\x1f" + normalizeExtractContent(candidate.Content)))
	id := "extract:" + string(scope) + ":" + candidate.OwnerID + ":" + hex.EncodeToString(hash[:10])
	authority := memory.AuthorityFact
	if candidate.Kind == memory.KindEpisode {
		authority = memory.AuthorityEpisode
	} else if candidate.Kind == memory.KindClaim {
		authority = memory.AuthorityClaim
	}
	sourceIDs := append([]string(nil), candidate.SourceEventIDs...)
	if len(sourceIDs) == 0 && candidate.SourceEventID != "" && !strings.Contains(candidate.SourceEventID, "|") {
		sourceIDs = append(sourceIDs, candidate.SourceEventID)
	}
	importance := candidate.Importance
	strength := float64(1)
	if existing, getErr := a.Stores.Memory.Get(ctx, id); getErr == nil && existing.Content == candidate.Content {
		importance = minFloat64(1, existing.Importance+0.05)
		strength = minFloat64(1, existing.Strength+0.1)
	}
	item, err := a.Stores.Memory.Upsert(ctx, memory.Item{
		ID: id, Kind: candidate.Kind, Scope: scope, OwnerID: candidate.OwnerID,
		ThreadID: candidate.ThreadID, Content: candidate.Content,
		ContentHash: hex.EncodeToString(hash[:]), Authority: authority,
		Importance: importance, Confidence: candidate.Confidence, Strength: strength,
		ValidFrom: a.Now().UTC(), Status: memory.StatusActive, SourceEventIDs: sourceIDs,
		CreatedAt: a.Now().UTC(),
	})
	if err != nil {
		return false, false, err
	}
	if candidate.Evidence != "" && len(sourceIDs) > 0 {
		evidence := make([]memory.Evidence, 0, len(sourceIDs))
		method := "rule_extract"
		if candidate.Kind == memory.KindEpisode {
			method = "deterministic_episode"
		}
		for _, sourceID := range sourceIDs {
			evidence = append(evidence, memory.Evidence{
				ID: "evidence:" + id + ":" + sourceID, MemoryID: item.ID, EventID: sourceID,
				Quote: candidate.Evidence, Method: method, CreatedAt: a.Now().UTC(),
			})
		}
		if err := a.Stores.Memory.SaveEvidence(ctx, evidence); err != nil {
			return false, false, err
		}
	}
	return true, false, nil
}

func minFloat64(a, b float64) float64 {
	if a < b {
		return a
	}
	return b
}

func (a *App) allSelfIDs() []string {
	candidates := []string{
		a.Config.Identity.SelfID,
		a.Config.Channels.Live.SelfID,
		a.Config.Channels.Comment.SelfID,
		a.Config.Channels.DM.SelfID,
		a.Config.Channels.QQ.SelfID,
	}
	seen := make(map[string]struct{}, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, id := range candidates {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func (a *App) updateViewerProfile(ctx context.Context, e event.Event, candidate memory.ExtractionCandidate) (bool, error) {
	if a.Stores.Viewer == nil {
		return false, nil
	}
	scope := candidate.Scope
	if scope == "" {
		scope = event.ScopeRoom
	}
	profile, err := a.Stores.Viewer.GetProfile(ctx, scope, candidate.ThreadID, candidate.OwnerID)
	if err != nil && !errors.Is(err, viewer.ErrNotFound) {
		return false, err
	}
	if errors.Is(err, viewer.ErrNotFound) {
		profile = viewer.Profile{
			OwnerID: candidate.OwnerID, Scope: scope, ThreadID: candidate.ThreadID,
		}
	}
	if profile.DisplayName == "" {
		profile.DisplayName = e.ActorName
	}
	profile.StableFacts = append(profile.StableFacts, candidate.Content)
	profile.RecentTopics = append(profile.RecentTopics, candidate.Topic)
	profile.SourceEventIDs = append(profile.SourceEventIDs, candidate.SourceEventID)
	profile.Confidence = (profile.Confidence + candidate.Confidence) / 2
	profile.UpdatedAt = a.Now().UTC()
	profile = viewer.Normalize(profile)
	profile.Summary = summarizeProfile(profile.StableFacts)
	if err := a.Stores.Viewer.UpsertProfile(ctx, profile); err != nil {
		return false, err
	}
	if a.Stores.Self != nil {
		threads := []string{candidate.ThreadID}
		if e.Private() || scope == event.ScopeUserPrivate {
			threads = []string{e.ThreadID}
		} else if candidate.ThreadID == "" && e.ThreadID != "" {
			threads = append(threads, e.ThreadID)
		}
		for _, threadID := range threads {
			if err := a.Stores.Self.UpdateRelationshipSummary(ctx, threadID, candidate.OwnerID, profile.DisplayName, profile.Summary, a.Now().UTC()); err != nil {
				return false, err
			}
		}
	}
	return true, nil
}

func summarizeProfile(facts []string) string {
	if len(facts) == 0 {
		return ""
	}
	start := 0
	if len(facts) > 3 {
		start = len(facts) - 3
	}
	return strings.Join(facts[start:], "；")
}

func normalizeExtractContent(text string) string {
	text = strings.ToLower(strings.TrimSpace(text))
	var b strings.Builder
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	out := b.String()
	for _, suffix := range []string{"啊", "呀", "呢", "吧", "哦", "哈", "嘛", "啦"} {
		out = strings.TrimSuffix(out, suffix)
	}
	return out
}

type extractBudget struct {
	store         memory.Repository
	now           time.Time
	owners        map[string]int
	topics        map[string]int
	claims        map[string]int
	episodes      map[string]int
	episodeTopics map[string]int
	loaded        map[string]bool
}

func newExtractBudget(store memory.Repository, _ []string, now time.Time) *extractBudget {
	return &extractBudget{
		store: store, now: now, owners: map[string]int{}, topics: map[string]int{},
		claims: map[string]int{}, episodes: map[string]int{}, episodeTopics: map[string]int{},
		loaded: map[string]bool{},
	}
}

func (b *extractBudget) Allow(ctx context.Context, candidate memory.ExtractionCandidate) bool {
	if b == nil {
		return true
	}
	ownerID := strings.TrimSpace(candidate.OwnerID)
	topic := strings.TrimSpace(candidate.Topic)
	if topic == "" {
		topic = "general"
	}
	switch candidate.Kind {
	case memory.KindPreference, memory.KindFact:
		if ownerID == "" {
			return false
		}
		b.load(ctx, ownerID)
		if b.owners[ownerID] >= 6 || b.topics[ownerID+"\x00flt"+topic] >= 2 {
			return false
		}
		b.owners[ownerID]++
		b.topics[ownerID+"\x00flt"+topic]++
		return true
	case memory.KindClaim:
		if ownerID == "" {
			return false
		}
		key := ownerID + "\x00claim\x00" + topic
		if b.claims[ownerID] >= 3 || b.topics[key] >= 1 {
			return false
		}
		b.claims[ownerID]++
		b.topics[key]++
		return true
	case memory.KindEpisode:
		threadID := strings.TrimSpace(candidate.ThreadID)
		if threadID == "" {
			return false
		}
		key := threadID + "\x00episode\x00" + topic
		if b.episodes[threadID] >= 2 || b.episodeTopics[key] >= 1 {
			return false
		}
		b.episodes[threadID]++
		b.episodeTopics[key]++
		return true
	default:
		return true
	}
}

func (b *extractBudget) load(ctx context.Context, ownerID string) {
	if b.loaded[ownerID] {
		return
	}
	b.loaded[ownerID] = true
	timeline, ok := b.store.(memory.OwnerTimeline)
	if !ok {
		return
	}
	items, err := timeline.ListRecentByOwner(ctx, ownerID, b.now.Add(-24*time.Hour), 200)
	if err != nil {
		return
	}
	for _, item := range items {
		switch item.Kind {
		case memory.KindPreference, memory.KindFact:
			b.owners[ownerID]++
			b.topics[ownerID+"\x00flt"+memory.TopicOfContent(item.Content)]++
		case memory.KindClaim:
			b.claims[ownerID]++
		}
	}
}
