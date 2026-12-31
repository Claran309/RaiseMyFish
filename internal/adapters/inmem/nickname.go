package inmem

import (
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"context"
)

type nicknameKey struct {
	account person.Account
	name    string
}

func (s *EventStore) DenyNamesake(ctx context.Context, a person.Account, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if s.db.nicknameDenials == nil {
		s.db.nicknameDenials = make(map[nicknameKey]bool)
	}
	s.db.nicknameDenials[nicknameKey{a, name}] = true
	return nil
}

// 只回答另一平台是否有同名公开发言，绝不返回正文、账号或关系。
func (s *EventStore) PublicNamesake(ctx context.Context, a person.Account, name string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	if a.ExternalUserID == "" || name == "" || s.db.nicknameDenials[nicknameKey{a, name}] {
		return false, nil
	}
	for _, e := range s.db.events {
		if e.Scope != event.ScopePublic || e.Kind != event.KindMessage || e.ActorName != name || e.ActorID == "" {
			continue
		}
		if a.Channel == event.ChannelQQ && (e.Channel == event.ChannelLive || e.Channel == event.ChannelComment) || (a.Channel == event.ChannelLive || a.Channel == event.ChannelComment) && e.Channel == event.ChannelQQ {
			return true, nil
		}
	}
	return false, nil
}
