// Package channel 定义统一通道端口；适配器负责平台协议，不承载认知决策。
package channel

import (
	"context"
	"errors"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
)

// Health 是通道健康快照。
type Health struct {
	OK          bool      `json:"ok"`
	Running     bool      `json:"running"`
	Offline     bool      `json:"offline"`
	LastEventAt time.Time `json:"last_event_at"`
	LastError   string    `json:"last_error"`
	Reconnects  int       `json:"reconnects"`
}

// Channel 是采集 + 发送的统一端口。
type Channel interface {
	Name() event.Channel
	Start(context.Context, event.Ingestor) error
	Send(context.Context, action.Action) (action.Receipt, error)
	Verify(context.Context, action.Action) (action.Receipt, error)
	Health() Health
	Close() error
}

// ErrDisabled 表示通道未启用或缺少凭据。
var ErrDisabled = errors.New("通道未启用")
