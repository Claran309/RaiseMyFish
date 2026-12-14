package app

import (
	"context"
	"errors"
	"time"

	"RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/runtime/shadowcog"
)

func (a *App) startConsolidation(ctx context.Context) error {
	cfg := a.Config.ShadowMemory
	var store *postgres.ShadowStore
	if events, ok := a.Stores.Events.(*postgres.EventStore); ok {
		store = events.Shadow()
	}
	if a.Web != nil {
		a.Web.MountConsolidation(func(ctx context.Context) (cognition.ConsolidationStats, error) {
			if store == nil {
				return cognition.ConsolidationStats{}, nil
			}
			stats, err := store.ConsolidationStatus(ctx)
			stats.Enabled = cfg.ConsolidationEnabled && cfg.Enabled && cfg.L2Enabled
			return stats, err
		})
	}
	if !cfg.ConsolidationEnabled || !cfg.L2Enabled {
		return nil
	}
	if !cfg.Enabled || store == nil {
		return errors.New("巩固依赖 PostgreSQL 影子消费")
	}
	runner := shadowcog.NewConsolidationRunner(store, shadowcog.MockReasoner{})
	runner.L2Only = true
	runner.Limits.Page = cfg.BatchSize
	a.background.Add(1)
	go func() {
		defer a.background.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				cycle, cancel := context.WithTimeout(ctx, 40*time.Second)
				err := store.RecoverExpiredReservations(cycle, time.Now().UTC())
				if err == nil {
					err = store.ScheduleConsolidation(cycle, cfg.Schedule())
				}
				if err == nil {
					err = runner.Step(cycle)
				}
				cancel()
				if err != nil && a.Metrics != nil {
					a.Metrics.IncFailed()
				}
			}
		}
	}()
	return nil
}
