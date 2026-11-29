package attention

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
)

// LiveEvidenceWindow 限定房间接话可采用的弹幕与观察时间。
const LiveEvidenceWindow = 12 * time.Second

// LiveRoomTopicCooldown 限定同一房间同一话题（或同一条画面观察）在冷却期内最多主动接一句。
const LiveRoomTopicCooldown = 2 * time.Minute

func roomOpportunity(req Request, now time.Time) (Opportunity, bool) {
	if req.Scene.Channel != event.ChannelLive || len(req.Visuals) == 0 {
		return Opportunity{}, false
	}
	since := now.Add(-LiveEvidenceWindow)
	if !req.AutoReplySince.IsZero() && req.AutoReplySince.After(since) {
		since = req.AutoReplySince
	}
	if !req.ProactiveSince.IsZero() && req.ProactiveSince.After(since) {
		since = req.ProactiveSince
	}
	type viewerWords struct {
		trigger Trigger
		words   []string
	}
	var viewers []viewerWords
	for i := len(req.Scene.Recent) - 1; i >= 0; i-- {
		recent := req.Scene.Recent[i]
		if recent.Kind != event.KindMessage || recent.Channel != event.ChannelLive || recent.ThreadID != req.Scene.ThreadID ||
			recent.Scope != event.ScopePublic && recent.Scope != event.ScopeRoom ||
			recent.ActorID == "" || recent.ActorID == req.SelfID || recent.ID == "" ||
			recent.AddresseeID != "" || recent.At.Before(since) || recent.At.After(now) {
			continue
		}
		if _, used := req.ExistingEventIDs[recent.ID]; used {
			continue
		}
		viewers = append(viewers, viewerWords{
			trigger: Trigger{EventID: recent.ID, Text: recent.Text, ActorID: recent.ActorID, ActorName: recent.ActorName, OccurredAt: recent.At},
			words:   anchors(recent.Text),
		})
	}
	if len(viewers) < 2 {
		return Opportunity{}, false
	}
	// 采用两条最近的不同观众原文。按胜出的观察与字面证据取一组。
	for _, obs := range req.Visuals {
		if !obs.PublicVisualFor(req.Scene.ThreadID) || obs.ID == "" || obs.End.Before(since) || obs.End.After(now) {
			continue
		}
		if _, usedObs := req.RecentRoomObservations[obs.ID]; usedObs {
			continue
		}
		for _, anchor := range anchors(strings.Join(obs.Entities, " ") + " " + obs.OCRText + " " + obs.Summary) {
			if _, usedTopic := req.RecentRoomTopics[anchor]; usedTopic {
				continue
			}
			var newest Trigger
			for _, viewer := range viewers {
				if !slices.Contains(viewer.words, anchor) {
					continue
				}
				if newest.EventID == "" {
					newest = viewer.trigger
					continue
				}
				if newest.ActorID != viewer.trigger.ActorID {
					return newRoomOpportunity(req, now, obs, anchor, viewer.trigger, newest), true
				}
			}
		}
	}
	return Opportunity{}, false
}

func newRoomOpportunity(req Request, now time.Time, obs perception.Observation, anchor string, first, second Trigger) Opportunity {
	a, b := first.EventID, second.EventID
	if a > b {
		a, b = b, a
	}
	key := sha256.Sum256([]byte(fmt.Sprintf("%q %q %q %q", req.Scene.ThreadID, obs.ID, a, b)))
	return Opportunity{
		ID: fmt.Sprintf("opp-room-%x", key), ThreadID: req.Scene.ThreadID, Channel: event.ChannelLive,
		Kind: KindLiveRoom, ObservationID: obs.ID, Topic: anchor, Status: StatusOpen, Mode: action.ModeFast,
		EventIDs: []string{first.EventID, second.EventID}, Triggers: []Trigger{first, second},
		Reason: fmt.Sprintf("近期视觉与两位观众弹幕同含「%s」", anchor), Salience: obs.Salience,
		Deadline: now.Add(req.FastDeadline), CreatedAt: now, UpdatedAt: now,
	}
}

// anchors 提取可在原文逐字复核的汉字短语和字母数字词。
func anchors(text string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(word string) {
		switch word {
		case "屏幕上", "画面中", "画面里", "看起来", "有一个", "这个是", "刚才的":
			return
		}
		if !seen[word] {
			out = append(out, word)
			seen[word] = true
		}
	}
	for _, run := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		han := []rune(run)
		for i := 0; i < len(han); {
			j := i + 1
			isHan := unicode.Is(unicode.Han, han[i])
			for j < len(han) && unicode.Is(unicode.Han, han[j]) == isHan {
				j++
			}
			if isHan {
				for k := i; k+2 < j; k++ {
					if han[k] != han[k+1] || han[k] != han[k+2] {
						add(string(han[k : k+3]))
					}
				}
			} else if j-i >= 4 && unicode.IsLetter(han[i]) {
				add(string(han[i:j]))
			}
			i = j
		}
	}
	return out
}
