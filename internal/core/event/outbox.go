package event

import (
	"context"
	"time"
)

// Delivery 只携带门控需要的投影，原始审计数据不可回读。
type Delivery struct {
	Event        Event
	Owner, Token string
	Reconsider   bool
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
