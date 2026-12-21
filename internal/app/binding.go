package app

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

const issueNotice = "私聊绑定码（仅本次发送可见），十分钟内在另一端私聊输入 /verify 加空格和绑定码。"

func privateBinding(e event.Event) bool {
	if !e.Private() || e.ActorID == "" {
		return false
	}
	switch e.Channel {
	case event.ChannelQQ:
		parts := strings.Split(e.ThreadID, ":")
		return e.Source == "onebot" && len(parts) == 4 && parts[0] == "qq" && parts[2] == "private" && parts[3] == e.ActorID
	case event.ChannelDM:
		_, peer, _, ok := event.DMInboundKey(e)
		return e.Source == "bilibili-dm" && ok && peer == e.ActorID
	}
	return false
}

// 在落库前截流控制指令。普通消息仍由原事件链、影子消费与工具处理。
func (a *App) handleBinding(ctx context.Context, e event.Event) (event.AppendResult, bool, error) {
	var res event.AppendResult
	s, ok := a.Stores.Experiences.(p.ChallengeStore)
	if !ok {
		return res, false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	account := p.Account{Channel: e.Channel, ExternalUserID: e.ActorID}
	private := privateBinding(e)
	if e.Channel == event.ChannelDM && private {
		recv, _, _, _ := event.DMInboundKey(e)
		expected := a.Config.Channels.DM.SelfID
		if expected == "" {
			expected = a.Config.Identity.SelfID
		}
		private = recv == expected
	}
	parts := strings.Fields(e.Text)
	cmd := ""
	if len(parts) > 0 {
		cmd = parts[0]
	}
	control := cmd == "/bind" || cmd == "/verify" || cmd == "/confirm"
	hashes := p.CandidateHashes(e.Text)
	leaked := false
	var err error
	if len(hashes) > 0 && (!private || !control) {
		leaked, err = s.Expose(ctx, hashes)
		if err != nil {
			return res, true, err
		}
	}
	if e.Channel == event.ChannelQQ && e.ActorID != "" {
		if _, err = s.ResolveOrCreate(ctx, account); err != nil {
			return res, true, err
		}
	}
	if !leaked && !control {
		return res, false, nil
	}
	// 仅保留通道来源证明，不把原文、图片或平台附带的重复正文投给模型。
	e.Text = "[绑定指令已隐藏]"
	switch e.Channel {
	case event.ChannelDM:
		proof, _ := event.ParseDMProvenance(e)
		e.Payload = nil
		e = event.AttachDMProvenance(e, proof)
	case event.ChannelComment:
		proof, _ := event.ParseCommentProvenance(e)
		e.Payload, err = json.Marshal(proof)
	default:
		e.Payload = nil
	}
	if err != nil {
		return res, true, err
	}
	e, rec := a.prepareInboundContinuity(ctx, e)
	res, err = a.Stores.Events.Append(ctx, e)
	if err != nil {
		return res, true, err
	}
	if rec != nil {
		rec.EventID = res.Event.ID
		row, _, err := a.Stores.Continuity.UpsertInboundReply(ctx, *rec)
		if err != nil || row.Status != channel.InboundPendingReply {
			return res, true, err
		}
	}
	if !res.Inserted || a.Dispatcher == nil {
		return res, true, nil
	}
	e = res.Event
	if a.Operator != nil && !a.Operator.AllowReply() {
		return res, true, nil
	}
	proposal := action.Proposal{IdempotencyKey: "binding:" + e.ID, Channel: e.Channel, ActorID: a.Config.Identity.SelfID, ThreadID: e.ThreadID, AddresseeID: e.ActorID, ReplyToEventID: e.ID, EvidenceEventIDs: []string{e.ID}, Text: "请在两端私聊操作，检查指令或重新发起绑定。"}
	if key, valid := event.DMReplyIdempotencyKey(e); e.Channel == event.ChannelDM && valid {
		proposal.IdempotencyKey = key
	}
	if key, valid := event.CommentReplyIdempotencyKey(e, proposal.ActorID); e.Channel == event.ChannelComment && valid {
		proposal.IdempotencyKey = key
	}
	if a.channelModes != nil {
		if err := a.channelModes.admitBeforeSend(action.Action{Proposal: proposal}, &e); err != nil {
			return res, true, nil
		}
	}
	if leaked {
		proposal.Text = "绑定码已泄露并作废，请重新在私聊发起绑定。"
	} else if private && len(parts) == 2 {
		switch cmd {
		case "/bind":
			if n, err := strconv.ParseUint(parts[1], 10, 64); err == nil && n != 0 && strconv.FormatUint(n, 10) == parts[1] {
				proposal.Text = issueNotice
				proposal.Metadata, err = json.Marshal(map[string]string{"binding_target": parts[1]})
				if err != nil {
					return res, true, err
				}
			}
		case "/verify", "/confirm":
			r := p.ChallengeRequest{Audience: p.Audience{Account: account, ThreadID: e.ThreadID, IsPrivate: true}, Command: cmd[1:], Hash: p.Digest(parts[1])}
			result, err := s.ApplyChallenge(ctx, r)
			if err != nil {
				return res, true, err
			}
			switch result {
			case p.Pending:
				proposal.Text = "双方均有私密历史，请双方各自在私聊输入 /confirm 加空格和原绑定码。"
			case p.Bound:
				proposal.Text = "两端账号已绑定，允许在私聊读取共享历史。"
			}
		}
	}
	act, err := a.Dispatcher.Submit(ctx, proposal)
	if act.Said() {
		if rec != nil {
			a.markInboundRepliedForWorker(ctx, e.ID, act.ID, a.Now())
		}
		return res, true, errors.Join(err, recordActionEvent(ctx, a.Room, a.Config.Identity.SelfName, act))
	}
	if rec != nil && act.Status == action.StatusUnknown {
		a.markInboundUnknownForWorker(ctx, e.ID, act.ID, "绑定提示投递结果未知", a.Now())
	}
	return res, true, err
}

// 只修改即将交给平台的值副本。审批、恢复、回执和动作事件均持有脱敏提案。
func (g *dmSendGuard) sendBinding(ctx context.Context, sender action.Sender, act action.Action) (action.Receipt, error) {
	if act.Text != issueNotice {
		return sender.Send(ctx, act)
	}
	denied := &action.Error{Code: "binding_invalid", Permanent: true}
	s, ok := g.experiences.(p.ChallengeStore)
	var meta struct {
		Target string `json:"binding_target"`
	}
	if !ok || json.Unmarshal(act.Metadata, &meta) != nil || meta.Target == "" {
		return action.Receipt{}, denied
	}
	e, err := g.events.Get(ctx, act.ReplyToEventID)
	if err != nil {
		return action.Receipt{}, err
	}
	if !privateBinding(e) || e.Text != "[绑定指令已隐藏]" || e.ActorID != act.AddresseeID || e.Channel != act.Channel || e.ThreadID != act.ThreadID {
		return action.Receipt{}, denied
	}
	a := p.Account{Channel: e.Channel, ExternalUserID: e.ActorID}
	b := p.Account{Channel: event.ChannelDM, ExternalUserID: meta.Target}
	if a.Channel == event.ChannelDM {
		b.Channel = event.ChannelQQ
	}
	for _, account := range []p.Account{a, b} {
		if _, err := s.ResolveOrCreate(ctx, account); err != nil {
			return action.Receipt{}, err
		}
	}
	code, err := p.Code()
	if err != nil {
		return action.Receipt{}, err
	}
	result, err := s.ApplyChallenge(ctx, p.ChallengeRequest{Audience: p.Audience{Account: a, IsPrivate: true, ThreadID: e.ThreadID}, Target: b, Command: "bind", Hash: p.Digest(code)})
	if err != nil {
		return action.Receipt{}, err
	}
	if result != p.Issued {
		return action.Receipt{}, denied
	}
	act.Text = code + " " + issueNotice
	return sender.Send(ctx, act)
}
