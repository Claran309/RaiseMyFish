package live

import (
	"context"

	"RaiseMyFish/internal/sender"
)

// Session 是一个已 prepare、尚未 commit 的发送会话。
type Session interface {
	Post(context.Context, sender.Permit) (sender.Verdict, error)
	Close() error
}

// Transport 是直播协议传输端口。
type Transport interface {
	Open(context.Context, sender.Attempt) (Session, error)
	Verify(context.Context, sender.Attempt) (sender.Verdict, error)
}
