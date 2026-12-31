package event

import (
	"encoding/json"
	"slices"
)

// QQNotice 是 OneBot 白名单投影，不透传通知正文。
type QQNotice struct {
	MessageType string `json:"message_type"`
	NoticeType  string `json:"notice_type"`
	SubType     string `json:"sub_type"`
	SelfID      string `json:"self_id"`
	UserID      string `json:"user_id"`
	GroupID     string `json:"group_id,omitempty"`
	OperatorID  string `json:"operator_id,omitempty"`
	TargetID    string `json:"target_id,omitempty"`
	Duration    int64  `json:"duration"`
	MessageID   string `json:"message_id,omitempty"`
}

func qqNotice(e Event, tag string) (QQNotice, bool) {
	var n QQNotice
	if e.Channel != ChannelQQ || e.Source != "onebot" || !slices.Contains(e.Tags, tag) || json.Unmarshal(e.Payload, &n) != nil || n.UserID == "" || n.UserID != e.ActorID || n.SelfID == "" || e.Domain != "" && e.Domain != Conversation {
		return n, false
	}
	if n.MessageType == "group" {
		return n, n.GroupID != "" && e.Scope == ScopeRoom && e.ThreadID == "qq:group:"+n.GroupID
	}
	return n, n.MessageType == "private" && n.GroupID == "" && e.Scope == ScopeUserPrivate && e.ThreadID == "qq:"+n.SelfID+":private:"+n.UserID
}
func IsQQPoke(e Event) bool {
	n, ok := qqNotice(e, "qq_poke")
	return ok && e.Kind == KindMessage && n.NoticeType == "notify" && n.SubType == "poke" && n.TargetID == n.SelfID && e.AddresseeID == n.SelfID && n.UserID != n.SelfID
}
func IsQQRecall(e Event) bool {
	n, ok := qqNotice(e, "qq_recall")
	return ok && n.NoticeType == "group_recall" && n.MessageID != "" && n.GroupID != ""
}
