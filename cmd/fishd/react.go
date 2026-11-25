package main

// ReAct 思考链：工厂、触发判定、执行与模型/记账适配。

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"RaiseMyFish/internal/brain"
	"RaiseMyFish/internal/brain/provider"
	"RaiseMyFish/internal/config"
	"RaiseMyFish/internal/database"
	"RaiseMyFish/internal/event"
	"RaiseMyFish/internal/knowledge"
	"RaiseMyFish/internal/llmmeta"
	"RaiseMyFish/internal/memory"
	"RaiseMyFish/internal/presence"
	"RaiseMyFish/internal/reasoning"
	"RaiseMyFish/internal/store"
	"RaiseMyFish/internal/trace"
	"go.uber.org/zap"
)

// reactFactory 按事件 Scope 现造一个 ReAct Agent；nil 表示不启用 ReAct。
//
// 为什么是工厂而不是单个实例：工具要在**当前事件**的 Scope 内查询，
// 并发 worker 共享一个可变 Scope 会串会话（数据竞争 + 隐私越界）。
// fromID 是本条事件的发送者平台 UID，供「我是谁」做精确身份查询。
// knowledgePreloaded 表示 Prepare 已把知识写进资料段，工厂据此不再注册
// knowledge_search（避免同一轮重复召回）；零命中时传 false，工具保留。
// channel 决定本次的步数/超时预算：弹幕 3 步/8 秒，评论、私信可更长。
type reactFactory func(scope memory.Scope, fromID string, knowledgePreloaded bool, channel event.Channel) (*reasoning.Agent, error)

// reactRuntime 是 Generate 阶段用到的 ReAct 装配：工厂 + 触发策略。
//
// 这里**刻意不带结果缓存**：ReAct 的最终答案依赖现场状态、提问人身份、
// 双方最近对话和时间，同一句话隔 30 秒再问，正确答案就可能变了。
// 缓存最终答案会造成「同房间跨人复用」（A 问的答案发给 B）和
// 「纠正后仍复用旧回答」（用户说「不是那个」但拿到同样的答复）。
// 需要省钱时应该缓存**只读检索结果**（记忆/知识/档案），而不是成品回复。
type reactRuntime struct {
	factory      reactFactory
	defaultReact bool
	// budget 与单步 Brain 使用同一口径；runReact 通过 brain.Prepare 统一校验与裁剪。
	budget brain.Budget
	// outputReserve 是从 prompt 预算里给模型输出预留的字节数（与 MaxReplyTokens 同口径）。
	// 实际请求预算 = budget.MaxPromptTokens - outputReserve。
	outputReserve int
	// finalReserve 是从本轮预算里给「最终正文」留的时间：准备（读取/召回/
	// embedding/Prepare）与 ReAct 工具都在父 deadline 减预留的 prepCtx 内跑，
	// 即使 ReAct 把准备段耗光，回落单步生成仍有时间。
	finalReserve time.Duration
	// reflect 是 Reflection 触发策略；零值时 live 默认开启、评论/私信关闭。
	reflect reasoning.ReflectPolicy
	// shortPathMaxRunes 是评论/私信走单步的长度阈值；0 表示全部 ReAct。
	shortPathMaxRunes int
}

// reflectAllows 是通道级门禁：评论/私信未显式开启时不做自检。
// 长度/工具/问答的细粒度判定在 reasoning.ReflectPolicy.ShouldReflect 中，
// 由 Agent 收尾时按最终草稿执行；这里只挡掉「整条通道关闭」。
func (r *reactRuntime) reflectAllows(channel event.Channel) bool {
	switch channel {
	case event.ChLive:
		return true
	case event.ChComment:
		return r != nil && r.reflect.Comment
	case event.ChDM:
		return r != nil && r.reflect.DM
	default:
		return false
	}
}

