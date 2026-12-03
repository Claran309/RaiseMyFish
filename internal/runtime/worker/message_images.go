package worker

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/llmmeta"
)

// MessageImageReader 读取本轮已绑定的消息附图并返回视觉证据。
type MessageImageReader interface {
	DescribeMessageImages(context.Context, []string) (description string, read int)
}

func (p *Pool) describeBoundImages(ctx context.Context, source *event.Event, audience event.Audience, opportunityID string) *corecontext.MessageImageEvidence {
	if source == nil || source.ThreadID != audience.ThreadID || source.Channel != audience.Channel ||
		source.ActorID != audience.ActorID || source.Kind != event.KindMessage {
		return nil
	}
	if (source.Channel == event.ChannelDM && (source.Scope != event.ScopeUserPrivate || !audience.Private)) ||
		(source.Channel == event.ChannelComment && source.Scope != event.ScopePublic) {
		return nil
	}
	urls := messageImageURLs(*source)
	if len(urls) == 0 {
		return nil
	}
	evidence := &corecontext.MessageImageEvidence{EventID: source.ID, Total: len(urls)}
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
