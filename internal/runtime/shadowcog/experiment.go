package shadowcog

import (
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/id"
	"context"
	"errors"
	"time"
)

// 每次物理尝试单独预占，失败、超时或调用方取消也必须完成结算。
type ExperimentMeter struct {
	Store         c.ExperimentStore
	Phase, RunTag string
}

func (m ExperimentMeter) Call(ctx context.Context, purpose string, est c.Amount, call func(context.Context) (c.Usage, error)) (c.Usage, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	key := id.New("attempt")
	q := c.Experiment{ID: key, AttemptID: key, RunTag: m.RunTag, Purpose: purpose, Phase: m.Phase, Estimate: est, ExpiresAt: time.Now().Add(time.Minute)}
	if err := m.Store.ReserveExperiment(ctx, q); err != nil {
		return c.Usage{}, err
	}
	if err := m.Store.StartExperiment(ctx, key); err != nil {
		return c.Usage{}, err
	}
	u, err := call(ctx)
	if !u.Valid() || u.Prompt+u.Completion == 0 || u.Cost <= 0 || u.Unknown {
		u = c.Usage{Unknown: true, Failed: u.Failed, Cost: est.Cost}
	}
	if err != nil {
		u.Failed = true
	}
	clean, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	settle := m.Store.SettleExperiment(clean, key, u)
	if u.Unknown || u.Failed {
		return u, errors.Join(c.ErrRejected, err, settle)
	}
	return u, settle
}
