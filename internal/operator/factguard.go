// Package operator 实现主人控制面、审批、解释与账本事实检测。
package operator

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/self"
)

// FactGuard 查询 presence/action/event 账本，返回 supported/contradicted/unknown。
type FactGuard struct {
	SelfID   string
	Presence self.PresenceStore
	Events   event.Log
	Now      func() time.Time
}

// Check 实现 self.FactGuard。
func (g FactGuard) Check(ctx context.Context, claim self.FactClaim) (self.FactResult, error) {
	if g.Presence == nil && g.Events == nil {
		return self.FactResult{}, errors.New("事实检测缺少账本")
	}
	now := time.Now().UTC()
	if g.Now != nil {
		now = g.Now().UTC()
	}
	from, to := claimWindow(claim, now)
	negative := isNegativeClaim(claim.Raw)
	switch claim.Kind {
	case self.FactOnline:
		return g.checkPresence(ctx, from, to, negative)
	case self.FactSaid, self.FactDid:
		return g.checkActions(ctx, from, to, negative, claim)
	case self.FactStream:
		return g.checkStream(ctx, from, to, negative)
	default:
		return self.FactResult{Verdict: self.VerdictUnknown, Summary: "这个问题没有可核对的结构化账本入口，我不能确定。"}, nil
	}
}

func claimWindow(claim self.FactClaim, now time.Time) (time.Time, time.Time) {
	from := now.Add(-7 * 24 * time.Hour)
	to := now
	if claim.From != nil {
		from = time.Unix(*claim.From, 0).UTC()
	}
	if claim.To != nil {
		to = time.Unix(*claim.To, 0).UTC()
	}
	if claim.At != nil {
		at := time.Unix(*claim.At, 0).UTC()
		from = at.Add(-12 * time.Hour)
		to = at.Add(12 * time.Hour)
	}
	return from, to
}

func isNegativeClaim(raw string) bool {
	for _, marker := range []string{"没上线", "不在线", "没直播", "没有直播", "没说过", "没做过", "没答应"} {
		if strings.Contains(raw, marker) {
			return true
		}
	}
	return false
}

func (g FactGuard) checkPresence(ctx context.Context, from, to time.Time, negative bool) (self.FactResult, error) {
	if g.Presence == nil {
		return self.FactResult{Verdict: self.VerdictUnknown, Summary: "在场账本不可用。"}, nil
	}
	intervals, err := g.Presence.ListPresence(ctx, from, to, 200)
	if err != nil {
		return self.FactResult{}, err
	}
	onlineEvidence := make([]self.FactEvidence, 0, 3)
	offlineEvidence := make([]self.FactEvidence, 0, 3)
	reason := ""
	for _, p := range intervals {
		if p.Online {
			onlineEvidence = append(onlineEvidence, self.FactEvidence{
				Kind: "presence", ID: fmt.Sprint(p.ID), At: p.StartedAt.Unix(), Verified: true,
				Summary: "在线区间开始于 " + p.StartedAt.Format("2006-01-02 15:04"),
			})
			continue
		}
		if p.EndedAt != nil {
			duration := p.EndedAt.Sub(p.StartedAt)
			summary := fmt.Sprintf("离线约%g小时，开始于 %s", duration.Hours(), p.StartedAt.Format("2006-01-02 15:04"))
			if p.PublicText != "" {
				summary += "，公开原因：" + p.PublicText
				reason = p.PublicText
			} else if p.ReasonText != "" {
				summary += "，账本原因：具体未知"
			}
			offlineEvidence = append(offlineEvidence, self.FactEvidence{
				Kind: "presence_gap", ID: fmt.Sprint(p.ID), At: p.StartedAt.Unix(),
				Verified: true, Summary: summary,
			})
		}
	}
	if negative && len(offlineEvidence) > 0 {
		summary := "账本确认有一段离线记录。"
		if reason != "" {
			summary += "公开原因：" + reason
		} else {
			summary += "具体原因账本里没有，我不知道离线期间发生了什么。"
		}
		return self.FactResult{Verdict: self.VerdictSupported, Summary: summary, Evidence: offlineEvidence}, nil
	}
	if !negative && len(onlineEvidence) > 0 {
		return self.FactResult{
			Verdict:  self.VerdictSupported,
			Summary:  fmt.Sprintf("账本显示这段时间有 %d 段在线记录。", len(onlineEvidence)),
			Evidence: onlineEvidence,
		}, nil
	}
	if negative && len(onlineEvidence) > 0 {
		return self.FactResult{Verdict: self.VerdictContradicted, Summary: "账本显示这段时间有在线记录，与“没上线”矛盾。", Evidence: onlineEvidence}, nil
	}
	return self.FactResult{
		Verdict: verdictFor(negative, false),
		Summary: "账本里没有找到这段时间的在线记录；我不知道离线期间具体发生了什么。",
	}, nil
}

