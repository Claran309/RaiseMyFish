package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/obs"
)

// WatchStatus 是后台看播的可观测状态。
type WatchStatus struct {
	Enabled             bool                     `json:"enabled"`
	CanStart            bool                     `json:"can_start"`
	RoomID              string                   `json:"room_id,omitempty"`
	AutoStart           bool                     `json:"auto_start"`
	Running             bool                     `json:"running"`
	State               string                   `json:"state"`
	Modalities          string                   `json:"modalities"`
	LastRunAt           *time.Time               `json:"last_run_at,omitempty"`
	LastSuccessAt       *time.Time               `json:"last_success_at,omitempty"`
	LastFailureAt       *time.Time               `json:"last_failure_at,omitempty"`
	NextRunAt           *time.Time               `json:"next_run_at,omitempty"`
	ConsecutiveFailures int                      `json:"consecutive_failures"`
	LastError           string                   `json:"last_error"`
	LastObservationIDs  []string                 `json:"last_observation_ids"`
	VisionState         string                   `json:"vision_state"`
	AudioState          string                   `json:"audio_state"`
	VisionEnabled       bool                     `json:"vision_enabled"`
	AudioEnabled        bool                     `json:"audio_enabled"`
	VisionCanEnable     bool                     `json:"vision_can_enable"`
	AudioCanEnable      bool                     `json:"audio_can_enable"`
	VisionError         string                   `json:"vision_error,omitempty"`
	AudioError          string                   `json:"audio_error,omitempty"`
	LastVisionAt        *time.Time               `json:"last_vision_at,omitempty"`
	LastAudioAt         *time.Time               `json:"last_audio_at,omitempty"`
	LastStreamID        string                   `json:"last_stream_id"`
	LastThreadID        string                   `json:"last_thread_id"`
	RecentObservations  []WatchObservationStatus `json:"recent_observations,omitempty"`
}

// WatchObservationStatus 是状态 API 暴露的最近观察映射，避免 stream/thread 混用。
type WatchObservationStatus struct {
	ID       string    `json:"id"`
	Modality string    `json:"modality"`
	StreamID string    `json:"stream_id"`
	ThreadID string    `json:"thread_id"`
	End      time.Time `json:"end"`
}

type watchRuntime struct {
	mu         sync.RWMutex
	activeGen  uint64
	status     WatchStatus
	modalities *watchModalityControl
}

func (w *watchRuntime) setActiveGenAndUpdate(gen uint64, update func(*WatchStatus)) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.activeGen = gen
	if update != nil {
		update(&w.status)
	}
}

func (w *watchRuntime) updateIfGen(gen uint64, update func(*WatchStatus)) bool {
	if w == nil || update == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.activeGen != gen {
		return false
	}
	update(&w.status)
	return true
}

func newWatchRuntime(status WatchStatus) *watchRuntime {
	if status.State == "" {
		status.State = "starting"
	}
	status.VisionState, status.AudioState = initialModalityStates(status.Modalities)
	return &watchRuntime{status: status}
}

func initialModalityStates(modalities string) (string, string) {
	switch {
	case modalities == "vision+audio":
		return "pending", "pending"
	case modalities == "vision_only":
		return "pending", "disabled"
	case modalities == "audio_only":
		return "disabled", "pending"
	default:
		return "disabled", "disabled"
	}
}

