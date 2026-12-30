package worker

import (
	cc "RaiseMyFish/internal/core/context"
	"context"
	"errors"
	"strings"

	"RaiseMyFish/internal/core/attention"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/reasoner"
	"RaiseMyFish/internal/core/scene"
	"RaiseMyFish/internal/runtime/toolruntime"
)

// RouteDecision 是确定性双档固定前缀路由决策结果。
type RouteDecision struct {
	Tier     toolruntime.Tier
	Reason   string
	MaxSteps int
}

var strongIntentMarkers = []string{
	"详细",
	"细说",
	"展开讲讲",
	"展开说说",
	"具体讲讲",
	"记得",
	"以前",
	"上次",
	"聊过",
	"回忆",
	"之前说过",
}

// SelectRouteTier 按渠道与确定性规则将本轮机会路由到 Fast 或 Strong 固定前缀档位。
// - KindLiveRoom 主动插话固定走 Fast 且 0 步工具；
// - dm / qq_private（isPrivate 或 sceneKind==KindDM）走 Strong 档（StrongMaxSteps=4）；
// - 公开渠道（live / comment）中被明确要求详细解释或回忆历史时走 Strong 档；
// - 其余 live 弹幕、qq_group、普通 comment 走 Fast 档（FastMaxSteps=2）。
func SelectRouteTier(op attention.Opportunity, sceneKind scene.Kind, isPrivate bool) RouteDecision {
	if op.Kind == attention.KindLiveRoom {
		return RouteDecision{
			Tier:     toolruntime.TierFast,
			Reason:   "live_room_proactive",
			MaxSteps: 0,
		}
	}
	if op.Channel == event.ChannelQQ && (sceneKind == scene.KindQQ || strings.Contains(strings.ToLower(op.ThreadID), ":group:")) {
		return RouteDecision{Tier: toolruntime.TierFast, Reason: "qq_group", MaxSteps: toolruntime.FastMaxSteps}
	}
	if op.Channel == event.ChannelDM || sceneKind == scene.KindDM || isPrivate || isPrivateQQThread(op.Channel, op.ThreadID, sceneKind) {
		return RouteDecision{
			Tier:     toolruntime.TierStrong,
			Reason:   "private_channel",
			MaxSteps: toolruntime.StrongMaxSteps,
		}
	}
	if hasStrongIntentMarker(triggerText(op)) {
		return RouteDecision{
			Tier:     toolruntime.TierStrong,
			Reason:   "explicit_detail_or_recall",
			MaxSteps: toolruntime.StrongMaxSteps,
		}
	}
	return RouteDecision{
		Tier:     toolruntime.TierFast,
		Reason:   "default_fast",
		MaxSteps: toolruntime.FastMaxSteps,
	}
}

func isPrivateQQThread(ch event.Channel, threadID string, sceneKind scene.Kind) bool {
	if ch != event.ChannelQQ {
		return false
	}
	if sceneKind == scene.KindDM {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(threadID))
	if strings.Contains(lower, ":group:") {
		return false
	}
	return strings.Contains(lower, ":private:") || strings.Contains(lower, ":dm:")
}

func hasStrongIntentMarker(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	for _, marker := range strongIntentMarkers {
		if strings.Contains(trimmed, marker) {
			return true
		}
	}
	return false
}

// ShouldDegradeStrongToFast 判定 Strong 档错误是否应显式降级到 Fast 档兜底。
// 仅对超时与上游 5xx / 可重试网络传输瞬时故障降级；主动取消与 4xx/业务配置类错误不降级。
func ShouldDegradeStrongToFast(err error) bool {
	if err == nil || reasoner.BillingOrAuthStatus(err) != 0 {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var typed *reasoner.Error
	if errors.As(err, &typed) {
		code := strings.ToLower(strings.TrimSpace(typed.Code))
		if code == "timeout" || strings.HasPrefix(code, "http_5") {
			return true
		}
		if typed.Retryable && (code == "network_timeout" || code == "network_error" || code == "read_body") {
			return true
		}
		return false
	}
	return false
}

func purposeForReply(tier toolruntime.Tier, degraded bool) string {
	if degraded {
		return "reply_degraded_fast"
	}
	if tier == toolruntime.TierStrong {
		return "reply_strong"
	}
	return "reply_fast"
}

type tierRuntime struct {
	calibrator    *cc.TokenCalibrator
	reasoner      reasoner.Reasoner
	model         string
	providerScope string
	toolLoop      *toolruntime.Loop
}

func (p *Pool) runtimeForTier(tier toolruntime.Tier) tierRuntime {
	if tier == toolruntime.TierStrong {
		r := p.deps.StrongReasoner
		if r == nil {
			r = p.deps.Reasoner
		}
		model := strings.TrimSpace(p.deps.StrongModel)
		if model == "" {
			model = strings.TrimSpace(p.deps.DefaultModel)
		}
		scope := strings.TrimSpace(p.deps.StrongProviderScope)
		if scope == "" {
			scope = strings.TrimSpace(p.deps.ProviderScope)
		}
		loop := p.deps.StrongToolLoop
		if loop == nil {
			loop = p.deps.ToolLoop
		}
		return tierRuntime{
			calibrator: p.deps.StrongCalibrator, reasoner: r,
			model:         model,
			providerScope: scope,
			toolLoop:      loop,
		}
	}
	loop := p.deps.FastToolLoop
	if loop == nil && p.deps.StrongToolLoop == nil {
		loop = p.deps.ToolLoop
	}
	return tierRuntime{
		calibrator: p.deps.Calibrator, reasoner: p.deps.Reasoner,
		model:         strings.TrimSpace(p.deps.DefaultModel),
		providerScope: strings.TrimSpace(p.deps.ProviderScope),
		toolLoop:      loop,
	}
}

func qqHistoryAllowed(ctx context.Context, s toolruntime.TemporalRuntime, r cc.Request) bool {
	if s == nil {
		return false
	}
	u, err := toolruntime.TemporalAudience(ctx, s, r)
	return err == nil && u.AllowPrivateChannel
}
