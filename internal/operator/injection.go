package operator

import (
	"context"
	"errors"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
)

// CreateInjection 创建一条绑定到指定场景与有效期的临时注入。
func (s *Service) CreateInjection(ctx context.Context, threadID string, kind corecontext.InjectionKind, content string, expiresAt time.Time, actor string) (corecontext.TemporaryInjection, error) {
	if s.deps.Injections == nil {
		return corecontext.TemporaryInjection{}, errors.New("临时注入存储未装配")
	}
	now := s.deps.Now().UTC()
	inj, err := (corecontext.TemporaryInjection{
		ThreadID:  threadID,
		Kind:      kind,
		Content:   content,
		Actor:     actor,
		CreatedAt: now,
		UpdatedAt: now,
		ExpiresAt: expiresAt,
	}).Normalize(now)
	if err != nil {
		return corecontext.TemporaryInjection{}, err
	}
	if err := s.deps.Injections.SaveInjection(ctx, inj); err != nil {
		return corecontext.TemporaryInjection{}, err
	}
	_ = s.audit(ctx, inj.Actor, "temporary_injection_created", inj.ID, inj.ThreadID+":"+string(inj.Kind))
	return inj, nil
}

// UpdateInjection 更新一条未撤回的临时注入。
func (s *Service) UpdateInjection(ctx context.Context, id, threadID string, kind corecontext.InjectionKind, content string, expiresAt time.Time, actor string) (corecontext.TemporaryInjection, error) {
	if s.deps.Injections == nil {
		return corecontext.TemporaryInjection{}, errors.New("临时注入存储未装配")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return corecontext.TemporaryInjection{}, errors.New("临时注入 ID 不能为空")
	}
	existing, err := s.deps.Injections.GetInjection(ctx, id)
	if err != nil {
		return corecontext.TemporaryInjection{}, err
	}
	if existing.RevokedAt != nil {
		return corecontext.TemporaryInjection{}, errors.New("已撤回的临时注入不可修改，请新建一条")
	}
	now := s.deps.Now().UTC()
	if strings.TrimSpace(threadID) == "" {
		threadID = existing.ThreadID
	}
	if kind == "" {
		kind = existing.Kind
	}
	if strings.TrimSpace(content) == "" {
		content = existing.Content
	}
	if expiresAt.IsZero() {
		expiresAt = existing.ExpiresAt
	}
	updated, err := (corecontext.TemporaryInjection{
		ID:        existing.ID,
		ThreadID:  threadID,
		Kind:      kind,
		Content:   content,
		Actor:     actor,
		CreatedAt: existing.CreatedAt,
		UpdatedAt: now,
		ExpiresAt: expiresAt,
	}).Normalize(now)
	if err != nil {
		return corecontext.TemporaryInjection{}, err
	}
	if err := s.deps.Injections.SaveInjection(ctx, updated); err != nil {
		return corecontext.TemporaryInjection{}, err
	}
	_ = s.audit(ctx, updated.Actor, "temporary_injection_updated", updated.ID, updated.ThreadID+":"+string(updated.Kind))
	return updated, nil
}

// RevokeInjection 立即撤回临时注入，新回复立即恢复原有设定。
func (s *Service) RevokeInjection(ctx context.Context, id, actor, reason string) (corecontext.TemporaryInjection, error) {
	if s.deps.Injections == nil {
		return corecontext.TemporaryInjection{}, errors.New("临时注入存储未装配")
	}
	id = strings.TrimSpace(id)
	if id == "" {
		return corecontext.TemporaryInjection{}, errors.New("临时注入 ID 不能为空")
	}
	if strings.TrimSpace(actor) == "" {
		actor = "operator"
	}
	revoked, err := s.deps.Injections.RevokeInjection(ctx, id, s.deps.Now().UTC())
	if err != nil {
		return corecontext.TemporaryInjection{}, err
	}
	decision := "revoked"
	if strings.TrimSpace(reason) != "" {
		decision = strings.TrimSpace(reason)
	}
	_ = s.audit(ctx, actor, "temporary_injection_revoked", revoked.ID, decision)
	return revoked, nil
}

// ListInjections 返回临时注入列表。
func (s *Service) ListInjections(ctx context.Context, threadID string, limit int) ([]corecontext.TemporaryInjection, error) {
	if s.deps.Injections == nil {
		return []corecontext.TemporaryInjection{}, nil
	}
	return s.deps.Injections.ListInjections(ctx, threadID, limit)
}

// InjectionHistory 返回指定场景中已结束的注入版本。
func (s *Service) InjectionHistory(ctx context.Context, threadID string, limit int) ([]corecontext.InjectionVersion, error) {
	if s.deps.Injections == nil {
		return []corecontext.InjectionVersion{}, nil
	}
	return s.deps.Injections.ListInjectionHistory(ctx, threadID, s.deps.Now().UTC(), limit)
}