// shouldUseReAct 判断这条弹幕要不要走多步思考。
//
// default_react=true（默认）：只有短句保持单步，其余全走 ReAct，
// 不再依赖「梗/刚才」这类词表——词表漏判就查不到记忆，可用性优先。
// default_react=false：保留旧两段式，仅命中召回线索时走 ReAct。
//
// shouldUseReAct 判断这条事件要不要走多步思考。
//
// 评论/私信恒走 ReAct：它们没有直播弹幕的实时节奏约束，思考阶段是功能要求，
// 不受 default_react（弹幕策略）影响。
// 弹幕在 default_react=true 时全量走 ReAct（含短句）——可用性优先，
// 短句也可能需要查记忆/知识（「记得吗」「摸我」），不再按长度区分；
// default_react=false 时保留旧两段式，仅命中召回线索时走 ReAct。
func shouldUseReAct(channel event.Channel, text string, defaultReact bool) bool {
	return shouldUseReActWithShortPath(channel, text, defaultReact, 0)
}

// shouldUseReActWithShortPath 增加 L3 快慢双路径：评论/私信短于阈值时走单步。
//
// shortPathMaxRunes=0 保持旧行为（评论/私信恒走 ReAct）。
func shouldUseReActWithShortPath(channel event.Channel, text string, defaultReact bool, shortPathMaxRunes int) bool {
	switch channel {
	case event.ChComment, event.ChDM:
		if shortPathMaxRunes > 0 && utf8.RuneCountInString(strings.TrimSpace(text)) <= shortPathMaxRunes {
			return false
		}
		return true
	}
	if defaultReact {
		return true
	}
	d := reasoning.Decide(text)
	return d.NeedMemory || d.NeedKnowledge
}

// reasoningOptionsForChannel 取该通道的 ReAct 预算；未覆盖的通道用弹幕预算。
func reasoningOptionsForChannel(r config.Reasoning, channel event.Channel) reasoning.Options {
	steps, timeoutMS := r.MaxSteps, r.TimeoutMS
	switch channel {
	case event.ChComment:
		steps, timeoutMS = r.Comment.MaxSteps, r.Comment.TimeoutMS
	case event.ChDM:
		steps, timeoutMS = r.DM.MaxSteps, r.DM.TimeoutMS
	}
	if steps <= 0 {
		steps = r.MaxSteps
	}
	if timeoutMS <= 0 {
		timeoutMS = r.TimeoutMS
	}
	return reasoning.Options{
		MaxSteps: steps, Timeout: time.Duration(timeoutMS) * time.Millisecond,
		// 工具步与反思预算分离：工具可用满 steps，反思仍有一次独立机会。
		MaxToolSteps:  steps,
		ReflectBudget: r.ReflectBudget,
	}
}

// reasoningLabel 是提示词里的回复对象称呼（评论/私信不是弹幕）。
func reasoningLabel(channel event.Channel) string {
	switch channel {
	case event.ChComment:
		return "评论"
	case event.ChDM:
		return "私信"
	case event.ChLive:
		return "直播弹幕"
	default:
		return "弹幕"
	}
}

// prepareDeadline 给「准备 + ReAct」划出预算：父 deadline 减去最终正文预留。
//
// 预留按剩余时间的一半封顶：剩余本来就不多时，不能让准备阶段 0 预算直接超时，
// 否则回落单步反而一点时间拿不到。没有 deadline 或没有预留时原样返回父 ctx。
func prepareDeadline(ctx context.Context, reserve time.Duration) (context.Context, context.CancelFunc) {
	if reserve <= 0 {
		return ctx, func() {}
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		return ctx, func() {}
	}
	remaining := time.Until(deadline)
	if remaining <= 0 {
		return ctx, func() {}
	}
	if half := remaining / 2; reserve > half {
		reserve = half
	}
	if reserve <= 0 {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, deadline.Add(-reserve))
}

