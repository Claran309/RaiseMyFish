package scene

import (
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
)

// Digest 生成可进入上下文的场景摘要；不包含无来源推断。
func Digest(s Scene, at time.Time) string {
	parts := make([]string, 0, 8)
	parts = append(parts, fmt.Sprintf("线程 %s，最近事件 %d 条，场景版本 %d。", s.ThreadID, len(s.Recent), s.Version))
	// 仅报告窗口内的回复关联，不能据此推断静默原因。
	replied := make(map[string]bool)
	for _, act := range s.RecentActions {
		if act.Verified && act.ReplyTo != "" {
			replied[act.ReplyTo] = true
		}
	}
	var pending []string
	for i := len(s.Recent) - 1; i >= 0 && len(pending) < 5; i-- {
		ref := s.Recent[i]
		if ref.Kind == event.KindMessage && ref.ID != "" && !replied[ref.ID] {
			pending = append(pending, ref.ID)
		}
	}
	if len(pending) > 0 {
		parts = append(parts, "静默状态（窗口内已观察、无确认回复）event_ids=["+strings.Join(pending, ",")+"]。")
	}
	participants := s.Participants
	if len(participants) > 8 {
		participants = participants[len(participants)-8:]
	}
	if len(participants) > 0 {
		names := make([]string, 0, len(participants))
		for _, p := range participants {
			name := p.Name
			if name == "" {
				name = p.ID
			}
			names = append(names, name)
		}
		parts = append(parts, "最近发言者："+strings.Join(names, "、")+"。")
	}
	if len(s.Topics) > 0 {
		topics := make([]string, 0, 3)
		for i, topic := range s.Topics {
			if i >= 3 || topic.Name == "" {
				break
			}
			topics = append(topics, topic.Name)
		}
		if len(topics) > 0 {
			parts = append(parts, "热门话题："+strings.Join(topics, "、")+"。")
		}
	}
	active := self.ActiveFor(s.Aliases, s.ThreadID, at)
	if len(active) > 0 {
		lines := make([]string, 0, len(active))
		for _, a := range active {
			lines = append(lines, a.OwnerID+" 希望被叫「"+a.Alias+"」")
		}
		parts = append(parts, "称呼："+strings.Join(lines, "；")+"。")
	}
	if bs := self.ActiveBoundaries(s.Boundaries, s.ThreadID); len(bs) > 0 {
		lines := make([]string, 0, len(bs))
		for _, b := range bs {
			lines = append(lines, b.OwnerID+"："+b.Text)
		}
		parts = append(parts, "边界："+strings.Join(lines, "；")+"。")
	}
	if cs := self.OpenCommitments(s.Commitments, s.ThreadID); len(cs) > 0 {
		parts = append(parts, fmt.Sprintf("未结清承诺 %d 条。", len(cs)))
	}
	if qs := OpenQuestionsFor(s); len(qs) > 0 {
		lines := make([]string, 0, 3)
		for i, q := range qs {
			if i >= 3 {
				break
			}
			lines = append(lines, q.ActorName+"："+q.Text)
		}
		parts = append(parts, "未回答问题："+strings.Join(lines, "；")+"。")
	}
	if ms := OpenMentionsFor(s); len(ms) > 0 {
		lines := make([]string, 0, 3)
		for i, m := range ms {
			if i >= 3 {
				break
			}
			lines = append(lines, m.ActorName+"："+m.Text)
		}
		parts = append(parts, "直接点名："+strings.Join(lines, "；")+"。")
	}
	if len(s.Social) > 0 {
		last := s.Social[len(s.Social)-1]
		parts = append(parts, fmt.Sprintf("社会观察：关于 %s 的 %s 讨论，样本 %d，不是用户事实。", last.EntityName, last.Stance, last.SampleCount))
	}
	return strings.Join(parts, "")
}
