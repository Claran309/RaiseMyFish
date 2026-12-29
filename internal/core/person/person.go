// Package person 定义影子主体与通道信任边界。
package person

import (
	"context"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

const OwnerID = "person:owner"

type Entity struct{ PersonID string }
type Account struct {
	Channel        event.Channel
	ExternalUserID string
}

type ChannelIdentity struct {
	Account
	PersonID            string
	Version             uint64
	AllowPrivateChannel bool
}

type Operation string

const (
	Bind   Operation = "bind"
	Unbind Operation = "unbind"
	Split  Operation = "split"
)

type Change struct {
	Account
	Version          uint64
	Operator, Reason string
	At               time.Time
}
type MergeLogEntry struct {
	Change
	Operation                Operation
	FromPersonID, ToPersonID string
	AllowPrivateChannel      bool
}

// SplitTarget 跳过已撤销的合并及原地信任调整，禁止跨越解绑边界。
func SplitTarget(log []MergeLogEntry) string {
	undone := 0
	for i := len(log) - 1; i >= 0; i-- {
		e := log[i]
		switch e.Operation {
		case Unbind:
			return ""
		case Split:
			undone++
		case Bind:
			if e.FromPersonID == e.ToPersonID {
				continue
			}
			if undone == 0 {
				return e.FromPersonID
			}
			undone--
		}
	}
	return ""
}

type Relationship struct {
	PersonID, Role, TrustBoundary, InteractionStyle string
	SharedTopics                                    []string
	LastSeenByChannel                               map[event.Channel]time.Time
	Version                                         uint64
	Disputed                                        bool
}

type Store interface {
	ResolveOrCreate(context.Context, Account) (ChannelIdentity, error)
	Bind(context.Context, Change, string, bool) (ChannelIdentity, error)
	Unbind(context.Context, Change) (ChannelIdentity, error)
	SplitMerged(context.Context, Change) (ChannelIdentity, error)
	MergeLog(context.Context, Account) ([]MergeLogEntry, error)
	Relationship(context.Context, string) (Relationship, error)
	SaveRelationship(context.Context, Relationship) error
}

// OwnerBinder 仅在启动时由可信配置指定规范主人，普通私聊授权不改变主体。
type OwnerBinder interface {
	BindOwnerIdentities(context.Context, event.Channel, []string) error
}

// OwnerBinding 区分可绑定通道及其私聊授权。
func OwnerBinding(ch event.Channel) (private bool, valid bool) {
	switch ch {
	case event.ChannelDM, event.ChannelQQ:
		return true, true
	case event.ChannelLive, event.ChannelComment:
		return false, true
	default:
		return false, false
	}
}

// OwnerPrivateTrust 只供配置装配和经来源核验的主人私聊使用，不改变账号所属主体。
type OwnerPrivateTrust interface {
	EnsureOwnerPrivateTrust(context.Context, event.Channel, []string) error
}

type Audience struct {
	Account
	PersonID, ThreadID             string
	IsPrivate, AllowPrivateChannel bool
}
type Access struct {
	Scope                   event.Scope
	OwnerPersonID, ThreadID string
	Channel                 event.Channel
}

func (a Access) Valid() bool {
	switch a.Scope {
	case event.ScopeRoom:
		return a.Channel.Valid() && a.ThreadID != "" && a.OwnerPersonID == ""
	case event.ScopePublic:
		return a.OwnerPersonID == "" && a.ThreadID == "" && a.Channel == ""
	case event.ScopeSystem:
		return a.OwnerPersonID == OwnerID && a.ThreadID == "" && a.Channel == ""
	case event.ScopeUserPrivate:
		return a.OwnerPersonID != "" && a.ThreadID == "" && a.Channel == ""
	}
	return false
}

// PrivateSession 仅允许真实私聊通道（B站私信与非群聊 QQ），拒绝公开通道与 QQ 群线程提权。
func (u Audience) PrivateSession() bool {
	if !u.IsPrivate {
		return false
	}
	switch u.Channel {
	case event.ChannelDM:
		return true
	case event.ChannelQQ:
		return !strings.Contains(strings.ToLower(u.ThreadID), ":group:")
	default:
		return false
	}
}

// Visible 仅使用已由仓储复核的受众，角色或昵称不能替代授权。
func Visible(a Access, u Audience, participant ...string) bool {
	if !a.Valid() {
		return false
	}
	switch a.Scope {
	case event.ScopePublic:
		return true
	case event.ScopeRoom:
		if u.PrivateSession() && len(participant) > 0 {
			return (a.Channel == event.ChannelQQ || a.Channel == event.ChannelLive || a.Channel == event.ChannelComment) && u.AllowPrivateChannel && u.PersonID != "" && u.PersonID == participant[0]
		}
		return u.Channel == a.Channel && u.ThreadID == a.ThreadID
	default:
		return u.PersonID == a.OwnerPersonID && u.PrivateSession() && u.AllowPrivateChannel
	}
}
