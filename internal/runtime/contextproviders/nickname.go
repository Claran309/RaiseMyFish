package contextproviders

import (
	"context"
	"strings"
	"time"

	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

// Namesakes 仅返回公开昵称匹配标志，不提供对方主体或记忆查询能力。
type Namesakes interface {
	PublicNamesake(context.Context, person.Account, string) (bool, error)
}

func NicknameHint(ctx context.Context, store Namesakes, ids c.IdentityReader, a event.Audience, name string, owners []string) string {
	name = strings.TrimSpace(name)
	if store == nil || ids == nil || a.Private || a.ThreadID == "" || a.ActorID == "" || name == "" || len(name) > 256 || cc.IsOwnerActor(a.ActorID, owners) {
		return ""
	}
	switch a.Channel {
	case event.ChannelQQ:
		if !strings.Contains(a.ThreadID, ":group:") {
			return ""
		}
	case event.ChannelLive, event.ChannelComment:
	default:
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	account := person.Account{Channel: a.Channel, ExternalUserID: a.ActorID}
	v, found, err := ids.LookupIdentity(ctx, account)
	if err != nil || !found || v.Account != account || v.PersonID == "" || v.PersonID == person.OwnerID || v.Version != 1 || v.AllowPrivateChannel {
		return ""
	}
	if ok, err := store.PublicNamesake(ctx, account, name); err == nil && ok {
		return "可能为同名熟人线索，未验证为同一人。仅限公开昵称，不合并身份或权限。"
	}
	return ""
}
