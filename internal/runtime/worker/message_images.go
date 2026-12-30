package worker

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/llmmeta"
	"RaiseMyFish/internal/runtime/contextproviders"
)

// MessageImageReader 读取本轮已绑定的消息附图并返回视觉证据。
type MessageImageReader interface {
	DescribeMessageImages(context.Context, []string) (description string, read int)
}

// MessageImageOptions 通过 Deps.MessageImages 注入。关闭原生通路时沿用原读图器。
type MessageImageOptions struct {
	NativeVisionEnabled bool
	Fallback            MessageImageReader
}

func (o MessageImageOptions) DescribeMessageImages(ctx context.Context, urls []string) (string, int) {
	if o.Fallback == nil {
		return "", 0
	}
	return o.Fallback.DescribeMessageImages(ctx, urls)
}
func (o MessageImageOptions) nativeVision() bool { return o.NativeVisionEnabled }

func boundImageURLs(source *event.Event, audience event.Audience) []string {
	if !matchesImageAudience(source, audience) {
		return nil
	}
	return messageImageURLs(*source)
}

func matchesImageAudience(source *event.Event, audience event.Audience) bool {
	if source == nil || source.ThreadID == "" || source.ActorID == "" || source.ThreadID != audience.ThreadID || source.Channel != audience.Channel || source.ActorID != audience.ActorID || source.Kind != event.KindMessage {
		return false
	}
	switch source.Channel {
	case event.ChannelQQ:
		return audience.Private && source.Scope == event.ScopeUserPrivate || !audience.Private && source.Scope == event.ScopeRoom
	case event.ChannelDM:
		return source.Scope == event.ScopeUserPrivate && audience.Private
	case event.ChannelComment:
		return source.Scope == event.ScopePublic && !audience.Private
	}
	return false
}

// 场景只保留事件引用。按机会顺序回读原始载荷，每条都重新核验受众。
func (p *Pool) turnImageURLs(ctx context.Context, ids []string, bound *event.Event, a event.Audience) (context.Context, string, []string) {
	var urls []string
	var sourceID string
	add := func(e *event.Event) {
		if !matchesImageAudience(e, a) {
			return
		}
		if e.Channel == event.ChannelQQ && e.ReplyTo != "" {
			ctx = contextproviders.WithQQReply(ctx, *e)
		}
		if len(urls) >= reasoner.MaxTurnImages {
			return
		}
		for _, url := range messageImageURLs(*e) {
			if !slices.Contains(urls, url) {
				if sourceID == "" {
					sourceID = e.ID
				}
				urls = append(urls, url)
				if len(urls) == reasoner.MaxTurnImages {
					return
				}
			}
		}
	}
	read, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for _, id := range ids {
		if bound != nil && id == bound.ID {
			add(bound)
		} else if p.deps.Events != nil && read.Err() == nil {
			if e, err := p.deps.Events.Get(read, id); err == nil && e.ID == id {
				add(&e)
			}
		}
	}
	if bound != nil && !slices.Contains(ids, bound.ID) {
		add(bound)
	}
	// 仅直接点名且本轮无图时，尝试同一群内该用户紧邻的单图消息。
	if len(urls) == 0 && a.Channel == event.ChannelQQ && !a.Private && matchesImageAudience(bound, a) {
		if prev := p.previousQQImage(read, *bound, a); prev != nil {
			add(prev)
		}
	}
	return ctx, sourceID, urls
}

func (p *Pool) previousQQImage(ctx context.Context, bound event.Event, a event.Audience) *event.Event {
	if bound.AddresseeID == "" || bound.AddresseeID != p.selfIDFor(a.Channel) || bound.ReplyTo != "" || bound.Seq <= 1 || p.deps.Events == nil {
		return nil
	}
	since := bound.ReceivedAt.Add(-time.Minute)
	rows, err := p.deps.Events.List(ctx, event.Query{HistoryAudience: &a, ActorIDs: []string{a.ActorID}, Kinds: []event.Kind{event.KindMessage}, ThroughSeq: bound.Seq - 1, Since: &since, Until: &bound.ReceivedAt, Limit: 64})
	if err != nil || len(rows) == 0 || len(rows) >= 64 {
		return nil
	}
	prev := rows[len(rows)-1]
	age := bound.OccurredAt.Sub(prev.OccurredAt)
	if age < 0 || age > time.Minute || prev.ReplyTo != "" || strings.TrimSpace(strings.ReplaceAll(prev.Text, "【图片】", "")) != "" {
		return nil
	}
	return &prev
}

func (p *Pool) describeBoundImages(ctx context.Context, sourceID string, urls []string, opportunityID string) *corecontext.MessageImageEvidence {
	if len(urls) == 0 {
		return nil
	}
	evidence := &corecontext.MessageImageEvidence{EventID: sourceID, Total: len(urls)}
	if p.deps.MessageImages != nil {
		view, cancel := context.WithTimeout(ctx, 18*time.Second)
		defer cancel()
		view = llmmeta.WithCall(view, llmmeta.Call{Purpose: llmmeta.PurposeVision, CorrelationID: opportunityID})
		evidence.Description, evidence.Read = p.deps.MessageImages.DescribeMessageImages(view, urls)
	}
	return evidence
}

func messageImageURLs(source event.Event) []string {
	var urls []string
	switch source.Channel {
	case event.ChannelQQ:
		var m struct {
			Images      []string `json:"images"`
			ReplyImages []string `json:"reply_images"`
		}
		if json.Unmarshal(source.Payload, &m) != nil {
			return nil
		}
		urls = reasoner.FilterImageURLs(m.Images)
		if source.ReplyTo != "" {
			urls = append(urls, reasoner.FilterImageURLs(m.ReplyImages)...)
		}
		return urls
	case event.ChannelDM:
		var meta struct {
			Images string `json:"images"`
		}
		if json.Unmarshal(source.Payload, &meta) != nil || json.Unmarshal([]byte(meta.Images), &urls) != nil {
			return nil
		}
	case event.ChannelComment:
		var meta struct {
			Pics []string `json:"pics"`
		}
		if json.Unmarshal(source.Payload, &meta) != nil {
			return nil
		}
		urls = meta.Pics
	}
	clean := make([]string, 0, len(urls))
	for _, raw := range urls {
		if trimmed := strings.TrimSpace(raw); trimmed != "" && !slices.Contains(clean, trimmed) {
			clean = append(clean, trimmed)
		}
	}
	return clean
}
