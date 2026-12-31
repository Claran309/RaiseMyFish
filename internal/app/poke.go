package app

import (
	"RaiseMyFish/internal/core/event"
	"sync"
	"time"
)

type pokeKey struct{ thread, user string }
type PokeCooldown struct {
	mu    sync.Mutex
	until map[pokeKey]time.Time
	sweep time.Time
}

func NewPokeCooldown() *PokeCooldown { return &PokeCooldown{until: make(map[pokeKey]time.Time)} }

// Handle 仅返回给 persona_wrap 的结构事实。调用方先识别戳一戳，冷却命中时直接静默。
func (p *PokeCooldown) Handle(e event.Event, now time.Time) (string, bool) {
	if !event.IsQQPoke(e) {
		return "", false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !now.Before(p.sweep) {
		for k, t := range p.until {
			if !now.Before(t) {
				delete(p.until, k)
			}
		}
		p.sweep = now.Add(45 * time.Second)
	}
	k := pokeKey{e.ThreadID, e.ActorID}
	if now.Before(p.until[k]) {
		return "", false
	}
	p.until[k] = now.Add(45 * time.Second)
	return `{"action":"poke","from":"当前用户","target":"你"}`, true
}
