package app

import (
	"RaiseMyFish/internal/adapters/llm"
	"RaiseMyFish/internal/runtime/shadowcog"
	"context"
	"errors"
	"time"

	"RaiseMyFish/internal/adapters/postgres"
	configv2 "RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/cognition"
)

func consolidationClient(cfg configv2.Config) (*llm.ReflectionClient, error) {
	v := cfg.ShadowMemory
	if !cfg.EffectiveShadowMemoryEnabled() || !v.ConsolidationEnabled || !v.L2Enabled {
		return nil, nil
	}
	if !cfg.LLM.Enabled {
		return nil, errors.New("巩固 Reasoner 需要启用主模型")
	}
	client, err := llm.NewMainReflection(llm.ReflectionOptions{OpenAIOptions: llm.OpenAIOptions{
		BaseURL: cfg.LLM.BaseURL, Model: cfg.LLM.Model, APIKey: cfg.LLMKey(), Timeout: min(25*time.Second, time.Duration(cfg.LLM.TimeoutSeconds)*time.Second)},
		Thinking: "omit", InputMicros: 2, OutputMicros: 8})
	if err != nil {
		return nil, errors.New("巩固 Reasoner 主模型配置无效")
	}
	return client, nil
}

func checkConsolidation(cfg configv2.Config) error {
	_, err := consolidationClient(cfg)
	return err
}

func (a *App) startConsolidation(ctx context.Context) error {
	client, err := consolidationClient(a.Config)
	if err != nil {
		return err
	}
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
			stats.Enabled = client != nil
			return stats, err
		})
	}
	if store == nil || client == nil {
		return nil
	}
	runner := shadowcog.NewConsolidationRunner(store, client)
	runner.L2Only = true
	schedule := a.Config.ShadowMemory.Schedule()
	a.background.Add(1)
	go func() {
		defer a.background.Done()
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for ctx.Err() == nil {
			op, cancel := context.WithTimeout(ctx, 5*time.Second)
			scheduleErr := store.ScheduleConsolidation(op, schedule)
			cancel()
			stepErr := runner.Step(ctx)
			if (scheduleErr != nil || stepErr != nil) && ctx.Err() == nil && a.Metrics != nil {
				a.Metrics.IncFailed()
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	return nil
}