// runReact 执行一次 ReAct 并记录预算相关日志（步数/工具/降级/耗时）。
//
// 不做结果缓存：最终答案依赖现场、提问人、最近对话与时间，
// 复用成品会带来跨人串答案和「纠正后照旧」两类错误（见 reactRuntime 注释）。
//
// 上下文与单步 Brain 同源：input 是 ContextBuilder 组装的统一快照，
// 经 brain.Prepare 完成与单步完全相同的校验/预算裁剪后进入 user 段。
// 准备失败是明确停止：不再「渲染失败只带问题」继续，回落策略交给调用方。
//
// 返回值带 Result（含 Evidence）：调用方在 Text 为空回落单步时，
// 把已验证的工具观察注入普通 Brain，避免「查对了但回落又不知道」。
func runReact(ctx context.Context, runtime *reactRuntime, scope memory.Scope, ev event.Event, task brain.Task, input brain.ContextInput, log *zap.Logger) (reasoning.Result, error) {
	if runtime == nil || runtime.factory == nil {
		return reasoning.Result{}, nil
	}
	// 账本关联：ReAct 的每次模型调用都归属这条事件（只带 ID，不带正文）。
	ctx = llmmeta.WithCall(ctx, llmmeta.Call{Purpose: llmmeta.PurposeReact, CorrelationID: ev.ID})
	maxPrompt := runtime.budget.MaxPromptTokens
	if maxPrompt <= 0 {
		maxPrompt = brain.DefaultBudget().MaxPromptTokens
	}
	// 通道级预算只允许调小，避免评论/私信挤占直播的实时预算。
	if input.MaxPromptTokens > 0 && input.MaxPromptTokens < maxPrompt {
		maxPrompt = input.MaxPromptTokens
	}
	outputReserve := runtime.outputReserve
	if outputReserve < 0 {
		outputReserve = 0
	}
	// 实际请求预算：配置的 prompt 上限再给模型输出留出空间。
	promptLimit := maxPrompt - outputReserve
	if promptLimit <= 0 {
		log.Warn("ReAct 提示预算不足，本轮不调用模型",
			zap.String("action", "react_budget"),
			zap.String("event_id", ev.ID),
			zap.Int("max_prompt_tokens", maxPrompt),
			zap.Int("output_reserve", outputReserve),
		)
		return reasoning.Result{Degraded: true, Reason: reasoning.DegradeBudget}, nil
	}
	limit := promptLimit
	var (
		prepared           brain.Prepared
		agent              *reasoning.Agent
		reactIn            reasoning.Input
		knowledgePreloaded bool
	)
	for attempt := 1; attempt <= reactBudgetAttempts; attempt++ {
		var err error
		prepared, err = brain.Prepare(ctx, task, input, brain.Budget{
			MaxPromptTokens:        limit,
			KnowledgeBudgetPercent: runtime.budget.KnowledgeBudgetPercent,
		})
		if err != nil {
			if isBrainBudgetError(err) {
				log.Warn("ReAct 上下文装不进预留预算，回落单步",
					zap.String("action", "react_budget"),
					zap.String("event_id", ev.ID),
					zap.Int("prepare_limit", limit),
					zap.Int("prompt_limit", promptLimit),
					zap.Error(err),
				)
				return reasoning.Result{Degraded: true, Reason: reasoning.DegradeBudget}, nil
			}
			return reasoning.Result{}, fmt.Errorf("准备 ReAct 生成输入失败：%w", err)
		}
		// 知识已注入资料段 → 不再注册 knowledge_search，避免同一轮重复召回；
		// 零命中（IncludedIDs 为空）时保留工具，模型可以换关键词主动查。
		knowledgePreloaded = prepared.KnowledgeInjected()
		agent, err = runtime.factory(scope, ev.FromID, knowledgePreloaded, ev.Channel)
		if err != nil || agent == nil {
			return reasoning.Result{}, err
		}
		reactIn = reasoning.Input{
			System:       prepared.Messages[0].Content,
			Context:      prepared.Context,
			Injection:    input.Injection,
			Question:     prepared.Question,
			Label:        reasoningLabel(ev.Channel),
			PromptBudget: promptLimit,
			// 弹幕通道先想三层再回；是否反思由策略按通道/长度/工具决定。
			ThinkDeep: ev.Channel == event.ChLive,
			Reflect:   runtime.reflectAllows(ev.Channel),
		}
		// Prepare 只算了人格与资料段；这里补上工具协议、消息框架与最坏观察预留。
		base := agent.Estimate(reactIn)
		reserve := agent.ObservationReserve()
		if base+reserve <= promptLimit || (attempt == reactBudgetAttempts && base <= promptLimit) {
			break
		}
		// 下一轮把 Prepare 收紧到「固定追加部分 + 最坏观察」也装得下的上限。
		extra := base - prepared.Estimate
		next := promptLimit - extra - reserve
		if next >= limit {
			next = limit - minReActPrepareBytes
		}
		if next < minReActPrepareBytes {
			log.Warn("ReAct 预留工具协议/观察后预算不足，回落单步",
				zap.String("action", "react_budget"),
				zap.String("event_id", ev.ID),
				zap.Int("prepare_limit", limit),
				zap.Int("prompt_limit", promptLimit),
				zap.Int("prompt_base_estimate", base),
				zap.Int("observation_reserve", reserve),
			)
			return reasoning.Result{Degraded: true, Reason: reasoning.DegradeBudget}, nil
		}
		limit = next
	}
	if prepared.Truncated {
		log.Warn("ReAct 上下文超出预算已裁剪",
			zap.String("action", "react_context"),
			zap.String("event_id", ev.ID),
		)
	}
	started := time.Now()
	res, err := agent.Run(ctx, reactIn)
	elapsed := time.Since(started).Milliseconds()
	log.Info("ReAct 执行完成",
		zap.String("action", "react"),
		zap.String("event_id", ev.ID),
		zap.Int("steps", res.Steps),
		zap.Strings("tools_used", res.Tools),
		zap.Int("evidence", len(res.Evidence)),
		zap.Bool("knowledge_preloaded", knowledgePreloaded),
		zap.Bool("degraded", res.Degraded),
		zap.String("degrade_reason", res.Reason),
		zap.Int64("latency_ms", elapsed),
		zap.String("estimator", provider.EstimatorVersion),
		zap.Int("prepared_estimate", prepared.Estimate),
		zap.Int("prompt_limit", promptLimit),
		zap.Int("output_reserve", outputReserve),
		zap.Int("prompt_bytes", res.PromptBytes),
		zap.Bool("reflect_called", res.ReflectCalled),
		zap.Bool("reflect_changed", res.ReflectChanged),
		zap.String("reflect_skip_reason", res.ReflectSkippedReason),
		zap.Int("reflect_prompt_bytes", res.ReflectPromptBytes),
	)
	// 归因只记「改没改/为什么没改」，不记草稿与改写全文。
	if res.ReflectCalled {
		log.Info("ReAct 反思归因",
			zap.String("action", "react_reflect"),
			zap.String("event_id", ev.ID),
			zap.Bool("changed", res.ReflectChanged),
			zap.Int("prompt_bytes", res.ReflectPromptBytes),
		)
	}
	logReActUsage(log, ev, agent)
	return res, err
}