func (g FactGuard) checkActions(ctx context.Context, from, to time.Time, negative bool, claim self.FactClaim) (self.FactResult, error) {
	if g.Events == nil {
		return self.FactResult{Verdict: self.VerdictUnknown, Summary: "动作账本不可用。"}, nil
	}
	events, err := g.Events.List(ctx, event.Query{
		ActorIDs: []string{g.SelfID}, Kinds: []event.Kind{event.KindActionSent, event.KindToolEvidence},
		Since: &from, Until: &to, Limit: 1000,
	})
	if err != nil {
		return self.FactResult{}, err
	}
	matches := make([]event.Event, 0, 3)
	for _, e := range events {
		if !claimMatchesText(claim.Raw, e.Text) {
			continue
		}
		matches = append(matches, e)
		if len(matches) >= 3 {
			break
		}
	}
	if len(matches) > 0 {
		evidence := make([]self.FactEvidence, 0, len(matches))
		for _, e := range matches {
			evidence = append(evidence, self.FactEvidence{
				Kind: "action", ID: e.ID, At: e.OccurredAt.Unix(), Verified: true,
				Summary: "已确认动作，发生于 " + e.OccurredAt.Format("2006-01-02 15:04"),
			})
		}
		return self.FactResult{Verdict: verdictFor(negative, true), Summary: "账本里找到了对应的已确认动作。", Evidence: evidence}, nil
	}
	return self.FactResult{Verdict: verdictFor(negative, false), Summary: "账本里没有找到对应的已确认动作，我不能替你补一段不存在的经历。"}, nil
}

func (g FactGuard) checkStream(ctx context.Context, from, to time.Time, negative bool) (self.FactResult, error) {
	if g.Events == nil {
		return self.FactResult{Verdict: self.VerdictUnknown, Summary: "直播账本不可用。"}, nil
	}
	events, err := g.Events.List(ctx, event.Query{
		Kinds: []event.Kind{event.KindStreamStart, event.KindStreamEnd},
		Since: &from, Until: &to, Limit: 200,
	})
	if err != nil {
		return self.FactResult{}, err
	}
	evidence := make([]self.FactEvidence, 0, len(events))
	for _, e := range events {
		evidence = append(evidence, self.FactEvidence{
			Kind: "stream", ID: e.ID, At: e.OccurredAt.Unix(), Verified: true,
			Summary: string(e.Kind) + " " + e.OccurredAt.Format("2006-01-02 15:04"),
		})
	}
	if len(evidence) > 0 {
		return self.FactResult{Verdict: verdictFor(negative, true), Summary: "直播事件账本里有记录。", Evidence: evidence}, nil
	}
	return self.FactResult{Verdict: verdictFor(negative, false), Summary: "直播事件账本里没有这段时间的记录。"}, nil
}

func verdictFor(negative, evidenceExists bool) self.FactVerdict {
	if !evidenceExists {
		if negative {
			return self.VerdictUnknown
		}
		return self.VerdictUnknown
	}
	if negative {
		return self.VerdictContradicted
	}
	return self.VerdictSupported
}

func claimMatchesText(raw, text string) bool {
	raw = strings.TrimSpace(raw)
	text = strings.TrimSpace(text)
	if raw == "" || text == "" {
		return false
	}
	// 只做高精度匹配：命中原话中的 2-4 字实体，避免把无关动作当成证据。
	for _, marker := range []string{"直播", "上线", "答应", "说过", "做过", "在", "没"} {
		if strings.Contains(raw, marker) && strings.Contains(text, marker) {
			return true
		}
	}
	return false
}
