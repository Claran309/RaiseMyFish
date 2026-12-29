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

func isQQHelp(text, selfID string) bool {
	text = strings.TrimSpace(text)
	text = strings.TrimPrefix(text, "【@我】")
	if selfID != "" {
		text = strings.TrimPrefix(text, "[CQ:at,qq="+selfID+"]")
	}
	return strings.EqualFold(strings.TrimSpace(text), "/help")
}

func (a *App) qqHelpText() string {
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
	commands := []string{"/help 查看帮助"}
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
	return strings.Join(append(lines, commands...), "\n")
}

func (a *App) handleQQHelp(ctx context.Context, e event.Event) (event.AppendResult, error) {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	// 即使暂停、待审批或投递失败，场景日后补投影时也不能再把命令当作点名。
	e.AddresseeID = ""
	res, err := a.Stores.Events.Append(ctx, e)
	if err != nil || !res.Inserted || e.ActorID == "" || a.isSelfActor(e.Channel, e.ActorID) || a.Dispatcher == nil || a.Operator != nil && !a.Operator.AllowReply() {
		return res, err
	}
	e = res.Event
	p := action.Proposal{
		IdempotencyKey: "qqhelp:" + e.ID, Channel: e.Channel, ActorID: a.channelSelfID(e.Channel),
		ThreadID: e.ThreadID, AddresseeID: e.ActorID, ReplyToEventID: e.ID,
		EvidenceEventIDs: []string{e.ID}, Text: a.qqHelpText(),
	}
	if a.channelModes != nil {
		if err := a.channelModes.admitBeforeSend(ctx, action.Action{Proposal: p}, &e); err != nil {
			return res, nil
		}
	}
	act, err := a.Dispatcher.Submit(ctx, p)
	if act.Said() {
		return res, errors.Join(err, recordActionEvent(ctx, a.Room, a.Config.Identity.SelfName, act))
	}
	return res, err
}
