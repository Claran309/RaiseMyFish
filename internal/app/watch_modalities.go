package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/core/perception"
)

type watchModalityControl struct {
	store       perception.ModalityPreferences
	writeMu     sync.Mutex
	active      map[*watchRequest]struct{} // 由 watchRuntime.mu 保护
	visionSince time.Time
	audioSince  time.Time
	wake        chan struct{}
}

type watchRequest struct {
	ctx          context.Context
	cancel       context.CancelFunc
	vision       context.Context
	cancelVision context.CancelCauseFunc
	audio        context.Context
	cancelAudio  context.CancelCauseFunc
}

func watchModalityReasons(cfg config.Config, status WatchStatus) (vision, audio string) {
	if !cfg.Watch.Enabled || !status.CanStart {
		return status.LastError, status.LastError
	}
	if !cfg.Watch.VisionEnabled {
		vision = "当前启动配置关闭了视觉"
	} else if status.VisionState != "pending" {
		vision = "视觉依赖或模型配置不可用"
	}
	if !cfg.Watch.AudioEnabled {
		audio = "当前启动配置关闭了 ASR"
	} else if strings.TrimSpace(cfg.Watch.ASREndpoint) == "" {
		audio = "尚未配置 ASR 服务地址"
	} else if status.AudioState != "pending" {
		audio = "音轨提取或 ASR 配置不可用"
	}
	return
}

// configureModalities 在看播循环及 HTTP 服务启动前应用已保存的偏好。
// 启动配置仍决定本实例能否使用该路，例如 -NoVision/-NoASR。
func (w *watchRuntime) configureModalities(ctx context.Context, store perception.ModalityPreferences, visionReason, audioReason string) error {
	w.modalities = &watchModalityControl{store: store, active: make(map[*watchRequest]struct{}), wake: make(chan struct{}, 1)}
	s := &w.status
	s.VisionCanEnable = s.VisionState == "pending"
	s.AudioCanEnable = s.AudioState == "pending"
	s.VisionEnabled = s.VisionCanEnable
	s.AudioEnabled = s.AudioCanEnable
	if store != nil && (s.VisionCanEnable || s.AudioCanEnable) {
		prefs, err := store.LoadWatchPreferences(ctx)
		if err != nil {
			return fmt.Errorf("载入看播分路偏好：%w", err)
		}
		if enabled, ok := prefs[perception.ModalityVideo]; ok {
			s.VisionEnabled = s.VisionCanEnable && enabled
		}
		if enabled, ok := prefs[perception.ModalityAudio]; ok {
			s.AudioEnabled = s.AudioCanEnable && enabled
		}
	}
	if !s.VisionEnabled {
		s.VisionState, s.VisionError = "disabled", visionReason
	}
	if !s.AudioEnabled {
		s.AudioState, s.AudioError = "disabled", audioReason
	}
	s.refreshModalities()
	return nil
}

func (s *WatchStatus) refreshModalities() {
	switch {
	case s.VisionEnabled && s.AudioEnabled:
		s.Modalities = "vision+audio"
	case s.VisionEnabled:
		s.Modalities = "vision_only"
	case s.AudioEnabled:
		s.Modalities = "audio_only"
	default:
		s.Modalities = "disabled"
	}
}

func (s WatchStatus) runningState() string {
	if s.VisionCanEnable || s.AudioCanEnable {
		switch {
		case !s.VisionEnabled && !s.AudioEnabled:
			return "idle"
		case s.VisionState == "unavailable" || s.AudioState == "unavailable":
			return "degraded"
		default:
			return "running"
		}
	}
	return watchRunningState(s.Modalities)
}

