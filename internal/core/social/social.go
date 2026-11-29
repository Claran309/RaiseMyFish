// Package social 定义房间层面的社会观察，不把围观意见写成用户事实。
package social

import (
	"context"
	"sort"
	"strings"
	"time"
)

// Observation 是对某个实体在某个话题上的群体观点分布。
type Observation struct {
	ID             string    `json:"id"`
	ThreadID       string    `json:"thread_id"`
	Topic          string    `json:"topic"`
	EntityID       string    `json:"entity_id"`
	EntityName     string    `json:"entity_name"`
	Stance         string    `json:"stance"`
	Summary        string    `json:"summary"`
	Confidence     float64   `json:"confidence"`
	SampleCount    int       `json:"sample_count"`
	WindowStart    time.Time `json:"window_start"`
	WindowEnd      time.Time `json:"window_end"`
	SourceEventIDs []string  `json:"source_event_ids"`
}

// Merge 把新样本并入同一窗口的观察；不产生用户事实。
func Merge(all []Observation, next Observation, window time.Duration) []Observation {
	if window <= 0 {
		window = 30 * time.Minute
	}
	next.Topic = strings.TrimSpace(next.Topic)
	next.Stance = strings.TrimSpace(next.Stance)
	next.Summary = strings.TrimSpace(next.Summary)
	if next.SampleCount <= 0 {
		next.SampleCount = 1
	}
	if next.Confidence <= 0 {
		next.Confidence = 0.3
	}
	if next.Confidence > 1 {
		next.Confidence = 1
	}
	for i := range all {
		o := &all[i]
		if o.ThreadID != next.ThreadID || o.EntityID != next.EntityID || o.Topic != next.Topic || o.Stance != next.Stance {
			continue
		}
		if next.WindowStart.Sub(o.WindowEnd) > window {
			continue
		}
		o.SampleCount += next.SampleCount
		o.WindowStart = earliest(o.WindowStart, next.WindowStart)
		o.WindowEnd = latest(o.WindowEnd, next.WindowEnd)
		o.Confidence = 1 - (1-o.Confidence)*(1-next.Confidence)
		for _, id := range next.SourceEventIDs {
			if !contains(o.SourceEventIDs, id) {
				o.SourceEventIDs = append(o.SourceEventIDs, id)
			}
		}
		if next.Summary != "" {
			o.Summary = next.Summary
		}
		return all
	}
	all = append(all, next)
	sort.Slice(all, func(i, j int) bool {
		if all[i].EntityID != all[j].EntityID {
			return all[i].EntityID < all[j].EntityID
		}
		return all[i].WindowEnd.Before(all[j].WindowEnd)
	})
	return all
}

func earliest(a, b time.Time) time.Time {
	if a.IsZero() || (!b.IsZero() && b.Before(a)) {
		return b
	}
	return a
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func contains(values []string, target string) bool {
	for _, v := range values {
		if v == target {
			return true
		}
	}
	return false
}

// Store 保存社会观察。
type Store interface {
	RecentObservations(context.Context, string, time.Time, int) ([]Observation, error)
	SaveObservations(context.Context, []Observation) error
}
