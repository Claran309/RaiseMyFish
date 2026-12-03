package context

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/core/id"
)

// InjectionKind 是临时注入的语义类别。
type InjectionKind string

const (
	InjectionKindTone        InjectionKind = "tone"
	InjectionKindInstruction InjectionKind = "instruction"
	InjectionKindSituation   InjectionKind = "situation"
)

// Valid 判断临时注入类别是否合法。
func (k InjectionKind) Valid() bool {
	switch k {
	case InjectionKindTone, InjectionKindInstruction, InjectionKindSituation:
		return true
	default:
		return false
	}
}

// Label 返回适合模型与界面展示的中文类别名。
func (k InjectionKind) Label() string {
	switch k {
	case InjectionKindTone:
		return "临时语气"
	case InjectionKindInstruction:
		return "临时指令"
	case InjectionKindSituation:
		return "临时情境"
	default:
		return string(k)
	}
}

// TemporaryInjection 是主人下发、绑定单一场景线程且带有效期的临时注入。
// 原文只用于同线程的有效期和历史回查，不进入跨场景记忆提炼或共享自述。
type TemporaryInjection struct {
	ID        string        `json:"id"`
	ThreadID  string        `json:"thread_id"`
	Kind      InjectionKind `json:"kind"`
	Content   string        `json:"content"`
	Actor     string        `json:"actor"`
	CreatedAt time.Time     `json:"created_at"`
	UpdatedAt time.Time     `json:"updated_at"`
	ExpiresAt time.Time     `json:"expires_at"`
	RevokedAt *time.Time    `json:"revoked_at,omitempty"`
}

// ActiveAt 判断注入在指定时刻是否生效中。
func (t TemporaryInjection) ActiveAt(now time.Time) bool {
	if t.RevokedAt != nil {
		return false
	}
	if t.ExpiresAt.IsZero() {
		return false
	}
	return !now.Before(injectionStart(t)) && now.Before(t.ExpiresAt)
}

// StatusAt 返回当前状态：active / pending / expired / revoked。
func (t TemporaryInjection) StatusAt(now time.Time) string {
	if t.RevokedAt != nil {
		return "revoked"
	}
	if t.ExpiresAt.IsZero() || !now.Before(t.ExpiresAt) {
		return "expired"
	}
	if now.Before(injectionStart(t)) {
		return "pending"
	}
	return "active"
}

func injectionStart(t TemporaryInjection) time.Time {
	if t.UpdatedAt.IsZero() {
		return t.CreatedAt
	}
	return t.UpdatedAt
}

// InjectionVersion 记录一段已经结束的场景事实，区间为 [StartedAt, EndedAt)。
type InjectionVersion struct {
	InjectionID string        `json:"injection_id"`
	ThreadID    string        `json:"thread_id"`
	Kind        InjectionKind `json:"kind"`
	Content     string        `json:"content"`
	StartedAt   time.Time     `json:"started_at"`
	EndedAt     time.Time     `json:"ended_at"`
	EndReason   string        `json:"end_reason"`
}

// ClosedVersion 生成一次有效状态的时段，先到期时保留原截止时间。
func (t TemporaryInjection) ClosedVersion(until time.Time, reason string) (InjectionVersion, bool) {
	if !t.ExpiresAt.After(until) {
		until, reason = t.ExpiresAt, "expired"
	}
	start := injectionStart(t)
	if start.IsZero() || !until.After(start) {
		return InjectionVersion{}, false
	}
	return InjectionVersion{
		InjectionID: t.ID, ThreadID: t.ThreadID, Kind: t.Kind, Content: t.Content,
		StartedAt: start, EndedAt: until, EndReason: reason,
	}, true
}

// Normalize 规范化并校验临时注入；强制显式指定目标场景与未来有效期。
func (t TemporaryInjection) Normalize(now time.Time) (TemporaryInjection, error) {
	t.ID = strings.TrimSpace(t.ID)
	if t.ID == "" {
		t.ID = id.New("inj")
	}
	t.ThreadID = strings.TrimSpace(t.ThreadID)
	if t.ThreadID == "" {
		return TemporaryInjection{}, errors.New("临时注入必须显式选择适用房间或会话")
	}
	if t.ThreadID == "*" || strings.EqualFold(t.ThreadID, "all") {
		return TemporaryInjection{}, errors.New("临时注入不允许全局通配，请指定具体房间或会话")
	}
	t.Kind = InjectionKind(strings.TrimSpace(string(t.Kind)))
	if !t.Kind.Valid() {
		return TemporaryInjection{}, fmt.Errorf("临时注入类别无效：%q", t.Kind)
	}
	t.Content = strings.TrimSpace(t.Content)
	if t.Content == "" || !utf8.ValidString(t.Content) {
		return TemporaryInjection{}, errors.New("临时注入内容不能为空")
	}
	if utf8.RuneCountInString(t.Content) > 500 {
		return TemporaryInjection{}, errors.New("临时注入内容不能超过 500 字")
	}
	t.Actor = strings.TrimSpace(t.Actor)
	if t.Actor == "" {
		t.Actor = "operator"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if t.CreatedAt.IsZero() {
		t.CreatedAt = now
	}
	t.UpdatedAt = now
	if t.ExpiresAt.IsZero() || !t.ExpiresAt.After(now) {
		return TemporaryInjection{}, errors.New("临时注入有效期必须晚于当前时间")
	}
	if t.ExpiresAt.Sub(now) > 7*24*time.Hour {
		return TemporaryInjection{}, errors.New("临时注入单次有效期不能超过 7 天")
	}
	t.ExpiresAt = t.ExpiresAt.UTC()
	return t, nil
}

// InjectionRef 是写入 Manifest 的临时注入采用记录，供「为什么这样回复」展示。
type InjectionRef struct {
	ID        string        `json:"id"`
	ThreadID  string        `json:"thread_id"`
	Kind      InjectionKind `json:"kind"`
	Content   string        `json:"content"`
	ExpiresAt time.Time     `json:"expires_at"`
}

// InjectionStore 持久化临时注入，按 thread_id 严格隔离查询。
type InjectionStore interface {
	SaveInjection(context.Context, TemporaryInjection) error
	GetInjection(context.Context, string) (TemporaryInjection, error)
	ListActiveInjections(context.Context, string, time.Time) ([]TemporaryInjection, error)
	ListInjections(context.Context, string, int) ([]TemporaryInjection, error)
	ListInjectionHistory(context.Context, string, time.Time, int) ([]InjectionVersion, error)
	RevokeInjection(context.Context, string, time.Time) (TemporaryInjection, error)
}

// ErrInjectionNotFound 表示临时注入不存在。
var ErrInjectionNotFound = errors.New("临时注入不存在")

// ErrInjectionConflict 表示注入已撤回或有更新版本。
var ErrInjectionConflict = errors.New("临时注入已撤回或有更新版本，请刷新后重试")
