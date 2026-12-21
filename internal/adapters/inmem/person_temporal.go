package inmem

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"time"
)

// 与经历重指共用写锁。仅依赖不可变来源判断归属，避免遍历顺序影响判断。
func (s *ShadowStore) reassignTemporal(v p.ChannelIdentity, moved bool) {
	now := c.Micro(time.Now())
	rehome := func(o *c.Origin) {
		o.BindingVersion = v.Version
		o.PersonID = v.PersonID
		switch o.Scope {
		case event.ScopeUserPrivate:
			o.OwnerPersonID = v.PersonID
		case event.ScopeSystem:
			o.PersonID = p.OwnerID
			o.OwnerPersonID = p.OwnerID
		}
	}
	mixed := func(o c.Origin) bool {
		a := s.experiences[o.SourceExperienceID].Original
		if o.Original == v.Account && ((o.Scope == event.ScopeSystem && v.PersonID != p.OwnerID) || (o.Scope == event.ScopeUserPrivate && o.OwnerPersonID != o.PersonID)) {
			return true
		}
		return a != o.Original && (a == v.Account || o.Original == v.Account)
	}
	// 先在同一快照上计算隔离集合，不让本轮写入影响其他边的冲突判定。
	isolated := make(map[string]bool)
	for id, e := range s.edges {
		own := e.Original == v.Account
		isolate := mixed(e.Origin)
		if moved && e.DisputedWith != "" {
			other := s.edges[e.DisputedWith].Original
			isolate = isolate || (other == v.Account) != own
		}
		if own {
			target := v.PersonID
			if e.Scope == event.ScopeSystem {
				target = p.OwnerID
			}
			if moved && e.Status == "active" && e.CardinalityMode == "exclusive" {
				for _, other := range s.edges {
					if other.ID != id && other.PersonID == target && other.SlotKey == e.SlotKey && other.Status == "active" && other.CardinalityMode == "exclusive" && (other.Contains(e.ValidFrom) || e.Contains(other.ValidFrom)) {
						isolate = true
						break
					}
				}
			}
		}
		if isolate {
			isolated[id] = true
		}
	}
	for id, e := range s.edges {
		if e.Original == v.Account {
			rehome(&e.Origin)
		}
		if isolated[id] && e.Status != "superseded" && e.Status != "retracted" {
			e.Status = "superseded"
			e.SupersededAt = now
			e.DisputedWith = ""
			e.SupersededReason = "unmerge_isolation"
		}
		s.edges[id] = e
	}
	for id, x := range s.promises {
		isolate := mixed(x.Origin)
		if x.Original == v.Account {
			rehome(&x.Origin)
			x.LeaseLockedUntil = time.Time{}
		}
		if isolate && (x.Status == "active" || x.Status == "proposed") {
			if x.Status == "active" {
				x.Status = "superseded"
			} else {
				x.Status = "cancelled"
			}
			x.SupersededReason = "unmerge_isolation"
			x.LeaseLockedUntil = time.Time{}
		}
		s.promises[id] = x
	}
}
