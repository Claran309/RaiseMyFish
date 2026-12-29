package silence

import (
	"time"

	"RaiseMyFish/internal/core/action"
	s "RaiseMyFish/internal/core/silence"
)

// WarmActions 在消费者启动前按回执时间从旧到新恢复，不回写令牌或重发。
func (g *Gate) WarmActions(actions []action.Action) {
	now := g.now()
	for _, a := range actions[max(0, len(actions)-512):] {
		if !a.Said() || a.AckedAt.After(now) || now.Sub(*a.AckedAt) >= echoTTL {
			continue
		}
		r := g.room(s.Room{Channel: a.Channel, Thread: a.ThreadID})
		if r == nil {
			continue
		}
		at := *a.AckedAt
		r.echo.Remember(a.Text, at)
		if at.After(r.warm.LastSpoke) {
			r.warm.LastSpoke = at
		}
		if now.Sub(at) < s.DirectUserWindow {
			if a.AddresseeID != "" {
				r.userMentions.Record(a.AddresseeID, at)
				r.direct = r.direct.Spend(at)
			}
			r.warm.ConsecutiveSelf++
		}
		g.release(r)
	}
}

const echoTTL = 10 * time.Minute

// 领域 Echo 的最近五条相似度比较没有时间戳。过期时重建，防止活跃房间永久命中旧正文。
type echoWindow struct {
	index s.Echo
	items []echoEntry
}
type echoEntry struct {
	text string
	at   time.Time
}

func (w *echoWindow) Remember(text string, at time.Time) {
	if len(w.items) == 64 {
		copy(w.items, w.items[1:])
		w.items = w.items[:63]
	}
	w.items = append(w.items, echoEntry{text, at})
	w.index.Remember(text, at)
}

func (w *echoWindow) Duplicate(text string, now time.Time) bool {
	if len(w.items) > 0 && now.Sub(w.items[0].at) >= echoTTL {
		w.index = s.Echo{}
		kept := w.items[:0]
		for _, item := range w.items {
			if now.Sub(item.at) < echoTTL {
				kept = append(kept, item)
				w.index.Remember(item.text, item.at)
			}
		}
		clear(w.items[len(kept):])
		w.items = kept
	}
	return w.index.Duplicate(text, now)
}
