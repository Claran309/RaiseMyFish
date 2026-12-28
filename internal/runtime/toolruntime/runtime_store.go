package toolruntime

import (
	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/scene"
	"context"
	"crypto/rand"
	"errors"
)

// RuntimeAudience 私聊不能退化为房间范围，后台与读工具均重新核验。
func RuntimeAudience(ctx context.Context, ids TemporalRuntime, r c.Request) (person.Audience, c.RuntimeKey, error) {
	a := r.Audience
	u := person.Audience{Account: person.Account{Channel: a.Channel, ExternalUserID: a.ActorID}, ThreadID: a.ThreadID}
	k := c.RuntimeKey{Scope: event.ScopeRoom, Channel: a.Channel, ThreadID: r.ThreadID}
	denied := errors.New("会话授权不匹配")
	if r.Scene.ThreadID != r.ThreadID || r.Scene.Channel != a.Channel || !a.Private && (r.Scene.Kind == scene.KindDM || a.Channel == event.ChannelDM) {
		return u, k, denied
	}
	if a.Private {
		if ids == nil {
			return u, k, denied
		}
		var err error
		u, err = TemporalAudience(ctx, ids, r)
		if err != nil {
			return u, k, err
		}
		k.Scope = event.ScopeUserPrivate
		k.OwnerID = u.PersonID
	}
	if !k.Allows(u) {
		return u, k, denied
	}
	return u, k, nil
}

type runtimeSpill struct {
	store c.ArtifactStore
	ids   TemporalRuntime
}

func NewRuntimeSpill(store c.ArtifactStore, ids TemporalRuntime) SpillStore {
	if store == nil {
		return nil
	}
	return runtimeSpill{store, ids}
}
func (b runtimeSpill) key(ctx context.Context, s Scope, thread, owner string, scope event.Scope) (person.Audience, c.RuntimeKey, error) {
	actual, err := artifactScope(s)
	if err != nil || actual != scope || s.ActorID != owner || s.ThreadID != thread || s.ContextRequest.Audience.ActorID != owner || s.ContextRequest.ThreadID != thread {
		return person.Audience{}, c.RuntimeKey{}, errors.New("产物调用方不匹配")
	}
	return RuntimeAudience(ctx, b.ids, s.ContextRequest)
}
func (b runtimeSpill) SaveArtifact(ctx context.Context, x ArtifactInput) (string, error) {
	u, k, err := b.key(ctx, x.Caller, x.ThreadID, x.OwnerID, x.Scope)
	if err != nil {
		return "", err
	}
	id := rand.Text()
	if err = b.store.SaveArtifact(ctx, u, c.ToolArtifact{RuntimeKey: k, ID: id, ToolName: x.ToolName, Content: x.Content, TokenEst: x.TokenEst}); err != nil {
		return "", err
	}
	return id, nil
}
func (b runtimeSpill) ReadArtifact(ctx context.Context, x ArtifactReadRequest) (ArtifactChunk, error) {
	u, k, err := b.key(ctx, x.Caller, x.ThreadID, x.OwnerID, x.Scope)
	if err != nil {
		return ArtifactChunk{}, err
	}
	if x.LimitRunes < 1 || x.LimitRunes > 900 {
		return ArtifactChunk{}, errors.New("分页大小无效")
	}
	page, ok, err := b.store.ReadArtifact(ctx, u, k, x.ArtifactID, x.OffsetRunes, x.LimitRunes+1)
	if err != nil {
		return ArtifactChunk{}, err
	}
	if !ok {
		return ArtifactChunk{}, errors.New("产物不可见")
	}
	r := []rune(page.Content)
	return ArtifactChunk{Content: string(r[:min(len(r), x.LimitRunes)]), HasMore: len(r) > x.LimitRunes}, nil
}
