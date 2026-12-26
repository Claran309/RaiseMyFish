package contextproviders

import (
	"context"
	"fmt"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
)

const (
	maxL5StateLines = 4
	maxL5StateRunes = 64
)

func growthPromptQuery(req corecontext.Request, nowFn func() time.Time) corecontext.GrowthPromptQuery {
	ch := req.Audience.Channel
	if ch == "" {
		ch = req.Scene.Channel
	}
	threadID := strings.TrimSpace(req.ThreadID)
	if threadID == "" {
		threadID = strings.TrimSpace(req.Audience.ThreadID)
	}
	actorID := strings.TrimSpace(req.Audience.ActorID)
	if actorID == "" && req.Opportunity != nil {
		actorID = strings.TrimSpace(req.Opportunity.AddresseeID)
	}
	now := req.Now
	if now.IsZero() && nowFn != nil {
		now = nowFn().UTC()
	}
	return corecontext.GrowthPromptQuery{
		Channel:  ch,
		ThreadID: threadID,
		ActorID:  actorID,
		Private:  req.Audience.Private,
		Now:      now,
	}
}

type personaSnapshotProvider struct{ dep Deps }

func (personaSnapshotProvider) Section() corecontext.Section {
	return corecontext.SectionPersonaSnapshot
}

// Provide 读取当前全局不可变静态人格快照（persona_snapshots.rendered_static_block），供 Zone 1 按 content_sha256 冻结。
func (p personaSnapshotProvider) Provide(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	if p.dep.GrowthPrompt == nil {
		return corecontext.SectionData{Section: corecontext.SectionPersonaSnapshot}, nil
	}
	state, err := corecontext.ReadGrowthPromptStateOnce(ctx, p.dep.GrowthPrompt, growthPromptQuery(req, p.dep.Now))
	if err != nil {
		return corecontext.SectionData{}, err
	}
	block := strings.TrimSpace(state.StaticSnapshot.RenderedStaticBlock)
	if block == "" {
		return corecontext.SectionData{Section: corecontext.SectionPersonaSnapshot}, nil
	}
	var items []corecontext.ItemRef
	if id := strings.TrimSpace(state.StaticSnapshot.SnapshotID); id != "" {
		items = append(items, corecontext.ItemRef{
			Kind:  "persona_snapshot",
			ID:    id,
			Label: strings.TrimSpace(state.StaticSnapshot.ContentSHA256),
		})
	}
	return corecontext.SectionData{
		Section: corecontext.SectionPersonaSnapshot,
		Text:    block,
		Payload: state.StaticSnapshot,
		Items:   items,
	}, nil
}

type sessionRelationProvider struct {
	dep   Deps
	cache *corecontext.SessionRelationCache
}

func (sessionRelationProvider) Section() corecontext.Section {
	return corecontext.SectionSessionRelation
}