// reactBudgetAttempts 是「Prepare → 计算实际请求 → 收紧再 Prepare」的最大轮数。
// 正常一轮就够；只有工具协议/观察预留把 Prepare 顶出预算时才需要重来。
const reactBudgetAttempts = 3

// minReActPrepareBytes 是继续收紧 Prepare 的下限；再小连人格与当前问题都放不下。
const minReActPrepareBytes = 512

// isBrainBudgetError 判断是否为明确的预算错误（可安全回落，不算执行故障）。
func isBrainBudgetError(err error) bool {
	var budgetErr *brain.Error
	return errors.As(err, &budgetErr) && budgetErr.Kind == brain.KindBudget
}

// logReActUsage 记录服务端返回的真实用量；未知字段只标 known=false，不编造 0。
func logReActUsage(log *zap.Logger, ev event.Event, agent *reasoning.Agent) {
	usage, ok := agent.Usage()
	if !ok {
		return
	}
	fields := []zap.Field{
		zap.String("action", "react_usage_summary"),
		zap.String("event_id", ev.ID),
		zap.Int("calls", usage.Calls),
		zap.Bool("input_tokens_known", usage.InputKnown),
		zap.Bool("output_tokens_known", usage.OutputKnown),
	}
	if usage.InputKnown {
		fields = append(fields, zap.Int("input_tokens", usage.InputTokens))
	}
	if usage.OutputKnown {
		fields = append(fields, zap.Int("output_tokens", usage.OutputTokens))
	}
	log.Info("ReAct 实际用量", fields...)
}

