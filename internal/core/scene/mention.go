package scene

import (
	"sort"
	"time"

	"RaiseMyFish/internal/core/event"
)

// MentionStatus 是直接点名/回复鱼的生命周期。
type MentionStatus string

const (
	MentionOpen     MentionStatus = "open"
	MentionAnswered MentionStatus = "answered"
	MentionDropped  MentionStatus = "dropped"
)

// Mention 是平台明确指向主体的消息；不等同于普通问题。
type Mention struct {
	ID          string        `json:"id"`
	ActorID     string        `json:"actor_id"`
	ActorName   string        `json:"actor_name"`
	AddresseeID string        `json:"addressee_id"`
	EventID     string        `json:"event_id"`
	Text        string        `json:"text"`
	At          time.Time     `json:"at"`
	Status      MentionStatus `json:"status"`
	AnsweredAt  *time.Time    `json:"answered_at,omitempty"`
}

func applyMention(s Scene, e event.Event, selfID string) Scene {
	if e.Kind != event.KindMessage || e.ActorID == "" || e.ActorID == selfID || e.AddresseeID != selfID {
		return s
	}
	if e.Channel == event.ChannelDM {
		if ok, _ := event.CheckDMReplyEligibility(e, time.Time{}, 0); !ok {
			return s
		}
	}
	id := "mention-" + e.ID
	for i := range s.Mentions {
		if s.Mentions[i].ID == id {
			return s
		}
	}
	s.Mentions = append(s.Mentions, Mention{
		ID: id, ActorID: e.ActorID, ActorName: e.ActorName, AddresseeID: selfID,
		EventID: e.ID, Text: truncate(e.Text, 200), At: e.OccurredAt, Status: MentionOpen,
	})
	if len(s.Mentions) > 40 {
		s.Mentions = append([]Mention(nil), s.Mentions[len(s.Mentions)-40:]...)
	}
	return s
}

// OpenMentionsFor 返回仍未处理、按时间排序的直接点名。
func OpenMentionsFor(s Scene) []Mention {
	out := make([]Mention, 0, len(s.Mentions))
	for _, mention := range s.Mentions {
		if mention.Status == MentionOpen {
			out = append(out, mention)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].At.Equal(out[j].At) {
			return out[i].ID < out[j].ID
		}
		return out[i].At.Before(out[j].At)
	})
	return out
}
