package self

import (
	"context"
	"time"
)

// Billing 只含公开的计费快照，不保留服务端原文或请求信息。
type Billing struct {
	Status    string    `json:"status"`
	Balance   string    `json:"balance"`
	Currency  string    `json:"currency"`
	HTTP402   bool      `json:"http_402"`
	Last402   time.Time `json:"last_402"`
	CheckedAt time.Time `json:"checked_at"`
}

type BalanceProbe interface{ Probe(context.Context) Billing }