// buildReasonerFactory 装配 ReAct：模型走主路由，工具走记忆/知识/状态/历史。
//
// viewerSearch 为 nil 时不注册 viewer_search；其余工具照旧。
// giftGate 是可选的动态送礼开关（面板热更新），nil 时用配置值。
// sideLimiter 由进程装配一次，跨事件共享限频；每个事件仍各自建工具箱（Scope/Room 不共享）。
// 返回 nil 表示不启用（配置关闭、没模型、或一个工具都装不起来）——此时 serve 仍走单步。
func buildReasonerFactory(cfg config.Config, mem memory.Reader, know knowledge.Reader, pres *presence.Table, events *database.EventRepo, viewerSearch reasoning.ViewerProfileSearcher, profiles reasoning.ViewerProfileLoader, quota reasoning.QuotaSource, exec toolExecutors, usage store.UsageRepo, giftGate func() bool, sideLimiter *reasoning.SideEffectLimiter, log *zap.Logger) (reactFactory, error) {
	if !cfg.Reasoning.Enabled {
		log.Info("ReAct 未启用（配置关闭）", zap.String("action", "react_disabled"))
		return nil, nil
	}
	blueprint, err := buildReasoningLLM(cfg, usage, log)
	if err != nil {
		return nil, err
	}
	if blueprint == nil {
		log.Info("ReAct 未启用（没有可用模型路由）", zap.String("action", "react_disabled"))
		return nil, nil
	}
	var presenceFn func(time.Time) string
	if pres != nil {
		presenceFn = pres.Summary
	}

	return func(scope memory.Scope, fromID string, knowledgePreloaded bool, channel event.Channel) (*reasoning.Agent, error) {
		// 预算按事件通道现取：评论/私信允许更长思考，弹幕保持 3 步/8 秒。
		opts := reasoningOptionsForChannel(cfg.Reasoning, channel)
		// 预召回命中时把知识工具摘掉：资料已在 Context 里，再查一遍是重复召回。
		// 零命中时保留工具（know 原样传入），让模型能换关键词主动查。
		toolKnowledge := know
		if knowledgePreloaded {
			toolKnowledge = nil
		}
		recall, err := reasoning.BuildTools(reasoning.ToolDeps{
			Memory:    mem,
			Knowledge: toolKnowledge,
			Presence:  presenceFn,
			History:   events,
			Scope:     scope,
		})
		if err != nil {
			return nil, err
		}
		// 只读 8 个：观众史/回复史/直播状态/看直播/额度/时间/画面/搜索；档案语义检索按依赖额外注册
		readonly, err := reasoning.BuildReadOnlyTools(reasoning.ReadOnlyDeps{
			Viewer:       events,
			ViewerSearch: viewerSearch,
			Profiles:     profiles,
			Replies:      events,
			Live:         exec.Live,
			LiveView:     exec.LiveView,
			Quota:        quota,
			QuotaLimit:   cfg.Gift.DailyLimit,
			Frame:        exec.Frame,
			FrameRead:    exec.FrameRead,
			Search:       exec.Search,
			Room:         scope.Session,
			SpeakerUID:   fromID,
			Now:          time.Now,
		})
		if err != nil {
			return nil, err
		}
		boxes := []*reasoning.Toolbox{recall, readonly}
		// 弹幕工具只对 live 注册：一条事件里可发 1-3 条，发送走主动弹幕的 Node 通道。
		// 执行器为 nil（未开启或未装配）时工具不出现，模型也就不会尝试。
		if channel == event.ChLive && exec.Danmaku != nil {
			danmaku, err := reasoning.BuildDanmakuTool(reasoning.DanmakuDeps{
				Sender:  exec.Danmaku,
				Limiter: sideLimiter,
				Actor:   selfMID(cfg),
				Log:     log,
			})
			if err != nil {
				return nil, err
			}
			boxes = append(boxes, danmaku)
		}
		// 副作用 5 个：默认关；关了就不注册，模型连选项都看不见
		if cfg.Reasoning.AllowSideEffectTools {
			side, err := reasoning.BuildSideEffectTools(sideEffectDeps(cfg, quota, exec, scope.Session, giftGate, sideLimiter, log))
			if err != nil {
				return nil, err
			}
			boxes = append(boxes, side)
		}
		if exec.Skills != nil {
			skillBox, err := buildSkillToolbox(exec.Skills)
			if err != nil {
				return nil, err
			}
			if skillBox != nil {
				boxes = append(boxes, skillBox)
			}
		}
		box, err := reasoning.MergeToolboxes(boxes...)
		if err != nil {
			return nil, err
		}
		// 每次事件派生一个适配器：账本行里的通道就是这条弹幕的通道
		llm := &providerLLM{blueprint: blueprint, channel: scope.Channel, log: log}
		// native_tools=on/auto 走原生路径；auto 在 Provider 明确不支持 tools 时
		// 由 providerLLM 自动回落文本，不会让事件直接失败。
		if cfg.Reasoning.NativeTools == "on" || cfg.Reasoning.NativeTools == "auto" {
			return reasoning.NewNative(llm, box, opts, log)
		}
		return reasoning.New(llm, box, opts, log)
	}, nil
}

