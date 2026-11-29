// Package sender 只保留平台发送协议 DTO；认知层动作由 internal/core/action 负责。
package sender

import (
	"errors"
	"regexp"
	"time"
)

// Kind 是协议层错误类别。
type Kind string

const (
	KindInput     Kind = "input"
	KindRetry     Kind = "retry"
	KindDead      Kind = "dead"
	KindSkipped   Kind = "skipped"
	KindAuth      Kind = "auth"
	KindUncertain Kind = "uncertain"
)

// Error 是可安全记录的发送错误；Cause 不进入日志。
type Error struct {
	Kind    Kind
	RetryAt time.Time
	Cause   error `json:"-"`
}

func (e *Error) Error() string {
	kind := e.Kind
	switch kind {
	case KindInput, KindRetry, KindDead, KindSkipped, KindAuth, KindUncertain:
	default:
		kind = KindInput
	}
	return "平台发送失败（" + string(kind) + "）"
}

func (e *Error) Unwrap() error   { return e.Cause }
func (e *Error) ErrKind() string { return string(e.Kind) }

// Attempt 是一次不可变投递尝试。
type Attempt struct {
	ID        string
	EventID   string
	ActorID   string
	RoomID    string
	Text      string
	ReplyMID  string `gorm:"-" json:"-"`
	ReplyName string `gorm:"-" json:"-"`
	Nonce     string
	MsgID     string
}

// Permit 是一次 POST 的短时授权。
type Permit struct {
	AttemptID string    `json:"attempt_id"`
	RequestID string    `json:"request_id"`
	Nonce     string    `json:"nonce"`
	ExpiresAt time.Time `json:"expires_at"`
}

// Verdict 是平台结果。
type Verdict struct {
	Outcome   string `json:"outcome"`
	MsgID     string `json:"msg_id"`
	Verified  bool   `json:"verified"`
	ErrorKind string `json:"error_kind"`
	Evidence  string `json:"evidence"`
	Origin    string `json:"-"`
}

const (
	StateReady     = "ready"
	StateArmed     = "armed"
	StateAccepted  = "accepted"
	StateUnknown   = "unknown"
	StateRejected  = "rejected"
	StateNotPosted = "not_posted"
)

const (
	OutcomeAccepted  = "accepted"
	OutcomeRejected  = "rejected"
	OutcomeUnknown   = "unknown"
	OutcomeNotPosted = "not_posted"
)

const (
	OriginPost   = "post"
	OriginVerify = "verify"
)

var positiveID = regexp.MustCompile(`^[1-9][0-9]{0,127}$`)
var stableID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// ValidActor 校验平台数字身份。
func ValidActor(id string) bool { return positiveID.MatchString(id) }

// SafeCode 判断错误分类能否安全进入持久状态。
func SafeCode(code string) bool {
	switch code {
	case "", "auth", "credentials", "invalid", "rate_limit", "content", "unavailable", "protocol", "network", "timeout", "cancelled", "eof", "permit", "unconfirmed", "preflight", "rate_wait", "duplicate_window", "unknown_manual":
		return true
	}
	return false
}

// Validate 校验平台回执结构。
func (v Verdict) Validate() error {
	if v.Origin != OriginPost && v.Origin != OriginVerify {
		return &Error{Kind: KindInput}
	}
	switch v.Outcome {
	case OutcomeAccepted, OutcomeRejected, OutcomeUnknown, OutcomeNotPosted:
	default:
		return &Error{Kind: KindInput}
	}
	if v.Verified {
		if (v.Origin == OriginPost && v.Evidence != "receipt_id") ||
			(v.Origin == OriginVerify && v.Evidence != "history_id" && v.Evidence != "history_nonce") {
			return &Error{Kind: KindInput}
		}
		if v.Outcome != OutcomeAccepted || !stableID.MatchString(v.MsgID) || v.MsgID == "0" {
			return &Error{Kind: KindInput}
		}
	} else if v.Evidence != "" && v.Evidence != "none" {
		return &Error{Kind: KindInput}
	}
	if v.MsgID != "" && !stableID.MatchString(v.MsgID) {
		return &Error{Kind: KindInput}
	}
	if !SafeCode(v.ErrorKind) {
		return errors.New("发送错误分类无效")
	}
	return nil
}
