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

type QueuedLog interface {
	Log
	AppendQueued(context.Context, string, Event) (AppendResult, error)
}
