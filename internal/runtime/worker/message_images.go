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
	if source == nil || source.ThreadID == "" || source.ActorID == "" || source.ThreadID != audience.ThreadID || source.Channel != audience.Channel || source.ActorID != audience.ActorID || source.Kind != event.KindMessage {
		return nil
	}
	switch source.Channel {
	case event.ChannelQQ:
		if audience.Private && source.Scope != event.ScopeUserPrivate || !audience.Private && source.Scope != event.ScopeRoom {
			return nil
		}
	case event.ChannelDM:
		if source.Scope != event.ScopeUserPrivate || !audience.Private {
			return nil
		}
	case event.ChannelComment:
		if source.Scope != event.ScopePublic || audience.Private {
			return nil
		}
	default:
		return nil
	}
	return messageImageURLs(*source)
}

// 场景只保留事件引用。按机会顺序回读原始载荷，每条都重新核验受众。
func (p *Pool) turnImageURLs(ctx context.Context, ids []string, bound *event.Event, a event.Audience) (string, []string) {
	var urls []string
	var sourceID string
	add := func(e *event.Event) {
		for _, url := range boundImageURLs(e, a) {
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
		if len(urls) == reasoner.MaxTurnImages {
			return sourceID, urls
		}
	}
	if bound != nil && !slices.Contains(ids, bound.ID) {
		add(bound)
	}
	return sourceID, urls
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
			Images []string `json:"images"`
		}
		if json.Unmarshal(source.Payload, &m) != nil {
			return nil
		}
		return reasoner.FilterImageURLs(m.Images)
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
