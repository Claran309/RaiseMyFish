package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/perception"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/self"
	"RaiseMyFish/internal/core/viewer"
	"RaiseMyFish/internal/obs"
	"RaiseMyFish/internal/runtime/contextproviders"
	"RaiseMyFish/internal/runtime/toolruntime"
	"RaiseMyFish/internal/webtools"
)

type toolDeps struct {
	Model         reasoner.Reasoner
	Stores        Stores
	Knowledge     contextproviders.KnowledgeProvider
	Watch         perception.Source
	WatchRuntime  *watchRuntime
	WatchStreamID string
	WatchTimeout  time.Duration
	WebSearch     webtools.Searcher
	SelfID        string
	Now           func() time.Time
	Usage         *obs.UsageRecorder
	DefaultModel  string
	ProviderScope string
}

func buildToolLoop(deps toolDeps) (*toolruntime.Loop, error) {
	var tools []toolruntime.Tool
	if deps.Stores.Memory != nil {
		tools = append(tools, toolruntime.Tool{
			Name: "memory_search", Description: "按关键词查当前用户可见的长期记忆、偏好、情景和关系摘要",
			Risk: "read", Run: func(ctx context.Context, args string, scope toolruntime.Scope) (toolruntime.Output, error) {
				query := strings.TrimSpace(args)
				if query == "" {
					query = toolTriggerText(scope)
				}
				scored, err := deps.Stores.Memory.Search(ctx, memory.Query{
					Audience: scope.ContextRequest.Audience, OwnerID: scope.ActorID,
					ThreadID: scope.ThreadID, Text: query, Limit: 8, Now: scope.ContextRequest.Now,
				})
				if err != nil {
					return toolruntime.Output{}, err
				}
				lines := make([]string, 0, len(scored))
				source := ""
				for _, item := range scored {
					lines = append(lines, fmt.Sprintf("[%s/%s] %s", item.Item.Kind, item.Item.Authority, item.Item.Content))
					if source == "" {
						source = item.Item.ID
					}
				}
				if len(lines) == 0 {
					lines = append(lines, "没有查到相关长期记忆")
				}
				return toolruntime.Output{Summary: strings.Join(lines, "\n"), SourceID: source, Verified: true}, nil
			},
		})
	}
	if deps.Stores.Viewer != nil {
		tools = append(tools, toolruntime.Tool{
			Name: "viewer_profile", Description: "查当前观众或指定 UID 的可见档案、稳定偏好和最近话题",
			Risk: "read", Run: func(ctx context.Context, args string, scope toolruntime.Scope) (toolruntime.Output, error) {
				ownerID := strings.TrimSpace(args)
				if ownerID == "" {
					ownerID = scope.ActorID
				}
				scopeValue := event.ScopeRoom
				if scope.ContextRequest.Audience.Private {
					scopeValue = event.ScopeUserPrivate
				}
				profile, err := deps.Stores.Viewer.GetProfile(ctx, scopeValue, scope.ThreadID, ownerID)
				if err != nil {
					if errors.Is(err, viewer.ErrNotFound) {
						return toolruntime.Output{Summary: "没有可见观众档案", Verified: true}, nil
					}
					return toolruntime.Output{}, err
				}
				text := profile.Summary
				if len(profile.StableFacts) > 0 {
					text += "\n稳定事实：" + strings.Join(profile.StableFacts, "；")
				}
				if len(profile.RecentTopics) > 0 {
					text += "\n最近话题：" + strings.Join(profile.RecentTopics, "、")
				}
				return toolruntime.Output{Summary: strings.TrimSpace(text), SourceID: ownerID, Verified: true}, nil
			},
		})
	}
	if deps.Stores.Self != nil {
		tools = append(tools, toolruntime.Tool{
			Name: "presence_history", Description: "查近期在线/离线区间和最近已确认动作",
			Risk: "read", Run: func(ctx context.Context, _ string, scope toolruntime.Scope) (toolruntime.Output, error) {
				now := scope.ContextRequest.Now
				if now.IsZero() {
					now = deps.Now().UTC()
				}
				allowInternal := scope.ContextRequest.CanReadInternalPresence()
				intervals, err := self.ListPresenceFor(ctx, deps.Stores.Self, now.Add(-7*24*time.Hour), now, 50, allowInternal)
				if err != nil {
					return toolruntime.Output{}, err
				}
				lines := make([]string, 0, len(intervals))
				for _, interval := range intervals {
					state := "离线"
					if interval.Online && interval.EndedAt == nil {
						state = "在线"
					}
					line := fmt.Sprintf("%s %s", state, interval.StartedAt.Format("01-02 15:04"))
					if interval.EndedAt != nil {
						line += " → " + interval.EndedAt.Format("01-02 15:04")
					}
					if interval.PublicText != "" {
						line += "，公开原因：" + interval.PublicText
					}
					if allowInternal && interval.ReasonText != "" {
						line += "，内部原因：" + interval.ReasonText
					}
					lines = append(lines, line)
				}
				if len(lines) == 0 {
					lines = append(lines, "没有近期在场记录")
				}
				return toolruntime.Output{Summary: strings.Join(lines, "\n"), SourceID: "presence", Verified: true}, nil
			},
		})
		tools = append(tools, toolruntime.Tool{
			Name: "live_status", Description: "查当前已知在线/直播相关状态；不代替真实平台查询",
			Risk: "read", Run: func(ctx context.Context, _ string, scope toolruntime.Scope) (toolruntime.Output, error) {
				presence, err := self.CurrentPresenceFor(ctx, deps.Stores.Self, false)
				if err != nil && !errors.Is(err, self.ErrNotFound) {
					return toolruntime.Output{}, err
				}
				text := "当前没有在场记录"
				if presence.ID != 0 {
					state := "离线"
					if presence.Online && presence.EndedAt == nil {
						state = "在线"
					}
					text = "当前状态：" + state
					if presence.PublicText != "" {
						text += "，公开原因：" + presence.PublicText
					}
				}
				return toolruntime.Output{Summary: text, SourceID: fmt.Sprint(presence.ID), Verified: true}, nil
			},
		})
	}
	if deps.Stores.Events != nil {
		tools = append(tools, toolruntime.Tool{
			Name: "history_search", Description: "按关键词或用户查当前线程最近原文；隐私 scope 由 audience 强制",
			Risk: "read", Run: func(ctx context.Context, args string, scope toolruntime.Scope) (toolruntime.Output, error) {
				query := strings.TrimSpace(args)
				events, err := deps.Stores.Events.List(ctx, event.Query{
					ThreadIDs: []string{scope.ThreadID}, Limit: 80,
				})
				if err != nil {
					return toolruntime.Output{}, err
				}
				lines := make([]string, 0, 8)
				source := ""
				for i := len(events) - 1; i >= 0 && len(lines) < 8; i-- {
					item := events[i]
					if !event.Visible(item.Scope, item.ActorID, scope.ContextRequest.Audience) {
						continue
					}
					if query != "" && !strings.Contains(item.Text, query) &&
						!strings.Contains(item.ActorName, query) && !strings.Contains(item.ActorID, query) {
						continue
					}
					lines = append(lines, fmt.Sprintf("%s：%s", item.ActorName, item.Text))
					if source == "" {
						source = item.ID
					}
				}
				if len(lines) == 0 {
					lines = append(lines, "没有查到相关原文")
				}
				return toolruntime.Output{Summary: strings.Join(lines, "\n"), SourceID: source, Verified: true}, nil
			},
		})
	}
	if deps.Stores.Perception != nil {
		tools = append(tools, toolruntime.Tool{
			Name: "perception_recent", Description: "查当前线程最近看播/ASR/画面观察摘要",
			Risk: "read", Run: func(ctx context.Context, _ string, scope toolruntime.Scope) (toolruntime.Output, error) {
				now := scope.ContextRequest.Now
				if now.IsZero() {
					now = deps.Now().UTC()
				}
				observations, err := deps.Stores.Perception.RecentObservations(ctx, scope.ThreadID, now.Add(-6*time.Hour), 10)
				if err != nil {
					return toolruntime.Output{}, err
				}
				lines := make([]string, 0, len(observations))
				for _, observation := range observations {
					if !event.Visible(observation.Scope, observation.OwnerID, scope.ContextRequest.Audience) {
						continue
					}
					lines = append(lines, fmt.Sprintf("[%s] %s", observation.Modality, observation.Summary))
				}
				if len(lines) == 0 {
					lines = append(lines, "没有最近的感知观察")
				}
				return toolruntime.Output{Summary: strings.Join(lines, "\n"), SourceID: "perception", Verified: true}, nil
			},
		})
	}
	if deps.Knowledge != nil {
		tools = append(tools, toolruntime.Tool{
			Name: "knowledge_search", Description: "查人格设定、梗库和审核后的静态知识",
			Risk: "read", Run: func(ctx context.Context, _ string, scope toolruntime.Scope) (toolruntime.Output, error) {
				text, items, err := deps.Knowledge.Brief(ctx, scope.ContextRequest)
				if err != nil {
					return toolruntime.Output{}, err
				}
				source := ""
				if len(items) > 0 {
					source = items[0].ID
				}
				if strings.TrimSpace(text) == "" {
					text = "没有命中知识条目"
				}
				return toolruntime.Output{Summary: text, SourceID: source, Verified: true}, nil
			},
		})
	}
	if deps.Watch != nil {
		watchTools := []struct {
			Name        string
			Description string
			Modality    perception.Modality
		}{
			{Name: "watch_stream", Description: "只看当前直播画面并返回视觉摘要", Modality: perception.ModalityVideo},
			{Name: "transcribe_audio", Description: "只听当前直播音频并返回 ASR 转写", Modality: perception.ModalityAudio},
		}
		for _, spec := range watchTools {
			spec := spec
			timeout := deps.WatchTimeout
			if timeout <= 0 {
				timeout = 90 * time.Second
			}
			tools = append(tools, toolruntime.Tool{
				Name: spec.Name, Description: spec.Description, Risk: "read", Timeout: timeout,
				Run: func(ctx context.Context, args string, scope toolruntime.Scope) (toolruntime.Output, error) {
					streamID := watchToolStreamID(deps.WatchStreamID, args, scope.ThreadID)
					var (
						observation perception.Observation
						err         error
					)
					if source, ok := deps.Watch.(perception.ControlledSource); ok && deps.WatchRuntime != nil {
						request := deps.WatchRuntime.beginObservation(ctx,
							spec.Modality == perception.ModalityVideo, spec.Modality == perception.ModalityAudio)
						if request == nil {
							return toolruntime.Output{}, perception.ErrWatchModalityUnavailable
						}
						defer deps.WatchRuntime.finishObservation(request)
						var observations []perception.Observation
						observations, err = source.ObserveSelected(request.ctx, streamID, request.vision, request.audio)
						ctx = request.branch(spec.Modality)
						if ctx.Err() != nil {
							return toolruntime.Output{}, ctx.Err()
						}
						if len(observations) > 0 {
							observation = observations[0]
						} else if err == nil {
							err = errors.New("看播没有产生观察")
						}
					} else if modal, ok := deps.Watch.(perception.ModalitySource); ok {
						observation, err = modal.ObserveModality(ctx, streamID, spec.Modality)
					} else {
						observation, err = deps.Watch.Observe(ctx, streamID)
					}
					if err != nil {
						return toolruntime.Output{}, err
					}
					observation = perception.Normalize(observation)
					observation.StreamID = streamID
					observation.ThreadID = perception.LiveThreadID(observation.ThreadID)
					if observation.ThreadID == "" {
						observation.ThreadID = perception.LiveThreadID(streamID)
					}
					observedAt := scope.ContextRequest.Now
					if observedAt.IsZero() {
						observedAt = deps.Now().UTC()
					}
					if observation.Start.IsZero() {
						observation.Start = observedAt
					}
					if observation.End.IsZero() {
						observation.End = observedAt
					}
					if deps.Stores.Perception != nil {
						if err := deps.Stores.Perception.SaveObservation(ctx, observation); err != nil {
							return toolruntime.Output{}, err
						}
					}
					if err := ctx.Err(); err != nil {
						return toolruntime.Output{}, err
					}
					text := observation.Summary
					if spec.Modality == perception.ModalityAudio && observation.ASRText != "" {
						text += "\nASR：" + observation.ASRText
					}
					return toolruntime.Output{Summary: text, SourceID: observation.ID, Verified: observation.Confidence >= 0.5}, nil
				},
			})
		}
	}
	if deps.WebSearch != nil {
		tools = append(tools, toolruntime.Tool{
			Name: "web_search", Description: "只读联网搜索；未配置时明确返回未配置",
			Risk: "read", Run: func(ctx context.Context, args string, _ toolruntime.Scope) (toolruntime.Output, error) {
				text, err := deps.WebSearch.Search(ctx, args)
				if err != nil {
					return toolruntime.Output{}, err
				}
				return toolruntime.Output{Summary: text, SourceID: "web_search", Verified: true}, nil
			},
		})
	}
	registry, err := toolruntime.NewRegistry(tools...)
	if err != nil {
		return nil, err
	}
	timeout := 120 * time.Second
	if deps.WatchTimeout > 0 {
		timeout = deps.WatchTimeout*2 + 30*time.Second
	}
	loop, err := toolruntime.New(deps.Model, registry, 3, timeout)
	if err != nil {
		return nil, err
	}
	if deps.Usage != nil {
		loop.SetUsageCallback(toolStepUsageCallback(deps.Usage, deps.DefaultModel, deps.ProviderScope))
	}
	return loop, nil
}

func watchToolStreamID(configured, args, threadID string) string {
	if value := strings.TrimSpace(args); value != "" {
		if streamID := perception.LiveStreamID(value); streamID != "" {
			return streamID
		}
		return value
	}
	if value := strings.TrimSpace(configured); value != "" {
		if streamID := perception.LiveStreamID(value); streamID != "" {
			return streamID
		}
		return value
	}
	if streamID := perception.LiveStreamID(threadID); streamID != "" {
		return streamID
	}
	return ""
}

func toolTriggerText(scope toolruntime.Scope) string {
	if req := scope.ContextRequest; req.Opportunity != nil {
		parts := make([]string, 0, len(req.Opportunity.Triggers))
		for _, trigger := range req.Opportunity.Triggers {
			if text := strings.TrimSpace(trigger.Text); text != "" {
				parts = append(parts, text)
			}
		}
		return strings.Join(parts, "；")
	}
	return ""
}