// SetWatchModality 保存并即时应用看播分路偏好。
func (a *App) SetWatchModality(ctx context.Context, name string, enabled bool) error {
	if a == nil || a.watch == nil || a.watch.modalities == nil {
		return perception.ErrWatchModalityUnavailable
	}
	w := a.watch
	control := w.modalities
	modality := perception.ModalityVideo
	switch name {
	case "vision":
	case "asr":
		modality = perception.ModalityAudio
	default:
		return fmt.Errorf("%w：%s", perception.ErrWatchModalityUnavailable, name)
	}
	control.writeMu.Lock()
	defer control.writeMu.Unlock()
	status := w.snapshot()
	canEnable, current, detail := status.VisionCanEnable, status.VisionEnabled, status.VisionError
	if modality == perception.ModalityAudio {
		canEnable, current, detail = status.AudioCanEnable, status.AudioEnabled, status.AudioError
	}
	if !canEnable {
		return fmt.Errorf("%w：%s", perception.ErrWatchModalityUnavailable, detail)
	}
	if enabled == current {
		return nil
	}
	if control.store != nil {
		if err := control.store.SaveWatchPreference(ctx, modality, enabled); err != nil {
			return fmt.Errorf("保存看播分路偏好：%w", err)
		}
	}

	w.mu.Lock()
	state := "disabled"
	if enabled {
		state = "pending"
	}
	s := &w.status
	if modality == perception.ModalityVideo {
		s.VisionEnabled, s.VisionState, s.VisionError = enabled, state, ""
		if enabled {
			control.visionSince = a.Now().UTC()
		}
	} else {
		s.AudioEnabled, s.AudioState, s.AudioError = enabled, state, ""
		if enabled {
			control.audioSince = a.Now().UTC()
		}
	}
	if !enabled {
		for request := range control.active {
			request.disable(modality)
		}
		refs := s.RecentObservations[:0]
		ids := s.LastObservationIDs[:0]
		for _, ref := range s.RecentObservations {
			if watchModality(perception.Modality(ref.Modality)) != modality {
				refs = append(refs, ref)
				ids = append(ids, ref.ID)
			}
		}
		s.RecentObservations, s.LastObservationIDs = refs, ids
	}
	s.refreshModalities()
	if s.Running {
		s.State = s.runningState()
		s.NextRunAt = nil
	}
	w.mu.Unlock()
	select {
	case control.wake <- struct{}{}:
	default:
	}
	decision := "disabled"
	if enabled {
		decision = "enabled"
	}
	auditCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	a.appendControlAudit(auditCtx, "operator", "watch_modality", name, decision, "")
	return nil
}

func (w *watchRuntime) beginObservation(ctx context.Context, vision, audio bool) *watchRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	doVision, doAudio := vision && w.status.VisionEnabled, audio && w.status.AudioEnabled
	if !doVision && !doAudio {
		return nil
	}
	request := &watchRequest{}
	request.ctx, request.cancel = context.WithCancel(ctx)
	if doVision {
		request.vision, request.cancelVision = context.WithCancelCause(request.ctx)
	}
	if doAudio {
		request.audio, request.cancelAudio = context.WithCancelCause(request.ctx)
	}
	w.modalities.active[request] = struct{}{}
	return request
}

func (w *watchRuntime) finishObservation(request *watchRequest) {
	w.mu.Lock()
	delete(w.modalities.active, request)
	request.cancel()
	w.mu.Unlock()
}

func (r *watchRequest) disable(modality perception.Modality) {
	if modality == perception.ModalityVideo && r.cancelVision != nil {
		r.cancelVision(errWatchSelectionChanged)
	}
	if modality == perception.ModalityAudio && r.cancelAudio != nil {
		r.cancelAudio(errWatchSelectionChanged)
	}
	if !activeWatchContext(r.vision) && !activeWatchContext(r.audio) {
		r.cancel()
	}
}

func (r *watchRequest) branch(modality perception.Modality) context.Context {
	switch watchModality(modality) {
	case perception.ModalityVideo:
		return r.vision
	case perception.ModalityAudio:
		return r.audio
	default:
		return nil
	}
}

func watchModality(modality perception.Modality) perception.Modality {
	if modality == perception.ModalityImage {
		return perception.ModalityVideo
	}
	return modality
}

func activeWatchContext(ctx context.Context) bool { return ctx != nil && ctx.Err() == nil }

var errWatchSelectionChanged = errors.New("看播分路已切换")

// watchPerceptionReader 隐藏已停用分路的看播摘要，原始历史仍由存储保留。
type watchPerceptionReader struct {
	perception.Store
	runtime *watchRuntime
}

func (s watchPerceptionReader) RecentObservations(ctx context.Context, thread string, since time.Time, limit int) ([]perception.Observation, error) {
	observations, err := s.Store.RecentObservations(ctx, thread, since, limit)
	return s.visible(observations), err
}

func (s watchPerceptionReader) PublicVisualObservations(ctx context.Context, query perception.VisualQuery) ([]perception.Observation, error) {
	observations, err := s.Store.PublicVisualObservations(ctx, query)
	return s.visible(observations), err
}

func (s watchPerceptionReader) visible(observations []perception.Observation) []perception.Observation {
	s.runtime.mu.RLock()
	defer s.runtime.mu.RUnlock()
	status := s.runtime.status
	control := s.runtime.modalities
	visible := observations[:0]
	for _, observation := range observations {
		if strings.HasPrefix(observation.ThreadID, "live:") && observation.Source == "watch" {
			modality := watchModality(observation.Modality)
			if modality == perception.ModalityVideo && (!status.VisionEnabled || observation.Start.Before(control.visionSince)) ||
				modality == perception.ModalityAudio && (!status.AudioEnabled || observation.Start.Before(control.audioSince)) {
				continue
			}
		}
		visible = append(visible, observation)
	}
	return visible
}
