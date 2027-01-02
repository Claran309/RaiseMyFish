package event

import (
	"encoding/json"
	"testing"
)

func TestIsDirectMentionAndMisidentificationGuards(t *testing.T) {
	const (
		selfID   = "fish-100"
		selfName = "魔鱼"
	)
	cases := []struct {
		name string
		ev   Event
		want bool
	}{
		{
			name: "explicit_addressee_self",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", AddresseeID: selfID, Text: "今晚聊什么"},
			want: true,
		},
		{
			name: "explicit_addressee_other_overrides_text",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", AddresseeID: "u-other", Text: "@魔鱼 魔鱼在吗"},
			want: false,
		},
		{
			name: "live_reply_to_id_self",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "好耶", Payload: json.RawMessage(`{"reply_to_id":"fish-100","reply_to_name":"旧名字"}`)},
			want: true,
		},
		{
			name: "live_reply_to_id_other_blocks_name",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "魔鱼在吗", Payload: json.RawMessage(`{"reply_to_id":"u-999","reply_to_name":"魔鱼"}`)},
			want: false,
		},
		{
			name: "live_reply_to_name_other_blocks_text",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "魔鱼刚才说得对", Payload: json.RawMessage(`{"reply_to_name":"老王"}`)},
			want: false,
		},
		{
			name: "comment_provenance_reply_to_self",
			ev:   Event{Channel: ChannelComment, ActorID: "u1", Text: "谢谢", Payload: json.RawMessage(`{"feed":"reply","recv_actor":"fish-100","comment_type":1,"oid":"10","root":"1","parent":"1"}`)},
			want: true,
		},
		{
			name: "qq_cq_at_self_exact",
			ev:   Event{Channel: ChannelQQ, ActorID: "u1", Text: "[CQ:at,qq=fish-100] 今晚有空吗"},
			want: true,
		},
		{
			name: "qq_cq_at_prefix_collision_rejected",
			ev:   Event{Channel: ChannelQQ, ActorID: "u1", Text: "[CQ:at,qq=fish-10086] 你好"},
			want: false,
		},
		{
			name: "qq_cq_at_other_with_name_rejected",
			ev:   Event{Channel: ChannelQQ, ActorID: "u1", Text: "[CQ:at,qq=u-888] 魔鱼在吗"},
			want: false,
		},
		{
			name: "qq_cq_at_other_and_self_accepted",
			ev:   Event{Channel: ChannelQQ, ActorID: "u1", Text: "[CQ:at,qq=u-888] [CQ:at,qq=fish-100] 一起看吗"},
			want: true,
		},
		{
			name: "text_explicit_at_self",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "@魔鱼 今晚有流星吗？"},
			want: true,
		},
		{
			name: "text_fullwidth_at_self",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "＠魔鱼，晚上好"},
			want: true,
		},
		{
			name: "text_at_nickname_prefix_other_rejected",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "@魔鱼小迷弟 晚上好呀"},
			want: false,
		},
		{
			name: "text_at_other_mentioning_self_in_body_rejected",
			ev:   Event{Channel: ChannelQQ, ActorID: "u1", Text: "@老王 魔鱼今晚开播吗？"},
			want: false,
		},
		{
			name: "direct_callout_question_at_start",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "魔鱼今晚看流星吗"},
			want: true,
		},
		{
			name: "direct_vocative_comma",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "魔鱼，吃晚饭了吗"},
			want: true,
		},
		{
			name: "trailing_vocative_question",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "今晚播什么呀，魔鱼？"},
			want: true,
		},
		{
			name: "third_person_ambient_mention_rejected",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "我看魔鱼直播好久了，真有意思"},
			want: false,
		},
		{
			name: "third_person_time_statement_late_rejected",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "魔鱼今天又迟到了"},
			want: false,
		},
		{
			name: "third_person_past_commentary_rejected",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "魔鱼刚才说得对"},
			want: false,
		},
		{
			name: "third_person_embedded_what_statement_rejected",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "魔鱼喜欢吃什么我也不知道"},
			want: false,
		},
		{
			name: "direct_question_tonight_stream_accepted",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "魔鱼今晚播吗"},
			want: true,
		},
		{
			name: "direct_vocative_how_are_you_accepted",
			ev:   Event{Channel: ChannelLive, ActorID: "u1", Text: "魔鱼，今天怎么样"},
			want: true,
		},
		{
			name: "self_message_never_direct",
			ev:   Event{Channel: ChannelLive, ActorID: selfID, AddresseeID: selfID, Text: "@魔鱼"},
			want: false,
		},
		{
			name: "non_conversation_domain_rejected",
			ev:   Event{Domain: System, Kind: KindSystemRestartRecovered, Channel: ChannelSystem, Text: "@魔鱼"},
			want: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsDirectMention(tc.ev, selfID, selfName); got != tc.want {
				t.Fatalf("IsDirectMention(%q) = %v, want %v", tc.ev.Text, got, tc.want)
			}
		})
	}
}

func TestFreezeExactName(t *testing.T) {
	if mentionsSelf("@小鱼同学 在吗", "小鱼") || !mentionsSelf("@小鱼同学 在吗", "小鱼同学") {
		t.Fatal("名称须完整匹配")
	}
}
