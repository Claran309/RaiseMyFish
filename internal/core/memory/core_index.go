package memory

import (
	"context"
	"errors"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

type TrustedOwnerRoom struct {
	Channel           event.Channel
	ThreadID, AddedBy string
	Enabled           bool
}

// 白名单只接受 QQ 小群，直播间与私聊线程均不得加入。
func (r TrustedOwnerRoom) Valid() bool {
	return r.Channel == event.ChannelQQ && strings.Contains(strings.ToLower(r.ThreadID), ":group:") && r.AddedBy == person.OwnerID
}

type CoreMemoryInput struct {
	// 工具写入使用确定性回执，重放不覆盖后续修正。
	WriteKey, SourceEventID                                          string
	Scope                                                            event.Scope
	Channel                                                          event.Channel
	ThreadID, OwnerPersonID, PersonID, CanonicalKey, Summary, Origin string
	SharedCrossChannel                                               bool
	Taint                                                            string
	Embedding                                                        []float32
	ValidUntil                                                       *time.Time
}
type CoreMemoryReceipt struct {
	ReceiptID, Status, Origin string
	ValidFrom                 time.Time
	ValidUntil                *time.Time
}
type CoreMemoryIndex struct {
	ID string
	CoreMemoryInput
	SourceReceiptID      string
	ValidFrom, UpdatedAt time.Time
	Status               string
}
type CoreMemoryStore interface {
	UpsertCoreMemory(context.Context, person.Audience, CoreMemoryInput) (CoreMemoryReceipt, error)
	ListCoreMemory(context.Context, person.Audience, int) ([]CoreMemoryIndex, error)
}

// PrepareCoreMemory 的受众必须已经由仓储在写事务内复核。
func PrepareCoreMemory(u person.Audience, in CoreMemoryInput, now time.Time) (CoreMemoryInput, error) {
	return prepareCoreMemory(u, in, now, u.AllowPrivateChannel)
}
func prepareCoreMemory(u person.Audience, in CoreMemoryInput, now time.Time, allowed bool) (CoreMemoryInput, error) {
	denied := errors.New("核心记忆来源或写入权限无效")
	in.CanonicalKey = strings.TrimSpace(in.CanonicalKey)
	in.Summary = strings.TrimSpace(in.Summary)
	if !u.PrivateSession() || !allowed || u.PersonID == "" || in.CanonicalKey == "" || in.Summary == "" ||
		(in.Taint != "" && in.Taint != "trusted") ||
		(in.PersonID != "" && in.PersonID != u.PersonID) || (in.OwnerPersonID != "" && in.OwnerPersonID != u.PersonID) {
		return CoreMemoryInput{}, denied
	}
	in.PersonID = u.PersonID
	in.OwnerPersonID = u.PersonID
	if in.ValidUntil != nil {
		end := in.ValidUntil.UTC().Truncate(time.Microsecond)
		if !end.After(now) {
			return CoreMemoryInput{}, denied
		}
		in.ValidUntil = &end
	}
	if in.Scope == "" {
		in.Scope = event.ScopeUserPrivate
	}
	if in.Origin == "" {
		in.Origin = "user_told"
	}
	switch in.Scope {
	case event.ScopeUserPrivate:
		if in.SharedCrossChannel || in.Channel != "" || in.ThreadID != "" || (in.Origin != "user_told" && in.Origin != "micro_extract") {
			return CoreMemoryInput{}, denied
		}
	case event.ScopePublic:
		if u.PersonID != person.OwnerID || !in.SharedCrossChannel || in.Origin != "owner_shared" || in.Channel != "" || in.ThreadID != "" {
			return CoreMemoryInput{}, denied
		}
	case event.ScopeRoom:
		if u.PersonID != person.OwnerID || (in.Channel != event.ChannelQQ && in.Channel != event.ChannelLive && in.Channel != event.ChannelComment) || strings.TrimSpace(in.ThreadID) == "" || (!in.SharedCrossChannel && in.Origin != "owner_shared") || (in.Origin != "owner_shared" && in.Origin != "user_told") {
			return CoreMemoryInput{}, denied
		}
		in.Origin = "owner_shared"
	default:
		return CoreMemoryInput{}, denied
	}
	return in, nil
}

// ShadowEmbeddingRef 只进入任务队列，禁止序列化私聊正文。
type ShadowEmbeddingRef struct {
	ID   string `json:"id"`
	Core bool   `json:"core"`
}
type ShadowEmbeddingStore interface {
	PendingShadowEmbeddings(context.Context, int) ([]ShadowEmbeddingRef, error)
	ShadowEmbeddingText(context.Context, ShadowEmbeddingRef) (string, error)
	FillShadowEmbedding(context.Context, ShadowEmbeddingRef, string, []float32) error
}

// PrepareAccountMemory 仅允许共享模式下已匹配的普通 QQ 账号记录本人的私聊事实。
// 不提升账户权限，不允许代写主人记忆、共享约定或系统记录。
func PrepareAccountMemory(u person.Audience, in CoreMemoryInput, now time.Time, shared bool, account person.ChannelIdentity) (CoreMemoryInput, error) {
	if !u.AllowPrivateChannel && shared && u.Channel == event.ChannelQQ && u.PrivateSession() && u.ThreadID != "" &&
		account.Account == u.Account && account.PersonID == u.PersonID && u.PersonID != person.OwnerID && !account.AllowPrivateChannel &&
		in.SourceEventID != "" && in.WriteKey != "" && (in.Origin == "micro_extract" || in.Origin == "user_told") && (in.Scope == "" || in.Scope == event.ScopeUserPrivate) {
		return prepareCoreMemory(u, in, now, true)
	}
	return PrepareCoreMemory(u, in, now)
}
