package inmem

import (
	"context"
	"sort"
	"strings"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/viewer"
)

// ViewerStore 实现 viewer.Store。
type ViewerStore struct{ db *database }

func viewerKey(scope event.Scope, threadID, ownerID string) string {
	return string(scope) + "\x00" + threadID + "\x00" + ownerID
}

// GetProfile 返回精确 scope 内的档案。
func (s *ViewerStore) GetProfile(ctx context.Context, scope event.Scope, threadID, ownerID string) (viewer.Profile, error) {
	if err := ctx.Err(); err != nil {
		return viewer.Profile{}, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	profile, ok := s.db.viewerProfiles[viewerKey(scope, threadID, ownerID)]
	if !ok && scope == event.ScopeRoom {
		profile, ok = s.db.viewerProfiles[viewerKey(scope, "", ownerID)]
	}
	if !ok {
		return viewer.Profile{}, viewer.ErrNotFound
	}
	profile.StableFacts = append([]string(nil), profile.StableFacts...)
	profile.RecentTopics = append([]string(nil), profile.RecentTopics...)
	profile.SourceEventIDs = append([]string(nil), profile.SourceEventIDs...)
	return profile, nil
}

// UpsertProfile 保存规范化档案。
func (s *ViewerStore) UpsertProfile(ctx context.Context, profile viewer.Profile) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	profile = viewer.Normalize(profile)
	if profile.UpdatedAt.IsZero() {
		profile.UpdatedAt = s.db.currentTime()
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	s.db.viewerProfiles[viewerKey(profile.Scope, profile.ThreadID, profile.OwnerID)] = profile
	return nil
}

// ListProfiles 实现 viewer.Lister；公私隔离在查询层强制执行。
func (s *ViewerStore) ListProfiles(ctx context.Context, f viewer.ListFilter) (viewer.ListResult, error) {
	if err := ctx.Err(); err != nil {
		return viewer.ListResult{}, err
	}
	if f.Scope == event.ScopeUserPrivate && !f.IncludePrivate {
		return viewer.ListResult{Items: []viewer.Profile{}, Total: 0}, nil
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	query := strings.ToLower(strings.TrimSpace(f.Query))
	threadID := strings.TrimSpace(f.ThreadID)
	ownerID := strings.TrimSpace(f.OwnerID)

	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	matched := make([]viewer.Profile, 0, len(s.db.viewerProfiles))
	for _, p := range s.db.viewerProfiles {
		if !f.IncludePrivate && p.Scope == event.ScopeUserPrivate {
			continue
		}
		if f.Scope != "" && p.Scope != f.Scope {
			continue
		}
		if threadID != "" && p.ThreadID != threadID {
			continue
		}
		if ownerID != "" && p.OwnerID != ownerID {
			continue
		}
		if query != "" {
			haystack := strings.ToLower(p.OwnerID + " " + p.DisplayName + " " + p.Summary + " " + strings.Join(p.StableFacts, " ") + " " + strings.Join(p.RecentTopics, " "))
			if !strings.Contains(haystack, query) {
				continue
			}
		}
		cp := p
		cp.StableFacts = append([]string(nil), p.StableFacts...)
		cp.RecentTopics = append([]string(nil), p.RecentTopics...)
		cp.SourceEventIDs = append([]string(nil), p.SourceEventIDs...)
		matched = append(matched, cp)
	}
	sort.Slice(matched, func(i, j int) bool {
		if matched[i].UpdatedAt.Equal(matched[j].UpdatedAt) {
			return matched[i].OwnerID < matched[j].OwnerID
		}
		return matched[i].UpdatedAt.After(matched[j].UpdatedAt)
	})
	total := len(matched)
	if offset >= total {
		return viewer.ListResult{Items: []viewer.Profile{}, Total: total}, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	return viewer.ListResult{Items: matched[offset:end], Total: total}, nil
}

var _ viewer.Store = (*ViewerStore)(nil)
var _ viewer.Lister = (*ViewerStore)(nil)
