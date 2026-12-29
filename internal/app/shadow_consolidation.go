package app

import (
	"context"
	"errors"

	"RaiseMyFish/internal/adapters/postgres"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/cognition"
)

// 真实巩固模型尚未接入，禁止生产调度或领取任何巩固任务。
func checkConsolidation(cfg configv2.ShadowMemory) error {
	if cfg.ConsolidationEnabled && cfg.L2Enabled {
		return errors.New("未配置真实巩固 Reasoner，请关闭 shadow_memory.consolidation_enabled")
	}
	return nil
}

func (a *App) startConsolidation(_ context.Context) error {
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
			stats.Enabled = false
			return stats, err
		})
	}
	return checkConsolidation(cfg)
}