func (w *watchRuntime) snapshot() WatchStatus {
	if w == nil {
		return WatchStatus{State: "disabled"}
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	out := w.status
	out.LastObservationIDs = append([]string(nil), out.LastObservationIDs...)
	out.RecentObservations = append([]WatchObservationStatus(nil), out.RecentObservations...)
	if out.LastRunAt != nil {
		value := *out.LastRunAt
		out.LastRunAt = &value
	}
	if out.LastSuccessAt != nil {
		value := *out.LastSuccessAt
		out.LastSuccessAt = &value
	}
	if out.LastFailureAt != nil {
		value := *out.LastFailureAt
		out.LastFailureAt = &value
	}
	if out.NextRunAt != nil {
		value := *out.NextRunAt
		out.NextRunAt = &value
	}
	if out.LastVisionAt != nil {
		value := *out.LastVisionAt
		out.LastVisionAt = &value
	}
	if out.LastAudioAt != nil {
		value := *out.LastAudioAt
		out.LastAudioAt = &value
	}
	return out
}

// WatchStatus 返回最近一次后台感知状态快照。
func (a *App) WatchStatus() WatchStatus {
	if a == nil || a.watch == nil {
		return WatchStatus{State: "disabled", LastError: "看播未装配"}
	}
	return a.watch.snapshot()
}

func (a *App) startWatchLoop(ctx context.Context) {
	if a == nil || a.watch == nil {
		return
	}
	a.watchCtrlMu.Lock()
	a.watchParentCtx = ctx
	a.watchCtrlMu.Unlock()

	a.setWatchStatus(func(s *WatchStatus) {
		s.CanStart = a.WatchSource != nil
	})
	status := a.watch.snapshot()
	if !status.Enabled || !status.AutoStart {
		a.setWatchStatus(func(s *WatchStatus) {
			s.Running = false
			if !s.Enabled {
				s.State = "disabled"
			} else if a.WatchSource != nil {
				s.State = "stopped"
			}
		})
		return
	}
	if a.WatchSource == nil {
		a.setWatchStatus(func(s *WatchStatus) {
			s.State = "degraded"
			s.Running = false
			if s.LastError == "" {
				s.LastError = "看播源不可用"
			}
		})
		return
	}
	_, _ = a.launchWatchLoop(ctx)
}

// StartWatch 由运维面板显式启动后台看播循环（幂等）。
func (a *App) StartWatch(ctx context.Context, actor, reason string) (WatchStatus, error) {
	if a == nil || a.watch == nil {
		return WatchStatus{State: "disabled"}, errors.New("看播运行时未装配")
	}
	if a.WatchSource == nil {
		st := a.watch.snapshot()
		detail := strings.TrimSpace(st.LastError)
		if detail == "" {
			detail = strings.TrimSpace(st.Modalities)
		}
		if detail == "" {
			detail = "看播未启用或缺少直播间/凭据配置"
		}
		return st, fmt.Errorf("无法启动看播：%s", detail)
	}
	a.watchCtrlMu.Lock()
	parent := a.watchParentCtx
	a.watchCtrlMu.Unlock()
	if parent == nil {
		parent = context.Background()
	}
	if parent.Err() != nil {
		return a.watch.snapshot(), errors.New("服务正在关闭，无法启动看播")
	}
	started, err := a.launchWatchLoop(parent)
	if err != nil {
		return a.watch.snapshot(), err
	}
	if started {
		a.appendControlAudit(ctx, actor, "watch_start", "watch", "started", reason)
	}
	return a.watch.snapshot(), nil
}

// StopWatch 由运维面板显式停止后台看播循环（幂等，不关闭主进程）。
func (a *App) StopWatch(ctx context.Context, actor, reason string) (WatchStatus, error) {
	if a == nil || a.watch == nil {
		return WatchStatus{State: "disabled"}, errors.New("看播运行时未装配")
	}
	a.watchCtrlMu.Lock()
	gen := a.watchGen
	cancel := a.watchCancel
	done := a.watchDone
	a.watchCancel = nil
	a.watchDone = nil
	// 仅在仍属于当前代次时置为 stopped，避免覆盖并发新启动的下一代看播循环。
	a.watch.updateIfGen(gen, func(s *WatchStatus) {
		s.Running = false
		s.NextRunAt = nil
		if a.WatchSource != nil {
			s.State = "stopped"
		} else if !s.Enabled {
			s.State = "disabled"
		}
	})
	a.watchCtrlMu.Unlock()

	if cancel != nil {
		cancel()
		if done != nil {
			select {
			case <-done:
			case <-time.After(2 * time.Second):
			case <-ctx.Done():
			}
		}
		a.appendControlAudit(ctx, actor, "watch_stop", "watch", "stopped", reason)
	}
	return a.watch.snapshot(), nil
}

func (a *App) launchWatchLoop(parent context.Context) (bool, error) {
	a.watchCtrlMu.Lock()
	if a.watchCancel != nil {
		a.watchCtrlMu.Unlock()
		return false, nil
	}
	wCtx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	a.watchGen++
	gen := a.watchGen
	a.watchCancel = cancel
	a.watchDone = done
	a.watch.setActiveGenAndUpdate(gen, func(s *WatchStatus) {
		s.CanStart = true
		s.Running = true
		s.State = s.runningState()
		s.LastError = ""
		s.NextRunAt = nil
	})
	a.watchCtrlMu.Unlock()

	a.background.Add(1)
	go func() {
		defer a.background.Done()
		defer close(done)
		defer func() {
			a.watchCtrlMu.Lock()
			if a.watchGen == gen {
				a.watchCancel = nil
				a.watchDone = nil
				a.watch.updateIfGen(gen, func(s *WatchStatus) {
					s.Running = false
					s.NextRunAt = nil
					if s.State != "disabled" {
						s.State = "stopped"
					}
				})
			}
			a.watchCtrlMu.Unlock()
		}()
		a.runWatchLoop(wCtx, gen)
	}()
	return true, nil
}

func (a *App) appendControlAudit(ctx context.Context, actor, actionName, subject, decision, detail string) {
	if a == nil || a.Stores.Audit == nil {
		return
	}
	if strings.TrimSpace(actor) == "" {
		actor = "operator"
	}
	now := a.Now().UTC()
	_ = a.Stores.Audit.AppendAudit(ctx, obs.AuditEntry{
		ID:       fmt.Sprintf("audit-ctrl-%s-%d", actionName, now.UnixNano()),
		Actor:    actor,
		Action:   actionName,
		Subject:  subject,
		Decision: decision,
		Detail:   strings.TrimSpace(detail),
		At:       now,
	})
}

func (a *App) runWatchLoop(ctx context.Context, gen uint64) {
	interval := time.Duration(a.Config.Watch.IntervalSeconds) * time.Second
	if interval <= 0 {
		interval = 60 * time.Second
	}
	backoff := interval
	var wake <-chan struct{}
	if a.watch.modalities != nil {
		wake = a.watch.modalities.wake
	}
	for {
		if a.watch.snapshot().runningState() == "idle" {
			select {
			case <-ctx.Done():
				return
			case <-wake:
				continue
			}
		}
		runAt := a.Now().UTC()
		if !a.setWatchStatusForGen(gen, func(s *WatchStatus) {
			s.Running = true
			s.State = s.runningState()
			s.NextRunAt = nil
		}) {
			return
		}
		runCtx, cancel := context.WithTimeout(ctx, a.watchTimeout())
		err := a.observeWatchOnceForGen(runCtx, gen)
		cancel()
		finished := a.Now().UTC()
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, errWatchSelectionChanged) {
			continue
		}
		if err != nil {
			backoff *= 2
			if backoff > 10*time.Minute {
				backoff = 10 * time.Minute
			}
			next := finished.Add(backoff)
			if !a.setWatchStatusForGen(gen, func(s *WatchStatus) {
				s.LastRunAt = &runAt
				s.LastFailureAt = &finished
				s.ConsecutiveFailures++
				s.LastError = err.Error()
				s.State = "degraded"
				s.NextRunAt = &next
				if a.watch.modalities == nil {
					s.VisionState = modalityState(a.Config.Watch.VisionEnabled, false)
					s.AudioState = modalityState(a.Config.Watch.AudioEnabled, false)
				} else {
					s.State = s.runningState()
					if s.State == "idle" {
						s.NextRunAt = nil
					}
				}
			}) {
				return
			}
			if a.Metrics != nil {
				a.Metrics.IncWatchFailure()
			}
		} else {
			backoff = interval
			next := finished.Add(interval)
			if !a.setWatchStatusForGen(gen, func(s *WatchStatus) {
				s.LastRunAt = &runAt
				s.LastSuccessAt = &finished
				s.ConsecutiveFailures = 0
				s.LastError = ""
				s.State = s.runningState()
				if s.VisionState == "unavailable" || s.AudioState == "unavailable" {
					s.State = "degraded"
				}
				s.NextRunAt = &next
			}) {
				return
			}
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (a *App) observeWatchOnce(ctx context.Context) error {
	return a.observeWatchOnceForGen(ctx, 0)
}

func (a *App) observeWatchOnceForGen(ctx context.Context, gen uint64) error {
	streamID := watchStreamID(a.Config)
	if streamID == "" {
		return fmt.Errorf("看播缺少直播房间")
	}
	observations := []perception.Observation{}
	var err error
	var request *watchRequest
	if a.watch != nil && a.watch.modalities != nil {
		source, ok := a.WatchSource.(perception.ControlledSource)
		if !ok {
			return errors.New("看播源不支持分路控制")
		}
		request = a.watch.beginObservation(ctx, true, true)
		if request == nil {
			return errWatchSelectionChanged
		}
		defer a.watch.finishObservation(request)
		a.updateWatchObservation(gen, func(s *WatchStatus) {
			if activeWatchContext(request.vision) {
				s.VisionState = "running"
			}
			if activeWatchContext(request.audio) {
				s.AudioState = "running"
			}
		})
		observations, err = source.ObserveSelected(request.ctx, streamID, request.vision, request.audio)
		if request.ctx.Err() != nil && ctx.Err() == nil {
			return errWatchSelectionChanged
		}
	} else if multi, ok := a.WatchSource.(perception.MultiSource); ok {
		observations, err = multi.ObserveAll(ctx, streamID)
	} else if modal, ok := a.WatchSource.(perception.ModalitySource); ok {
		if a.Config.Watch.VisionEnabled {
			value, observeErr := modal.ObserveModality(ctx, streamID, perception.ModalityVideo)
			if observeErr == nil {
				observations = append(observations, value)
			} else {
				err = observeErr
			}
		}
		if a.Config.Watch.AudioEnabled {
			value, observeErr := modal.ObserveModality(ctx, streamID, perception.ModalityAudio)
			if observeErr == nil {
				observations = append(observations, value)
			} else if err == nil {
				err = observeErr
			}
		}
		if len(observations) > 0 {
			err = nil
		}
	} else {
		var value perception.Observation
		value, err = a.WatchSource.Observe(ctx, streamID)
		if err == nil {
			observations = append(observations, value)
		}
	}
	if err != nil && request == nil {
		return err
	}
	if ctx.Err() != nil {
		if request != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
			a.updateWatchObservation(gen, func(s *WatchStatus) {
				if s.VisionEnabled && request.vision != nil && !errors.Is(context.Cause(request.vision), errWatchSelectionChanged) {
					s.VisionState, s.VisionError = "unavailable", "视觉观察超时"
				}
				if s.AudioEnabled && request.audio != nil && !errors.Is(context.Cause(request.audio), errWatchSelectionChanged) {
					s.AudioState, s.AudioError = "unavailable", "ASR 观察超时"
				}
			})
		}
		return ctx.Err()
	}
	if len(observations) == 0 && request == nil {
		return fmt.Errorf("看播没有产生观察")
	}
	ids := make([]string, 0, len(observations))
	refs := make([]WatchObservationStatus, 0, len(observations))
	visionSeen, audioSeen := false, false
	now := a.Now().UTC()
	for _, observation := range observations {
		observation = perception.Normalize(observation)
		saveCtx := ctx
		if request != nil {
			saveCtx = request.branch(observation.Modality)
			if !activeWatchContext(saveCtx) {
				continue
			}
		}
		if observation.Start.IsZero() {
			observation.Start = a.Now().UTC()
		}
		if observation.End.IsZero() {
			observation.End = a.Now().UTC()
		}
		observation.StreamID = streamID
		observation.ThreadID = perception.LiveThreadID(observation.ThreadID)
		if observation.ThreadID == "" {
			observation.ThreadID = perception.LiveThreadID(streamID)
		}
		if a.Stores.Perception != nil {
			if saveErr := a.Stores.Perception.SaveObservation(saveCtx, observation); saveErr != nil {
				if request != nil && !activeWatchContext(saveCtx) && ctx.Err() == nil {
					continue
				}
				return saveErr
			}
		}
		ids = append(ids, observation.ID)
		refs = append(refs, WatchObservationStatus{
			ID: observation.ID, Modality: string(observation.Modality),
			StreamID: observation.StreamID, ThreadID: observation.ThreadID, End: observation.End,
		})
		switch observation.Modality {
		case perception.ModalityVideo, perception.ModalityImage:
			visionSeen = true
		case perception.ModalityAudio:
			audioSeen = true
		}
	}
	update := func(s *WatchStatus) {
		if request != nil {
			kept := refs[:0]
			currentIDs := ids[:0]
			for _, ref := range refs {
				if activeWatchContext(request.branch(perception.Modality(ref.Modality))) {
					kept = append(kept, ref)
					currentIDs = append(currentIDs, ref.ID)
				}
			}
			refs, ids = kept, currentIDs
			visionSeen = visionSeen && activeWatchContext(request.vision)
			audioSeen = audioSeen && activeWatchContext(request.audio)
			setWatchBranchOutcome(&s.VisionState, &s.VisionError, request.vision, visionSeen, err, true)
			setWatchBranchOutcome(&s.AudioState, &s.AudioError, request.audio, audioSeen, err, false)
		} else {
			s.VisionState = modalityState(a.Config.Watch.VisionEnabled, visionSeen)
			s.AudioState = modalityState(a.Config.Watch.AudioEnabled, audioSeen)
		}
		s.LastObservationIDs = ids
		s.RecentObservations = refs
		s.LastStreamID = streamID
		if len(refs) > 0 {
			s.LastThreadID = refs[0].ThreadID
		} else {
			s.LastThreadID = perception.LiveThreadID(streamID)
		}
		if visionSeen {
			value := now
			s.LastVisionAt = &value
		}
		if audioSeen {
			value := now
			s.LastAudioAt = &value
		}
	}
	a.updateWatchObservation(gen, update)
	if request != nil && !visionSeen && !audioSeen {
		if !activeWatchContext(request.vision) && !activeWatchContext(request.audio) {
			return errWatchSelectionChanged
		}
		if err != nil {
			return err
		}
		return errors.New("看播没有产生观察")
	}
	return nil
}

func (a *App) updateWatchObservation(gen uint64, update func(*WatchStatus)) {
	if gen > 0 {
		a.setWatchStatusForGen(gen, update)
	} else {
		a.setWatchStatus(update)
	}
}

func setWatchBranchOutcome(state, detail *string, ctx context.Context, seen bool, runErr error, vision bool) {
	if !activeWatchContext(ctx) {
		return
	}
	*state, *detail = modalityState(true, seen), ""
	if seen {
		return
	}
	*detail = "本轮没有可用观察"
	var failures *perception.ModalityErrors
	if errors.As(runErr, &failures) {
		failure := failures.Audio
		if vision {
			failure = failures.Vision
		}
		if failure != nil {
			*detail = failure.Error()
		}
	} else if runErr != nil {
		*detail = "直播取流、录制失败或超时"
	}
}

func modalityState(enabled, seen bool) string {
	if !enabled {
		return "disabled"
	}
	if seen {
		return "available"
	}
	return "unavailable"
}

func (a *App) watchTimeout() time.Duration {
	base := a.Config.Watch.Seconds
	if base <= 0 {
		base = 12
	}
	vision := a.Config.Watch.VisionTimeoutSeconds
	if vision <= 0 {
		vision = 30
	}
	audio := a.Config.Watch.ASRTimeoutSeconds
	if audio <= 0 {
		audio = 30
	}
	return time.Duration(base+vision+audio+30) * time.Second
}

func (a *App) setWatchStatus(update func(*WatchStatus)) {
	if a == nil || a.watch == nil || update == nil {
		return
	}
	a.watch.mu.Lock()
	defer a.watch.mu.Unlock()
	update(&a.watch.status)
}

func (a *App) setWatchStatusForGen(gen uint64, update func(*WatchStatus)) bool {
	if a == nil || a.watch == nil || update == nil {
		return false
	}
	return a.watch.updateIfGen(gen, update)
}

func watchRunningState(modalities string) string {
	switch {
	case modalities == "disabled" || modalities == "":
		return "degraded"
	case strings.Contains(modalities, "only") || strings.Contains(modalities, "降级"):
		return "degraded"
	default:
		return "running"
	}
}
