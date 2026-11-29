// Package perception 定义文本与多模态观察，不把原始媒体直接塞给模型。
package perception

import (
	"context"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

// Modality 是观察模态。
type Modality string

const (
	ModalityText  Modality = "text"
	ModalityImage Modality = "image"
	ModalityAudio Modality = "audio"
	ModalityVideo Modality = "video"
)

// Observation 是感知缓冲层的一条结构化观察。
type Observation struct {
	ID         string      `json:"id"`
	Source     string      `json:"source"`
	Modality   Modality    `json:"modality"`
	StreamID   string      `json:"stream_id"`
	ThreadID   string      `json:"thread_id"`
	Start      time.Time   `json:"start"`
	End        time.Time   `json:"end"`
	Summary    string      `json:"summary"`
	Entities   []string    `json:"entities"`
	OCRText    string      `json:"ocr_text"`
	ASRText    string      `json:"asr_text"`
	Confidence float64     `json:"confidence"`
	Salience   float64     `json:"salience"`
	MediaRef   string      `json:"media_ref"`
	Scope      event.Scope `json:"scope"`
	OwnerID    string      `json:"owner_id"`
}

// PublicVisualFor 判断观察是否是当前直播线程可公开使用的视觉证据。
func (o Observation) PublicVisualFor(threadID string) bool {
	return threadID != "" && o.ThreadID == threadID &&
		(o.Scope == event.ScopePublic || o.Scope == event.ScopeRoom) &&
		(o.Modality == ModalityVideo || o.Modality == ModalityImage)
}

// LiveThreadID 把平台直播流/房间标识映射为场景线程键。
// 已经是 live:<room> 的输入保持不变。
func LiveThreadID(streamID string) string {
	streamID = strings.TrimSpace(streamID)
	if streamID == "" {
		return ""
	}
	if strings.HasPrefix(streamID, "live:") {
		return streamID
	}
	return "live:" + streamID
}

// LiveStreamID 从场景线程键取平台房间标识；非 live 线程返回空。
func LiveStreamID(threadID string) string {
	threadID = strings.TrimSpace(threadID)
	if !strings.HasPrefix(threadID, "live:") {
		return ""
	}
	return strings.TrimPrefix(threadID, "live:")
}

// Normalize 裁剪观察中的空白并限制置信度。
func Normalize(o Observation) Observation {
	o.Source = strings.TrimSpace(o.Source)
	o.StreamID = strings.TrimSpace(o.StreamID)
	o.ThreadID = strings.TrimSpace(o.ThreadID)
	o.Summary = strings.TrimSpace(o.Summary)
	o.OCRText = strings.TrimSpace(o.OCRText)
	o.ASRText = strings.TrimSpace(o.ASRText)
	o.MediaRef = strings.TrimSpace(o.MediaRef)
	o.OwnerID = strings.TrimSpace(o.OwnerID)
	if o.Scope == "" {
		o.Scope = event.ScopeRoom
	}
	o.Confidence = clamp01(o.Confidence)
	o.Salience = clamp01(o.Salience)
	if o.Modality == "" {
		o.Modality = ModalityText
	}
	return o
}

// Admit 只让达到显著性阈值的观察进入 Scene。
func Admit(o Observation, minSalience float64) bool {
	o = Normalize(o)
	return o.ThreadID != "" && o.Summary != "" && o.Salience >= minSalience
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// Source 是媒体感知端口；实现可以失败并让文本模式降级。
type Source interface {
	Observe(context.Context, string) (Observation, error)
}

// ModalitySource 是可按视觉/音频分路执行的感知端口。
type ModalitySource interface {
	ObserveModality(context.Context, string, Modality) (Observation, error)
}

// MultiSource 在一次录制中返回分模态观察，便于后台感知分别记账。
type MultiSource interface {
	ObserveAll(context.Context, string) ([]Observation, error)
}

// Store 持久化感知摘要；媒体文件只通过 media_ref 间接引用。
type Store interface {
	SaveObservation(context.Context, Observation) error
	RecentObservations(context.Context, string, time.Time, int) ([]Observation, error)
	PublicVisualObservations(context.Context, VisualQuery) ([]Observation, error)
}

// VisualQuery 仅检索一个线程的可公开视觉证据，可按原始观察 ID 精确定位。
type VisualQuery struct {
	ThreadID string
	ID       string
	Since    time.Time
	Until    time.Time
	Limit    int
}