// buildReasoningLLM 用主模型路由装配 ReAct 的模型蓝图；没启用 LLM 时返回 nil。
//
// 刻意不复用 buildBrains：Brain 走的是完整 prompt 组装，
// 而 ReAct 需要的是「给定 system/user 原样补全」。
// 但记账口径与 Brain 保持一致：每次 Chat 都写一行 llm_usage（含失败调用）。
func buildReasoningLLM(cfg config.Config, usage store.UsageRepo, log *zap.Logger) (*reasoningModel, error) {
	if !cfg.LLM.Enabled || len(cfg.LLM.Routing) == 0 {
		return nil, nil
	}
	key := "default"
	if _, ok := cfg.LLM.Routing[key]; !ok {
		keys := make([]string, 0, len(cfg.LLM.Routing))
		for k := range cfg.LLM.Routing {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		key = keys[0]
	}
	name, prov, model, err := cfg.LLM.Resolve(key)
	if err != nil {
		return nil, fmt.Errorf("解析 ReAct 模型路由失败：%w", err)
	}
	client, err := provider.NewOpenAI(name, prov.BaseURL, prov.APIKey, &http.Client{}, time.Duration(cfg.LLM.AttemptTimeoutMS)*time.Millisecond)
	if err != nil {
		return nil, fmt.Errorf("装配 ReAct 模型客户端失败：%w", err)
	}
	blueprint := &reasoningModel{
		client:      client,
		model:       model,
		maxTokens:   cfg.LLM.MaxReplyTokens,
		temperature: 0.3,
		usage:       usage,
	}
	// 报价可选：没配就记 nil 费用，而不是编一个 0
	if price, ok := prov.Prices[model]; ok {
		blueprint.inUSD = price.InputUSDPerMillion
		blueprint.outUSD = price.OutputUSDPerMillion
	}
	log.Info("ReAct 模型已装配",
		zap.String("action", "react_setup"),
		zap.String("route", key),
		zap.String("model", model),
		zap.Int("max_steps", cfg.Reasoning.MaxSteps),
		zap.Int("timeout_ms", cfg.Reasoning.TimeoutMS),
		zap.Bool("usage_recording", usage != nil),
	)
	return blueprint, nil
}

// reasoningModel 是 ReAct 的模型蓝图：客户端 + 模型名 + 可选单价 + 账本。
//
// 每次事件再派生出 providerLLM（带上该事件的通道），避免共享可变状态。
type reasoningModel struct {
	client      provider.Provider
	model       string
	maxTokens   int
	temperature float64
	inUSD       *float64
	outUSD      *float64
	usage       store.UsageRepo
}

// providerLLM 把 provider.Provider 适配成 reasoning.LLM，并在每次调用后记账。
//
// 每个事件派生一个实例，因此累计的 usage 就是本轮 ReAct 的真实用量；
// 预算日志用它对照「保守字节估计」，不把估计值冒充服务端 usage。
type providerLLM struct {
	blueprint *reasoningModel
	channel   event.Channel
	log       *zap.Logger

	mu                sync.Mutex
	usage             reasoning.Usage
	nativeUnsupported bool
}

// Usage 返回本轮累计的真实用量（服务端未给统计的字段由 Known 标记）。
func (p *providerLLM) Usage() reasoning.Usage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.usage
}

