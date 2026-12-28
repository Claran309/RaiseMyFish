package event

import (
	"context"
	"time"
)

// MaxDeliveryAttempts 每次认领先计数，进程崩溃和租约超时也消耗预算。
const MaxDeliveryAttempts = 3

// Delivery 只携带门控需要的投影，原始审计数据不可回读。
type Delivery struct {
	Event        Event
	Owner, Token string
	Reconsider   bool
	Attempts     int
	Dead         bool // 永久失败时由 Finish 在当前租约内终结
}

type Queue interface {
	Enqueue(context.Context, string, Event) error
	Claim(context.Context) (Delivery, error)
	// 非零时间将当前项重新排期一次，不持久化生成文本。
	Finish(context.Context, Delivery, time.Time) error
}

// DomainQueue 支持按指定事件域集合认领与查询到期时间，避免多域消费者互相抢占。
type DomainQueue interface {
	Queue
	ClaimDomains(context.Context, ...Domain) (Delivery, error)
	NextDueDomains(context.Context, ...Domain) (time.Time, error)
}

// SelfQueue 是 M3.5 SelfExperienceIngestor 专用的非对话域（system/account/environment）独立消费端口，
// 独立维护消费状态与租约，绝不抢占或干扰 silence.Gate 对 conversation 事件的消费。
type SelfQueue interface {
	Enqueue(context.Context, string, Event) error
	ClaimSelf(context.Context) (Delivery, error)
	FinishSelf(context.Context, Delivery) error
	Listen(context.Context, chan<- struct{}) error
	NextDueSelf(context.Context) (time.Time, error)
}

type QueuedLog interface {
	Log
	AppendQueued(context.Context, string, Event) (AppendResult, error)
}
