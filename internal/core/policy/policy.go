// Package policy 集中称呼仲裁、隐私、事实帧、动作与工具权限等硬规则。
package policy

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/core/self"
)

// AliasDecision 是称呼仲裁结果。
type AliasDecision struct {
	Alias      string
	Source     string
	Reason     string
	Allowed    bool
	SelfIntent bool
}

// ResolveAlias 按“本人意愿 > 围观意见；平台安全 > 本人意愿”裁决称呼。
func ResolveAlias(bindings []self.AliasBinding, threadID, ownerID, displayName string, crowd []string, at time.Time) AliasDecision {
	if active, ok := self.Current(bindings, threadID, ownerID, at); ok {
		if SafeAlias(active.Alias) {
			return AliasDecision{Alias: active.Alias, Source: "self_intent", Reason: "本人明确授权", Allowed: true, SelfIntent: true}
		}
		return AliasDecision{Alias: displayName, Source: "platform_safety", Reason: "本人称呼不安全，回退昵称", Allowed: false, SelfIntent: true}
	}
	for _, candidate := range crowd {
		candidate = strings.TrimSpace(candidate)
		if candidate == "" {
			continue
		}
		if !SafeAlias(candidate) {
			return AliasDecision{Alias: displayName, Source: "platform_safety", Reason: "围观称呼不安全，回退昵称", Allowed: false}
		}
	}
	return AliasDecision{Alias: displayName, Source: "display_name", Reason: "没有本人授权，使用平台昵称", Allowed: true}
}

// SafeAlias 是平台安全与长度硬约束。
func SafeAlias(alias string) bool {
	alias = strings.TrimSpace(alias)
	if alias == "" || utf8.RuneCountInString(alias) > 16 {
		return false
	}
	if strings.ContainsAny(alias, "\x00\r\n") {
		return false
	}
	for _, banned := range []string{"傻逼", "废物", "母狗", "死全家"} {
		if strings.Contains(alias, banned) {
			return false
		}
	}
	return true
}

// CanRead 是隐私边界纯函数；真正强制仍由 repository SQL 完成。
func CanRead(scope event.Scope, ownerID string, audience event.Audience) bool {
	return event.Visible(scope, ownerID, audience)
}

// AllowedScopes 返回受众可读取的 scope 集合，供 SQL 参数化过滤使用。
func AllowedScopes(audience event.Audience) []event.Scope {
	out := []event.Scope{event.ScopePublic}
	if (!audience.Private && audience.ThreadID != "") || audience.VerifiedDM() {
		out = append(out, event.ScopeRoom)
	}
	if event.Visible(event.ScopeUserPrivate, audience.ActorID, audience) {
		out = append(out, event.ScopeUserPrivate)
	}
	if audience.Channel == event.ChannelOperator || audience.Channel == event.ChannelSystem {
		out = append(out, event.ScopeSystem)
	}
	return out
}

// Frame 是“玩梗/事实”分帧。
type Frame string

const (
	FrameHumor Frame = "humor"
	FrameFact  Frame = "fact"
)

// DetectFrame 根据用户认真求证信号切换事实帧；默认保留玩梗空间。
func DetectFrame(text string) Frame {
	for _, marker := range []string{"认真的", "说真的", "别开玩笑", "你确定", "查一下", "到底", "证据", "你是不是在骗", "你需要解释"} {
		if strings.Contains(text, marker) {
			return FrameFact
		}
	}
	return FrameHumor
}

// ClaimFromText 把用户对主体的质疑解析成事实检测类别。
func ClaimFromText(text string) self.FactClaim {
	kind := self.FactUnknown
	switch {
	case strings.Contains(text, "上线") || strings.Contains(text, "在线") || strings.Contains(text, "没播") || strings.Contains(text, "直播"):
		kind = self.FactOnline
	case strings.Contains(text, "你说") || strings.Contains(text, "说过"):
		kind = self.FactSaid
	case strings.Contains(text, "做过") || strings.Contains(text, "答应"):
		kind = self.FactDid
	}
	return self.FactClaim{Kind: kind, Subject: "self", Raw: text}
}

// Risk 是工具外发风险等级。
type Risk string

const (
	RiskRead       Risk = "read"
	RiskWriteLocal Risk = "write_local"
	RiskWrite      Risk = "write"
	RiskExternal   Risk = "external"
)

// ToolRequest 是一次工具调用策略输入。
type ToolRequest struct {
	Tool           string
	Risk           Risk
	Channel        event.Channel
	ThreadID       string
	Summary        string
	IdempotencyKey string
}

// ToolDecision 是工具策略结果。
type ToolDecision struct {
	Allowed          bool
	RequiresApproval bool
	Code             string
	Reason           string
}