func (p *providerLLM) Complete(ctx context.Context, system, user string) (string, error) {
	at := time.Now()
	resp, err := p.blueprint.client.Chat(ctx, provider.Request{
		Model:       p.blueprint.model,
		Messages:    []provider.Message{{Role: "system", Content: system}, {Role: "user", Content: user}},
		MaxTokens:   p.blueprint.maxTokens,
		Temperature: p.blueprint.temperature,
	})
	// 失败调用也要记（OK=false），否则「模型一直挂」在账本里完全看不见
	p.recordUsage(ctx, at, resp.Usage, err)
	recordTraceUsage(ctx, at, resp.Usage, err)
	if err != nil {
		return "", err
	}
	return resp.Text, nil
}

// CompleteWithTools 是 reasoning.ToolLLM 的原生工具调用适配。
//
// 底层客户端不支持 ToolProvider 时返回 unsupported，让上层按配置降级；
// 既有 Complete/文本 ReAct 完全不受影响。
func (p *providerLLM) CompleteWithTools(ctx context.Context, messages []provider.Message, tools []provider.ToolDefinition) (provider.ToolResponse, error) {
	p.mu.Lock()
	unsupported := p.nativeUnsupported
	p.mu.Unlock()
	if unsupported {
		return p.textFallback(ctx, messages)
	}
	toolClient, ok := p.blueprint.client.(provider.ToolProvider)
	if !ok {
		return p.textFallback(ctx, messages)
	}
	at := time.Now()
	resp, err := toolClient.ChatWithTools(ctx, provider.ToolRequest{
		Model:       p.blueprint.model,
		Messages:    messages,
		MaxTokens:   p.blueprint.maxTokens,
		Temperature: p.blueprint.temperature,
		Tools:       tools,
	})
	p.recordUsage(ctx, at, resp.Usage, err)
	recordTraceUsage(ctx, at, resp.Usage, err)
	var typed *provider.Error
	if errors.As(err, &typed) && typed.Kind == provider.KindUnsupported {
		// Provider 明确不支持 tools：本事件内记住，后续直接走文本，避免每步都撞一次。
		p.mu.Lock()
		p.nativeUnsupported = true
		p.mu.Unlock()
		return p.textFallback(ctx, messages)
	}
	return resp, err
}

// recordTraceUsage 只把服务端返回的元数据写到 llm.step span；不写正文。
func recordTraceUsage(ctx context.Context, at time.Time, usage provider.Usage, err error) {
	attrs := []trace.Attr{trace.A("model_ms", time.Since(at).Milliseconds()), trace.A("ok", err == nil)}
	if usage.InputTokens != nil {
		attrs = append(attrs, trace.A("input_tokens", *usage.InputTokens))
	}
	if usage.OutputTokens != nil {
		attrs = append(attrs, trace.A("output_tokens", *usage.OutputTokens))
	}
	if usage.CachedInputTokens != nil {
		attrs = append(attrs, trace.A("cached_input_tokens", *usage.CachedInputTokens))
	}
	trace.Add(ctx, attrs...)
}

