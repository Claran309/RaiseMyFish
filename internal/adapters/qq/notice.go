package qq

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

func pokePrefix(self, thread string) string {
	// outbox 限制事件 ID 为 128 字节。前缀绑定账号和线程，尾部保留完整通知摘要。
	sum := sha256.Sum256([]byte(self + "\x00" + thread))
	return fmt.Sprintf("qq:poke:%x:", sum[:16])
}
func localPoke(ref, self, thread string) bool {
	tail, ok := strings.CutPrefix(ref, pokePrefix(self, thread))
	if !ok || len(tail) != 64 {
		return false
	}
	_, err := hex.DecodeString(tail)
	return err == nil
}

func (c *Channel) mapNotice(p oneBotEvent) (event.Event, bool, error) {
	var drop event.Event
	self, user, group := idString(p.SelfID), idString(p.UserID), idString(p.GroupID)
	if self == "" || self != c.selfID || user == "" || p.Time <= 0 || strings.ContainsAny(self+user+group, ":\x00") || p.GroupID != nil && group == "" {
		return drop, false, nil
	}
	n := event.QQNotice{
		MessageType: "group", NoticeType: p.NoticeType, SubType: p.SubType,
		SelfID: self, UserID: user, GroupID: group, OperatorID: idString(p.OperatorID),
		TargetID: idString(p.TargetID), MessageID: idString(p.MessageID),
	}
	if len(p.Duration) > 0 {
		if err := json.Unmarshal(p.Duration, &n.Duration); err != nil {
			return drop, false, fmt.Errorf("解析 QQ 通知时长: %w", err)
		}
		if n.Duration < 0 {
			return drop, false, nil
		}
	}
	e := event.Event{
		Source: "onebot", Channel: event.ChannelQQ, ActorID: user, Scope: event.ScopeRoom,
		ThreadID: "qq:group:" + group, Kind: event.KindPresence, Tags: []string{"qq_notice"},
		OccurredAt: time.Unix(p.Time, 0).UTC(), ReceivedAt: time.Now().UTC(),
	}
	prefix := "qq:notice:"
	if group == "" && p.NoticeType != "notify" {
		return drop, false, nil
	}
	switch p.NoticeType {
	case "notify":
		if p.SubType != "poke" || n.TargetID != self || user == self {
			return drop, false, nil
		}
		if group == "" {
			n.MessageType = "private"
			e.ThreadID = "qq:" + self + ":private:" + user
			e.Scope = event.ScopeUserPrivate
		}
		e.Kind = event.KindMessage
		e.AddresseeID = self
		e.Salience = 1
		e.Tags = append(e.Tags, "direct", "qq_poke")
		e.Text = "戳了戳你"
		prefix = pokePrefix(self, e.ThreadID)
	case "group_recall":
		if n.MessageID == "" || n.MessageID == "0" {
			return drop, false, nil
		}
		e.Text = "撤回了群消息"
		e.Tags = append(e.Tags, "qq_recall")
	case "group_increase":
		e.Kind = event.KindMemberJoin
		e.Text = "加入了群聊"
	case "group_decrease":
		e.Text = "离开了群聊"
	case "group_ban":
		e.Text = "群禁言状态变更"
	default:
		return drop, false, nil
	}
	if c.allowThread != nil && (p.MessageType == "private" && group != "" && group != "0" || !c.allowThread(e.ThreadID)) {
		return drop, false, nil
	}
	payload, err := json.Marshal(n)
	if err != nil {
		return drop, false, fmt.Errorf("编码 QQ 通知: %w", err)
	}
	e.Payload = payload
	e.ID = prefix + fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%d:%s", p.Time, payload)))
	e.DedupeKey = e.ID
	return e, true, nil
}
