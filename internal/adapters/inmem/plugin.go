package inmem

import (
	p "RaiseMyFish/internal/core/plugin"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"time"
)

type pluginValue struct {
	raw     json.RawMessage
	expires *time.Time
}
type PluginStore struct {
	mu    sync.Mutex
	kv    map[[2]string]pluginValue
	items map[string][]p.Prototype
}

func NewPluginStore() *PluginStore {
	return &PluginStore{kv: make(map[[2]string]pluginValue), items: make(map[string][]p.Prototype)}
}
func (s *PluginStore) Get(ctx context.Context, id, key string) (json.RawMessage, bool, error) {
	if err := errors.Join(ctx.Err(), p.ValidateKey(id, key)); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.kv[[2]string{id, key}]
	if !ok || v.expires != nil && !v.expires.After(time.Now()) {
		return nil, false, nil
	}
	return slices.Clone(v.raw), true, nil
}
func (s *PluginStore) Put(ctx context.Context, id, key string, v json.RawMessage, at *time.Time) error {
	if err := errors.Join(ctx.Err(), p.ValidateKey(id, key)); err != nil {
		return err
	}
	if !json.Valid(v) {
		return errors.New("JSON 无效")
	}
	if at != nil {
		x := *at
		at = &x
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.kv[[2]string{id, key}] = pluginValue{slices.Clone(v), at}
	return nil
}
func (s *PluginStore) Delete(ctx context.Context, id, key string) error {
	if err := errors.Join(ctx.Err(), p.ValidateKey(id, key)); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.kv, [2]string{id, key})
	return nil
}
func (s *PluginStore) CleanupExpired(ctx context.Context, id string) (int64, error) {
	if err := errors.Join(ctx.Err(), p.ValidateKey(id, "*")); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var n int64
	for k, v := range s.kv {
		if k[0] == id && v.expires != nil && !v.expires.After(time.Now()) {
			delete(s.kv, k)
			n++
		}
	}
	return n, nil
}
func copyItems(v []p.Prototype) []p.Prototype {
	out := slices.Clone(v)
	for i := range out {
		out[i].Embedding = slices.Clone(out[i].Embedding)
	}
	return out
}
func (s *PluginStore) Replace(ctx context.Context, id string, v []p.Prototype) error {
	if err := errors.Join(ctx.Err(), p.ValidatePrototypes(id, v)); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[id] = copyItems(v)
	return nil
}
func (s *PluginStore) List(ctx context.Context, id string) ([]p.Prototype, error) {
	if err := errors.Join(ctx.Err(), p.ValidateKey(id, "*")); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return copyItems(s.items[id]), nil
}
