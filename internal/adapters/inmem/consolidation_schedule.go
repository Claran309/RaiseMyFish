package inmem

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	"RaiseMyFish/internal/runtime/jobs"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"
)

type candidate struct {
	key   c.SignalKey
	first int64
	count int
	last  time.Time
	items []string
}

func (s *ShadowStore) ScheduleConsolidation(ctx context.Context, cfg c.Schedule) error {
	if !cfg.L2Enabled || cfg.L3Enabled {
		return nil
	}
	cfg = cfg.Defaults()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	now := s.cognitionNow().UTC()
	busy := map[c.Partition]bool{}
	for _, j := range s.db.jobs {
		if j.Kind == c.ConsolidationKind && (j.Status == jobs.StatusRunning || j.Status == jobs.StatusReady) {
			var r c.Request
			if err := json.Unmarshal(j.Payload, &r); err != nil {
				return err
			}
			busy[r.Partition] = true
		}
	}
	all := map[c.SignalKey]*candidate{}
	get := func(p c.Partition, k c.TriggerKind) *candidate {
		key := c.SignalKey{Partition: p, Trigger: k}
		if all[key] == nil {
			all[key] = &candidate{key: key}
		}
		return all[key]
	}
	for _, e := range s.experiences {
		p := c.Partition{Access: e.Access, Level: "l2"}
		a := s.accounts[e.Original]
		if e.Scope == event.ScopeUserPrivate && (!a.AllowPrivateChannel || a.PersonID != e.PersonID || a.Version != e.BindingVersion) {
			busy[p] = true
		}
		if e.Status != c.Active {
			v := get(p, c.StateTrigger)
			v.items = append(v.items, "e:"+e.ID+":"+string(e.Status))
			continue
		}
		if e.SourceSeq <= s.cursors[p].Seq || e.SourceSeq > s.watermark.SafeSeq {
			continue
		}
		v := get(p, c.ExperienceTrigger)
		if v.first == 0 || v.first > e.SourceSeq {
			v.first = e.SourceSeq
		}
		v.count++
		if t := s.db.eventsByID[e.SourceEventID].OccurredAt; t.After(v.last) {
			v.last = t
		}
	}
	for key, u := range s.views {
		p := c.Partition{Access: u.Access, Level: "l2"}
		k := c.StateTrigger
		if !u.governed && u.Status == c.Active {
			if u.kind != c.OpenIntent || now.Before(u.from) || !u.until.IsZero() && !now.Before(u.until) {
				continue
			}
			k = c.IntentTrigger
		}
		v := get(p, k)
		v.items = append(v.items, fmt.Sprintf("%t:%s:%d:%s", key.IsUnit, key.ID, u.Version, u.Status))
	}
	list := slices.Collect(maps.Values(all))
	slices.SortFunc(list, func(a, b *candidate) int {
		if a.first == 0 && b.first != 0 {
			return 1
		}
		if b.first == 0 && a.first != 0 {
			return -1
		}
		if a.first != b.first {
			return cmp.Compare(a.first, b.first)
		}
		if a.key.Trigger != b.key.Trigger {
			return cmp.Compare(b.key.Trigger, a.key.Trigger)
		}
		return cmp.Compare(fmt.Sprint(a.key), fmt.Sprint(b.key))
	})
	n := 0
	for _, v := range list {
		k := v.key
		if busy[k.Partition] {
			continue
		}
		slices.Sort(v.items)
		signal := fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprint(v.items))))
		if k.Trigger == c.ExperienceTrigger {
			if v.count < cfg.Backlog && v.last.After(now.Add(-cfg.Quiet)) {
				continue
			}
			signal = strconv.FormatInt(v.first, 10)
		}
		next, ok := s.triggers[k].Admit(cfg, k.Trigger, signal, now)
		if !ok {
			continue
		}
		data, err := json.Marshal(c.Request{Partition: k.Partition, RunID: id.New("run"), Trigger: k.Trigger})
		if err != nil {
			return err
		}
		s.db.jobSeq++
		queuedAt := time.Now().UTC()
		j := jobs.Job{ID: fmt.Sprintf("job-%d", s.db.jobSeq), Kind: c.ConsolidationKind, Payload: data, Status: jobs.StatusReady, RunAt: queuedAt, CreatedAt: queuedAt, UpdatedAt: queuedAt}
		s.db.jobs[j.ID] = j
		s.triggers[k] = next
		busy[k.Partition] = true
		n++
		if n == 2 {
			break
		}
	}
	return nil
}
func (s *ShadowStore) finishSignal(x c.ConsolidationCommit) {
	key := c.SignalKey{Partition: x.Partition, Trigger: c.IntentTrigger}
	v := s.triggers[key]
	if x.ExternalProgress() {
		v.IntentChainDepth = 0
		v.ConsecutiveNoops = 0
	} else if x.Trigger == c.IntentTrigger {
		if x.Proposal.Noop {
			v.ConsecutiveNoops++
		} else {
			v.ConsecutiveNoops = 0
		}
	}
	s.triggers[key] = v
}
