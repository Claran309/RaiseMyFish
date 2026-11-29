// Package viewer 定义按 scope 隔离的观众动态档案。
package viewer

import (
	"context"
	"errors"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

// Profile 是可由普通上下文注入的观众档案；不保存凭据或完整私信正文。
type Profile struct {
	OwnerID        string      `json:"owner_id"`
	Scope          event.Scope `json:"scope"`
	ThreadID       string      `json:"thread_id"`
	DisplayName    string      `json:"display_name"`
	Summary        string      `json:"summary"`
	StableFacts    []string    `json:"stable_facts"`
	RecentTopics   []string    `json:"recent_topics"`
	Confidence     float64     `json:"confidence"`
	SourceEventIDs []string    `json:"source_event_ids"`
	UpdatedAt      time.Time   `json:"updated_at"`
}

// Normalize 限制数量和长度，避免档案无限增长。
func Normalize(p Profile) Profile {
	p.OwnerID = strings.TrimSpace(p.OwnerID)
	p.ThreadID = strings.TrimSpace(p.ThreadID)
	p.DisplayName = strings.TrimSpace(p.DisplayName)
	p.Summary = strings.TrimSpace(p.Summary)
	p.StableFacts = uniqueLimited(p.StableFacts, 10, 200)
	p.RecentTopics = uniqueLimited(p.RecentTopics, 8, 40)
	p.SourceEventIDs = uniqueLimited(p.SourceEventIDs, 20, 128)
	if p.Scope == "" {
		p.Scope = event.ScopeRoom
	}
	if p.Confidence < 0 {
		p.Confidence = 0
	}
	if p.Confidence > 1 {
		p.Confidence = 1
	}
	return p
}

func uniqueLimited(values []string, maxItems, maxRunes int) []string {
	out := make([]string, 0, maxItems)
	seen := map[string]struct{}{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if runes := []rune(value); len(runes) > maxRunes {
			value = string(runes[:maxRunes])
		}
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
		if len(out) >= maxItems {
			break
		}
	}
	return out
}

// ListFilter 是运营后台有界分页查询观众档案的过滤条件。
// 公私隔离由后台查询层强制执行：除非 IncludePrivate 为 true，否则查询绝不返回 user_private。
type ListFilter struct {
	Query          string
	Scope          event.Scope
	IncludePrivate bool
	ThreadID       string
	OwnerID        string
	Limit          int
	Offset         int
}

// ListResult 是观众档案的有界分页结果。
type ListResult struct {
	Items []Profile `json:"items"`
	Total int       `json:"total"`
}

// Lister 是运维面板可选的观众档案只读列表端口。
type Lister interface {
	ListProfiles(context.Context, ListFilter) (ListResult, error)
}

// Store 按 (scope, thread, owner) 保存档案；查询方不得跨 scope 读取。
type Store interface {
	GetProfile(context.Context, event.Scope, string, string) (Profile, error)
	UpsertProfile(context.Context, Profile) error
}

// ErrNotFound 表示档案不存在。
var ErrNotFound = errors.New("观众档案不存在")
