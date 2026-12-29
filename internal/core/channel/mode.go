package channel

import (
	"context"
	"errors"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

// RunMode 定义单通道的独立运行模式。
type RunMode string

const (
	// ModeOff 停止该通道采集与新投递。
	ModeOff RunMode = "off"
	// ModeCollectOnly 保留入站采集，禁止自动生成和发送回复。
	ModeCollectOnly RunMode = "collect_only"
	// ModeAutoReply 正常采集并允许自动回复（仍受全局暂停与安全门禁约束）。
	ModeAutoReply RunMode = "auto_reply"
)

// ValidRunMode 校验通道运行模式。
func ValidRunMode(m RunMode) bool {
	switch m {
	case ModeOff, ModeCollectOnly, ModeAutoReply:
		return true
	default:
		return false
	}
}

// ErrModeLocked 表示该通道未配置或被当前运行入口（如房间专用模式）禁止切换运行开关。
var ErrModeLocked = errors.New("通道开关已锁定")

// ErrInvalidChannel 表示通道名称不受独立开关支持。
var ErrInvalidChannel = errors.New("不支持该通道的运行开关")

// ErrInvalidMode 表示通道运行模式无效。
var ErrInvalidMode = errors.New("通道运行模式无效，仅支持 off / collect_only / auto_reply")

// ParseRunMode 规范化解析运行模式字符串。
func ParseRunMode(raw string) (RunMode, error) {
	m := RunMode(strings.ToLower(strings.TrimSpace(raw)))
	if !ValidRunMode(m) {
		return "", ErrInvalidMode
	}
	return m, nil
}

// ManagedChannels 是「账号与通道」页展示并支持独立开关的标准通道顺序。
var ManagedChannels = []event.Channel{
	event.ChannelLive,
	event.ChannelDM,
	event.ChannelComment,
	event.ChannelQQ,
}

// IsManagedChannel 判断通道是否属于受控三态开关范围。
func IsManagedChannel(ch event.Channel) bool {
	switch ch {
	case event.ChannelLive, event.ChannelDM, event.ChannelComment, event.ChannelQQ:
		return true
	default:
		return false
	}
}

// ModeSetting 是持久化保存的单通道运行模式记录。
type ModeSetting struct {
	Channel        event.Channel `json:"channel"`
	Mode           RunMode       `json:"mode"`
	AutoReplySince *time.Time    `json:"auto_reply_since,omitempty"`
	Revision       int64         `json:"revision,omitempty"`
	UpdatedBy      string        `json:"updated_by,omitempty"`
	Reason         string        `json:"reason,omitempty"`
	UpdatedAt      time.Time     `json:"updated_at"`
}

// ModeStore 负责跨重启保存和读取各通道独立运行模式。
type ModeStore interface {
	ListChannelModes(ctx context.Context) ([]ModeSetting, error)
	SaveChannelMode(ctx context.Context, setting ModeSetting) error
}
