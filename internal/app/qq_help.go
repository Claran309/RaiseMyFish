package app

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/runtime/toolruntime"
)

func isQQHelp(e event.Event, selfID string) bool {
	return addressedCommand(e, selfID, "/help")
}
func addressedCommand(e event.Event, selfID, command string) bool {
	text, mentioned := strings.CutPrefix(strings.TrimSpace(e.Text), "【@我】")
	if !mentioned && selfID != "" {
		text, mentioned = strings.CutPrefix(text, "[CQ:at,qq="+selfID+"]")
	}
	addressed := mentioned || selfID != "" && e.AddresseeID == selfID
	return (e.Private() || addressed) && strings.EqualFold(strings.TrimSpace(text), command)
}

type qqHelpCooldown struct {
	start time.Time
	delay time.Duration // 零值表示正在提交，不可驱逐。
}

// 只在检查和预占时持锁，不跨线程阻塞外发。
func (a *App) reserveQQHelp(thread string) bool {
	const limit = 1024
	a.qqHelpMu.Lock()
	defer a.qqHelpMu.Unlock()
	now := a.Now()
	if a.qqHelpThreads == nil {
		a.qqHelpThreads = make(map[string]qqHelpCooldown)
	}
	if c, ok := a.qqHelpThreads[thread]; ok && (c.delay == 0 || now.Sub(c.start) < c.delay) {
		return false
	}
	if len(a.qqHelpThreads) >= limit {
		var oldest string
		for key, c := range a.qqHelpThreads {
			if c.delay == 0 {
				continue
			}
			if now.Sub(c.start) >= c.delay {
				delete(a.qqHelpThreads, key)
			} else if oldest == "" || c.start.Before(a.qqHelpThreads[oldest].start) {
				oldest = key
			}
		}
		if len(a.qqHelpThreads) >= limit {
			if oldest == "" {
				return false
			}
			delete(a.qqHelpThreads, oldest)
		}
	}
	a.qqHelpThreads[thread] = qqHelpCooldown{}
	return true
}

func (a *App) finishQQHelp(thread string, private, success bool) {
	a.qqHelpMu.Lock()
	defer a.qqHelpMu.Unlock()
	if !success {
		delete(a.qqHelpThreads, thread)
		return
	}
	delay := 20 * time.Second
	if private {
		delay = 8 * time.Second
	}
	a.qqHelpThreads[thread] = qqHelpCooldown{start: a.Now(), delay: delay}
}

func (a *App) qqHelpText(source ...event.Event) string {
	m := a.buildCapabilityManifest()
	var channels, features []string
	names := map[string]string{"channel:qq": "QQ", "channel:live": "B站直播", "channel:comment": "B站评论", "channel:dm": "B站私信"}
	for _, ch := range m.Channels {
		if name := names[ch]; name != "" {
			channels = append(channels, name)
		}
	}
	if slices.Contains(m.Channels, "channel:qq") && !slices.Contains(m.Features, "feature:qq_text_only") {
		features = append(features, "QQ 原生识图")
	}
	for _, item := range []struct{ key, name string }{{"watch", "看播"}, {"watch_vision", "画面识别"}, {"audio", "听播"}, {"knowledge", "知识库"}, {"web_search", "联网搜索"}, {"shadow_memory", "经历记忆"}, {"embedding", "向量记忆"}} {
		if slices.Contains(m.Features, "feature:"+item.key) {
			features = append(features, item.name)
		}
	}
	if slices.Contains(m.Tools, "tool:memory_search") {
		features = append(features, "记忆查询")
	}
	lines := []string{"已启用通道：" + strings.Join(channels, "、")}
	commands := []string{"/help 查看帮助", "/ping 查看在线状态"}
	if _, ok := a.Stores.Experiences.(toolruntime.TemporalRuntime); ok && slices.Contains(m.Channels, "channel:qq") {
		features = append(features, "定时提醒")
		commands = append(commands, "提醒我 年-月-日 时:分 事项（北京时间）", "长期偏好 项目 内容", "硬约束 项目 内容", "更正硬约束 项目 内容")
	}
	if _, ok := a.Stores.Experiences.(person.ChallengeStore); ok && slices.Contains(m.Channels, "channel:dm") && slices.Contains(m.Channels, "channel:qq") {
		commands = append(commands, "仅私聊绑定账号：/bind、/verify、/confirm")
	}
	if len(features) > 0 {
		lines = append(lines, "可用能力："+strings.Join(features, "、"))
	}
	if a.plugins != nil && len(source) > 0 {
		commands = append(commands, a.pluginHelp(source[0])...)
	}
	return strings.Join(append(lines, commands...), "\n")
}

func (a *App) handleCommand(ctx context.Context, e event.Event, prefix, text string) (event.AppendResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	// 即使暂停、待审批或投递失败，场景日后补投影时也不能再把命令当作点名。
	e.AddresseeID = ""
	e.Salience = 0
	e.Tags = slices.DeleteFunc(slices.Clone(e.Tags), func(tag string) bool { return strings.TrimSpace(tag) == "direct" })
	res, err := a.Stores.Events.Append(ctx, e)
	if err != nil || !res.Inserted || e.ActorID == "" || a.isSelfActor(e.Channel, e.ActorID) || a.Dispatcher == nil || a.Operator != nil && !a.Operator.AllowReply() {
		return res, err
	}
	e = res.Event
	p := action.Proposal{
		IdempotencyKey: prefix + e.ID, Channel: e.Channel, ActorID: a.channelSelfID(e.Channel),
		ThreadID: e.ThreadID, AddresseeID: e.ActorID, ReplyToEventID: e.ID,
		EvidenceEventIDs: []string{e.ID}, Text: text,
	}
	if a.channelModes != nil {
		if err := a.channelModes.admitBeforeSend(ctx, action.Action{Proposal: p}, &e); err != nil {
			return res, nil
		}
	}
	key := e.ThreadID
	if prefix == "ping:" {
		key = prefix + key
	}
	if !a.reserveQQHelp(key) {
		return res, nil
	}
	act, err := a.Dispatcher.Submit(ctx, p)
	// 明确失败可能只体现在动作状态中。待审批和结果未知仍需防刷。
	accepted := act.Said() || err == nil && (act.Status == action.StatusWaitingApproval || act.Status == action.StatusUnknown)
	a.finishQQHelp(key, e.Private(), accepted)
	if act.Said() {
		return res, errors.Join(err, recordActionEvent(ctx, a.Room, a.Config.Identity.SelfName, act))
	}
	return res, err
}
