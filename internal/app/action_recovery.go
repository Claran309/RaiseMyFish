package app

import (
	"context"
	"errors"
	"fmt"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
)

func recordActionEvent(ctx context.Context, ingestor event.Ingestor, selfName string, act action.Action) error {
	e, ok := act.AckedEvent(selfName)
	if !ok {
		return action.ErrInvalidTransition
	}
	if _, err := ingestor.Ingest(ctx, e); err != nil {
		return &action.RecordError{ActionID: act.ID, Step: "action-acked", Err: err}
	}
	return nil
}

func (a *App) restoreActions(ctx context.Context) error {
	reconcileCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	reconcileErr := a.reconcileAcked(reconcileCtx)
	cancel()
	if reconcileErr != nil {
		return reconcileErr
	}
	resumed, resumeErr := a.Dispatcher.Resume(ctx)
	var failures []error
	if resumeErr != nil {
		failures = append(failures, fmt.Errorf("恢复发送账本：%w", resumeErr))
	}
	for _, act := range resumed {
		if a.Metrics != nil {
			a.Metrics.IncActionResumed()
		}
		if err := a.restoreAction(ctx, act); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// reconcileAcked 只补写内部账本。场景仍由 actor 按日志水位投影。
func (a *App) reconcileAcked(ctx context.Context) error {
	const batch = 100
	for {
		pending, err := a.Stores.Actions.ListUnsettledAcks(ctx, batch)
		if err != nil {
			return fmt.Errorf("查询待补账确认动作：%w", err)
		}
		var failures []error
		for _, act := range pending {
			if err := a.restoreAction(ctx, act); err != nil {
				failures = append(failures, err)
			}
		}
		if len(pending) < batch || len(failures) > 0 {
			return errors.Join(failures...)
		}
	}
}

func (a *App) restoreAction(ctx context.Context, act action.Action) error {
	if act.Status == action.StatusDead || act.Status == action.StatusRejected {
		if err := a.closeFailedBinding(ctx, act); err != nil {
			return err
		}
	}
	status := attention.StatusClaimed
	switch act.Status {
	case action.StatusAcked:
		a.markInboundActionReplied(ctx, act)
		if err := recordActionEvent(ctx, a.Room, a.Config.Identity.SelfName, act); err != nil {
			return err
		}
		status = attention.StatusCompleted
	case action.StatusUnknown:
		if act.Channel == event.ChannelDM || act.Channel == event.ChannelComment {
			a.markInboundUnknownForWorker(ctx, act.ReplyToEventID, act.ID, "重启恢复时无法确认平台投递结果。", a.Now().UTC())
		}
		status = attention.StatusDead
	case action.StatusDead:
		status = attention.StatusDead
	case action.StatusRejected:
		status = attention.StatusRejected
	case action.StatusRetryWait:
		status = attention.StatusRetryWait
	}
	if act.OpportunityID != "" && a.Stores.Attention != nil {
		err := a.Stores.Attention.MarkOpportunity(ctx, act.OpportunityID, status)
		if err != nil && (!act.Said() || !errors.Is(err, attention.ErrNotFound)) {
			return &action.RecordError{ActionID: act.ID, Step: "reply_opportunity", Err: err}
		}
	}
	return nil
}

func (a *App) markInboundActionReplied(ctx context.Context, act action.Action) {
	if a != nil && act.Said() && (act.Channel == event.ChannelDM || act.Channel == event.ChannelComment) {
		a.markInboundRepliedForWorker(ctx, act.ReplyToEventID, act.ID, a.Now().UTC())
	}
}