// Provide 组装 Zone 2 会话冻结关系（L3_RELATION），使用有界 LRU+TTL 缓存冻结并在隐私撤权/删除/版本变更时立即失效。
func (p sessionRelationProvider) Provide(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	if p.dep.GrowthPrompt == nil {
		return corecontext.SectionData{Section: corecontext.SectionSessionRelation}, nil
	}
	query := growthPromptQuery(req, p.dep.Now)
	key := corecontext.SessionRelationKey{
		Channel:  query.Channel,
		ThreadID: query.ThreadID,
		ActorID:  query.ActorID,
		Private:  query.Private,
	}
	state, err := corecontext.ReadGrowthPromptStateOnce(ctx, p.dep.GrowthPrompt, query)
	if err != nil {
		// 读取失败时严格 fail-closed 并清理旧缓存条目，严禁重放过期/已撤权关系。
		p.cache.Invalidate(key)
		return corecontext.SectionData{}, err
	}
	fp := corecontext.FingerprintFromState(state.Scope, state.Relations)
	text, items, rels, hit := p.cache.Resolve(key, fp, query.Now, func() (string, []corecontext.ItemRef, []corecontext.GrowthRelationItem) {
		lines := make([]string, 0, len(state.Relations))
		refs := make([]corecontext.ItemRef, 0, len(state.Relations))
		kept := make([]corecontext.GrowthRelationItem, 0, len(state.Relations))
		for _, rel := range state.Relations {
			// 应用层纵深防御（数据库 FORCE RLS 为主防线）：未通过私聊复核时严禁渲染 user_private 关系。
			if rel.Scope == event.ScopeUserPrivate {
				if !state.Scope.PrivateVerified || strings.TrimSpace(state.Scope.PersonID) == "" {
					continue
				}
				if rel.TargetPersonID != "" && rel.TargetPersonID != state.Scope.PersonID {
					continue
				}
			}
			stmt := truncateSingleLine(rel.Statement, 120)
			if stmt == "" {
				continue
			}
			kept = append(kept, rel)
			keyLabel := strings.TrimSpace(rel.CanonicalKey)
			if keyLabel == "" {
				keyLabel = rel.ID
			}
			lines = append(lines, fmt.Sprintf("- [%s|%s] %s", rel.Scope, keyLabel, stmt))
			refs = append(refs, corecontext.ItemRef{
				Kind:  "l3_relation",
				ID:    rel.ID,
				Label: fmt.Sprintf("%s:v%d", keyLabel, rel.Version),
			})
		}
		return strings.Join(lines, "\n"), refs, kept
	})
	var lines []string
	if strings.TrimSpace(text) != "" {
		lines = strings.Split(text, "\n")
	}
	return corecontext.SectionData{
		Section: corecontext.SectionSessionRelation,
		Text:    text,
		Lines:   lines,
		Items:   items,
		Payload: corecontext.SessionRelationPayload{
			Active:    true,
			Scope:     state.Scope,
			CacheHit:  hit,
			Relations: rels,
		},
	}, nil
}

type l5StateProvider struct{ dep Deps }

func (l5StateProvider) Section() corecontext.Section {
	return corecontext.SectionL5State
}

// Provide 读取当前活跃的 L5_STATE 瞬时状态，供 Zone 4 动态尾注使用。
func (p l5StateProvider) Provide(ctx context.Context, req corecontext.Request) (corecontext.SectionData, error) {
	if p.dep.GrowthPrompt == nil {
		return corecontext.SectionData{Section: corecontext.SectionL5State}, nil
	}
	state, err := corecontext.ReadGrowthPromptStateOnce(ctx, p.dep.GrowthPrompt, growthPromptQuery(req, p.dep.Now))
	if err != nil {
		return corecontext.SectionData{}, err
	}
	if len(state.L5States) == 0 {
		return corecontext.SectionData{Section: corecontext.SectionL5State}, nil
	}
	lines := make([]string, 0, min(len(state.L5States), maxL5StateLines))
	items := make([]corecontext.ItemRef, 0, min(len(state.L5States), maxL5StateLines))
	for _, st := range state.L5States {
		if len(lines) >= maxL5StateLines {
			break
		}
		stmt := truncateSingleLine(st.Statement, maxL5StateRunes)
		if stmt == "" {
			continue
		}
		keyLabel := strings.TrimSpace(st.CanonicalKey)
		if keyLabel == "" {
			keyLabel = st.ID
		}
		lines = append(lines, fmt.Sprintf("- [%s] %s", keyLabel, stmt))
		items = append(items, corecontext.ItemRef{
			Kind:  "l5_state",
			ID:    st.ID,
			Label: keyLabel,
		})
	}
	if len(lines) == 0 {
		return corecontext.SectionData{Section: corecontext.SectionL5State}, nil
	}
	return corecontext.SectionData{
		Section: corecontext.SectionL5State,
		Text:    strings.Join(lines, "\n"),
		Lines:   lines,
		Items:   items,
		Payload: state.L5States,
	}, nil
}