// textFallback 把完整消息（含 tool 观察）压成一次纯文本请求。
// 这是原生路径不可用时的兜底，不承诺工具能力，只保证事件不会因协议不支持而失败。
func (p *providerLLM) textFallback(ctx context.Context, messages []provider.Message) (provider.ToolResponse, error) {
	var system, user strings.Builder
	for i, msg := range messages {
		switch msg.Role {
		case "system":
			if system.Len() > 0 {
				system.WriteString("\n")
			}
			system.WriteString(msg.Content)
		case "tool":
			fmt.Fprintf(&user, "\n工具结果：%s", msg.Content)
		case "assistant":
			if msg.Content != "" {
				fmt.Fprintf(&user, "\n%s", msg.Content)
			}
		default:
			if i == 0 {
				continue
			}
			fmt.Fprintf(&user, "\n%s：%s", msg.Role, msg.Content)
		}
	}
	if user.Len() == 0 {
		user.WriteString("请根据上下文回答。")
	}
	text, err := p.Complete(ctx, system.String(), user.String())
	if err != nil {
		return provider.ToolResponse{}, err
	}
	return provider.ToolResponse{Text: text}, nil
}

// record 写一行 llm_usage。
//
// 记账失败只记日志、绝不上抛：ReAct 是增强能力，不能因为账本写不进去就让弹幕收不到回复。
func (p *providerLLM) recordUsage(ctx context.Context, at time.Time, usage provider.Usage, callErr error) {
	p.mu.Lock()
	p.usage.Calls++
	if n := validTokens(usage.InputTokens); n != nil {
		p.usage.InputTokens += *n
		p.usage.InputKnown = true
	}
	if n := validTokens(usage.OutputTokens); n != nil {
		p.usage.OutputTokens += *n
		p.usage.OutputKnown = true
	}
	p.mu.Unlock()
	if p.blueprint.usage == nil {
		return
	}
	row := store.Usage{
		At:                at.UTC(),
		Channel:           p.channel,
		Purpose:           string(llmmeta.PurposeReact),
		Model:             p.blueprint.model,
		CorrelationID:     llmmeta.SafeCorrelationID(llmmeta.From(ctx).CorrelationID),
		InputTokens:       validTokens(usage.InputTokens),
		OutputTokens:      validTokens(usage.OutputTokens),
		CachedInputTokens: validTokens(usage.CachedInputTokens),
		CostUSD:           p.cost(usage),
		Milliseconds:      int(time.Since(at).Milliseconds()),
		OK:                callErr == nil,
	}
	// 父 ctx 可能已经超时（ReAct 预算耗尽），记账用脱离取消的 ctx，但只给 2 秒
	accountCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := p.blueprint.usage.RecordUsage(accountCtx, row); err != nil {
		p.log.Warn("ReAct 记账失败",
			zap.String("action", "react_usage"),
			zap.String("result", "failed"),
			zap.String("ch", string(p.channel)),
			zap.String("model", row.Model),
			zap.Int("cost_ms", row.Milliseconds),
			zap.Error(err),
		)
	}
}

// cost 与 Brain 同一口径：缺 token 或缺报价就是 nil，不编造 0。
func (p *providerLLM) cost(u provider.Usage) *float64 {
	return store.Cost(u.InputTokens, u.OutputTokens, p.blueprint.inUSD, p.blueprint.outUSD)
}

// validTokens 把负数/越界 token 当作未知（nil），不让脏数据进账本。
func validTokens(n *int) *int {
	if n == nil || *n < 0 || int64(*n) > 2147483647 {
		return nil
	}
	return n
}
