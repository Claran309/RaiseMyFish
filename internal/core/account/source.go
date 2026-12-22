package account

import (
	"context"
	"time"
)

type Part int

const (
	Nav Part = iota
	Member
	Statistics
	Relation
	LiveRoom
)

// SelfAccountSource 每次只访问一个端点，重载仅检查本地凭据。由同一轮询循环串行调用。
type SelfAccountSource interface {
	Read(context.Context, Part) (Observation, error)
	ReloadChanged() bool
}

// Observation 资料为单字段摘要，空串表示未采集。平台错误仅返回数字码。
type Observation struct {
	Code                int
	Face, Uname, Sign   string
	Follower, Following int64
	DynamicCount        *int64
	LiveStatus          int
	Title               string
	LiveTime            time.Time
}

// LiveFeed 与弹幕输入分离，仅接收本房间的开播和下播状态。
type LiveFeed interface {
	WSConnected() bool
	LiveUpdates() <-chan int
}