// ToolPolicy 对工具调用做风险分级、白名单与审批要求。
type ToolPolicy struct {
	AutoApproveRead    bool
	Whitelist          map[string]bool
	RequireForExternal bool
	RequireForWrite    bool
}

// DefaultToolPolicy 默认只自动放行只读工具。
func DefaultToolPolicy() ToolPolicy {
	return ToolPolicy{AutoApproveRead: true, Whitelist: map[string]bool{}, RequireForExternal: true, RequireForWrite: true}
}

// Decide 返回工具调用策略。
func (p ToolPolicy) Decide(req ToolRequest) ToolDecision {
	tool := strings.TrimSpace(req.Tool)
	if tool == "" {
		return ToolDecision{Code: "invalid_tool", Reason: "工具名为空"}
	}
	if p.Whitelist[tool] {
		return ToolDecision{Allowed: true, Code: "whitelisted", Reason: "工具在主人白名单"}
	}
	switch req.Risk {
	case RiskRead:
		if p.AutoApproveRead {
			return ToolDecision{Allowed: true, Code: "read_only", Reason: "只读工具自动放行"}
		}
		return ToolDecision{Code: "read_needs_approval", Reason: "只读工具也要求审批"}
	case RiskWrite, RiskWriteLocal:
		if p.RequireForWrite {
			return ToolDecision{Code: "write_needs_approval", Reason: "写操作需要主人确认"}
		}
		return ToolDecision{Allowed: true, Code: "write_allowed", Reason: "写操作策略放行"}
	case RiskExternal:
		if p.RequireForExternal {
			return ToolDecision{Code: "external_needs_approval", Reason: "外发动作需要主人确认"}
		}
		return ToolDecision{Allowed: true, Code: "external_allowed", Reason: "外发策略放行"}
	default:
		return ToolDecision{Code: "unknown_risk", Reason: "未知工具风险等级"}
	}
}

// ActionPolicy 是 action.Authorizer 的默认实现。
type ActionPolicy struct {
	AutoApproveLive    bool
	AutoApproveComment bool
	AutoApproveDM      bool
	MaxLiveRunes       int
	BlockedWords       []string
}

// DefaultActionPolicy 直播短句自动放行，评论/私信默认等待审批。
func DefaultActionPolicy() ActionPolicy {
	return ActionPolicy{AutoApproveLive: true, MaxLiveRunes: 40}
}

// Authorize 实现 action.Authorizer。
func (p ActionPolicy) Authorize(_ context.Context, act action.Action) (action.Decision, error) {
	text := strings.TrimSpace(act.Text)
	if text == "" {
		return action.Decision{Code: "empty", Reason: "空回复"}, nil
	}
	if act.Channel == event.ChannelLive && utf8.RuneCountInString(text) > p.MaxLiveRunes {
		return action.Decision{Code: "live_too_long", Reason: "直播回复超过平台长度"}, nil
	}
	for _, word := range p.BlockedWords {
		if word != "" && strings.Contains(text, word) {
			return action.Decision{Code: "blocked_word", Reason: "回复命中硬禁用词"}, nil
		}
	}
	switch act.Channel {
	case event.ChannelLive:
		if p.AutoApproveLive {
			return action.Decision{Allowed: true, Code: "live_auto", Reason: "直播短句自动放行"}, nil
		}
		return action.Decision{RequiresApproval: true, Risk: "write", Code: "live_approval", Reason: "直播回复需要审批"}, nil
	case event.ChannelComment:
		if p.AutoApproveComment {
			return action.Decision{Allowed: true, Code: "comment_auto", Reason: "评论自动放行"}, nil
		}
		return action.Decision{RequiresApproval: true, Risk: "external", Code: "comment_approval", Reason: "评论外发需要审批"}, nil
	case event.ChannelDM, event.ChannelQQ:
		if p.AutoApproveDM {
			return action.Decision{Allowed: true, Code: "dm_auto", Reason: "私信自动放行"}, nil
		}
		return action.Decision{RequiresApproval: true, Risk: "external", Code: "dm_approval", Reason: "私信外发需要审批"}, nil
	default:
		return action.Decision{Code: "unsupported_channel", Reason: "不支持的动作通道"}, nil
	}
}

// SceneAliases 返回场景中某用户可见的称呼决策。
func SceneAliases(s scene.Scene, at time.Time) map[string]AliasDecision {
	out := map[string]AliasDecision{}
	for _, p := range s.Participants {
		out[p.ID] = ResolveAlias(s.Aliases, s.ThreadID, p.ID, p.Name, nil, at)
	}
	return out
}

// ErrPolicyDenied 表示策略拒绝；调用方不得把它当作可重试失败。
var ErrPolicyDenied = errors.New("策略拒绝")
