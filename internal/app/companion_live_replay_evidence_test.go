package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"RaiseMyFish/internal/core/action"
	"RaiseMyFish/internal/core/attention"
	corecontext "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/perception"
)

// replayModalityWatch 复用现有假感知源，经真实单模态采集分支记录两路调用。
type replayModalityWatch struct {
	source   fakeWatch
	attempts []string
}

func (w *replayModalityWatch) Observe(ctx context.Context, stream string) (perception.Observation, error) {
	return w.source.Observe(ctx, stream)
}

func (w *replayModalityWatch) ObserveModality(ctx context.Context, stream string, modality perception.Modality) (perception.Observation, error) {
	observation, err := w.source.ObserveModality(ctx, stream, modality)
	result := "成功"
	if err != nil {
		result = err.Error()
	}
	w.attempts = append(w.attempts, fmt.Sprintf("%s=%s", modality, result))
	return observation, err
}

func (r *companionReplay) observe(ms int64, videoID, videoText, audioID, audioText string) {
	r.t.Helper()
	r.at(ms)
	now := r.clock.Now()
	inputs := []perception.Observation{{
		ID: videoID, Summary: videoText, Modality: perception.ModalityVideo, Source: "replay-vision",
		Start: now.Add(-time.Second), End: now, Confidence: 0.9, Salience: 0.95,
	}}
	wantStatus := "unavailable"
	wantAudio := "audio=该模态没有观察"
	if audioID != "" {
		inputs = append(inputs, perception.Observation{
			ID: audioID, Summary: audioText, Modality: perception.ModalityAudio, Source: "replay-asr",
			Start: now.Add(-time.Second), End: now.Add(-time.Millisecond), Confidence: 0.9, Salience: 0.3,
		})
		wantStatus, wantAudio = "available", "audio=成功"
	}
	before := r.scene()
	r.watch.source.observations = inputs
	r.watch.attempts = nil
	if err := r.app.observeWatchOnce(r.ctx); err != nil {
		r.t.Fatal(err)
	}
	status := r.app.WatchStatus()
	if status.VisionState != "available" || status.AudioState != wantStatus ||
		status.LastVisionAt == nil || !status.LastVisionAt.Equal(now) ||
		!slices.Equal(r.watch.attempts, []string{"video=成功", wantAudio}) || status.LastThreadID != replayRoom ||
		len(status.LastObservationIDs) != len(inputs) {
		r.t.Fatalf("感知状态与实际模态调用不符：%+v，%v", status, r.watch.attempts)
	}
	stored, err := r.app.Stores.Perception.RecentObservations(r.ctx, replayRoom, now.Add(-4*time.Millisecond), 10)
	if err != nil || len(stored) != len(inputs) {
		r.t.Fatalf("本轮感知记录不符：%+v，%v", stored, err)
	}
	for _, want := range inputs {
		if !slices.ContainsFunc(stored, func(o perception.Observation) bool {
			return o.ID == want.ID && o.Summary == want.Summary && o.Modality == want.Modality &&
				o.StreamID == "24680" && o.ThreadID == replayRoom && o.End.Equal(want.End)
		}) {
			r.t.Fatalf("感知证据未落库：%+v", want)
		}
		r.note("感知 %s %s end=+%dms salience=%.2f %q", want.ID, want.Modality, r.ms(want.End), want.Salience, want.Summary)
	}
	after := r.scene()
	if before.LastSeq != after.LastSeq || before.Version != after.Version {
		r.t.Fatal("单轮感知写入改变了注意力所用的场景版本")
	}
	r.note("感知采集 %v vision=%s audio=%s 场景仍为 version=%d seq=%d",
		r.watch.attempts, status.VisionState, status.AudioState, after.Version, after.LastSeq)
}

func (r *companionReplay) reply(e event.Event, status attention.Status, wantCalls, wantTriggers int) corecontext.Snapshot {
	r.t.Helper()
	op := r.opportunity(e, status)
	snap, err := r.latestSnapshot(op.ID)
	if err != nil || snap.Manifest.Opportunity != op.ID || len(snap.Triggers) != wantTriggers ||
		slices.ContainsFunc(snap.Triggers, func(trigger corecontext.Trigger) bool {
			return trigger.EventID != e.ID || trigger.ActorID != e.ActorID || trigger.Text != e.Text ||
				!trigger.OccurredAt.Equal(e.OccurredAt)
		}) || !hasReplayItem(snap, "trigger_event", e.ID) {
		r.t.Fatalf("快照触发证据不符，弹幕=%s，triggers=%+v，%v", e.ID, snap.Triggers, err)
	}
	triggerText := replaySection(snap.Rendered, "本轮触发")
	if !strings.Contains(triggerText, fmt.Sprintf("本轮要回复：uid=%q", e.ActorID)) || !strings.Contains(triggerText, fmt.Sprintf("昵称=%q", e.ActorName)) || !strings.Contains(triggerText, e.Text) {
		r.t.Fatalf("快照没有显式绑定目标和触发文本：%s", triggerText)
	}
	if r.modelCount(op.ID) != wantCalls {
		r.t.Fatalf("机会 %s 的模型调用数为 %d，期望 %d", e.ID, r.modelCount(op.ID), wantCalls)
	}
	call := r.modelInput(snap)
	for _, turn := range snap.RecentTurns {
		if !hasReplayItem(snap, "event", turn.EventID) ||
			!strings.Contains(replaySection(call.req.User, "最近原文"), turn.Text) {
			r.t.Fatalf("模型的原文证据与快照不符：%s", turn.Text)
		}
	}
	var observations []string
	for _, o := range snap.Perception {
		if !hasReplayItem(snap, "observation", o.ID) ||
			!strings.Contains(replaySection(call.req.User, "最近感知"), o.Summary) {
			r.t.Fatalf("模型的感知证据与快照不符：%s", o.ID)
		}
		observations = append(observations, o.ID)
	}
	digest := sha256.Sum256([]byte(call.req.System + "\x00" + call.req.User))
	r.note("模型 %s at=+%dms purpose=%s scene=%d seq=%d request_sha256=%x\n  触发=%q\n  原文=%q\n  感知=%v %q",
		e.ID, r.ms(call.at), call.req.Purpose, snap.SceneVersion, snap.EventSeq, digest,
		replaySection(call.req.User, "本轮触发"), replaySection(call.req.User, "最近原文"),
		observations, replaySection(call.req.User, "最近感知"))

	act, err := r.app.Stores.Actions.GetByKey(r.ctx, "reply:"+replayRoom+":"+e.ID)
	if status == attention.StatusRetryWait || status == attention.StatusDead {
		if !errors.Is(err, action.ErrNotFound) {
			r.t.Fatalf("模型临时失败应无动作：%+v，%v", act, err)
		}
		r.note("动作 %s 无，发送器尝试数未增加", e.ID)
		return snap
	}
	if err != nil || !act.Said() || act.OpportunityID != op.ID || act.AddresseeID != e.ActorID ||
		act.ReplyToEventID != e.ID || act.ContextSnapshotID != snap.ID ||
		!slices.Equal(act.EvidenceEventIDs, []string{e.ID}) {
		r.t.Fatalf("动作与机会、目标或上下文绑定不符：%+v，%v", act, err)
	}
	attempts := r.backend.Actions.Attempts(act.ID)
	receipt, ok := r.backend.Actions.Receipt(act.ID)
	if len(attempts) != 1 || attempts[0].Status != "sent" || attempts[0].FinishedAt == nil ||
		!attempts[0].StartedAt.Equal(r.clock.Now()) || !attempts[0].FinishedAt.Equal(r.clock.Now()) ||
		!ok || !receipt.Verified || receipt.ActionID != act.ID || receipt.Evidence != "dryrun" {
		r.t.Fatalf("投递尝试或 verified receipt 不符：%+v，%+v", attempts, receipt)
	}
	r.scene()
	sent, err := r.app.Stores.Events.List(r.ctx, event.Query{ThreadIDs: []string{replayRoom}, Kinds: []event.Kind{event.KindActionSent}})
	if err != nil {
		r.t.Fatal(err)
	}
	var recorded []event.Event
	for _, row := range sent {
		if row.ReplyTo == e.ID {
			recorded = append(recorded, row)
		}
	}
	if len(recorded) != 1 {
		r.t.Fatalf("确认发送应记账一次，实际为 %d 次", len(recorded))
	}
	row := recorded[0]
	var payload struct {
		ActionID string `json:"action_id"`
	}
	if err := json.Unmarshal(row.Payload, &payload); err != nil || payload.ActionID != act.ID ||
		row.AddresseeID != act.AddresseeID || row.Text != act.Text || row.Scope != event.ScopeRoom ||
		!row.OccurredAt.Equal(receipt.ReceivedAt) || !row.OccurredAt.Equal(r.clock.Now()) {
		r.t.Fatalf("确认事件与回执或发送结果不符：%+v，%v", row, err)
	}
	r.note("动作 %s target=%s status=%s attempt=+%dms..+%dms verified=%t 记账=+%dms seq=%d text=%q",
		e.ID, act.AddresseeID, act.Status, r.ms(attempts[0].StartedAt), r.ms(*attempts[0].FinishedAt),
		receipt.Verified, r.ms(row.OccurredAt), row.Seq, act.Text)
	return snap
}

func (r *companionReplay) latestSnapshot(opID string) (corecontext.Snapshot, error) {
	snapshots, err := r.app.Stores.Contexts.ListSnapshots(r.ctx, replayRoom, 100)
	if err != nil {
		return corecontext.Snapshot{}, err
	}
	for _, snap := range snapshots {
		if snap.Manifest.Opportunity == opID {
			return snap, nil
		}
	}
	return corecontext.Snapshot{}, corecontext.ErrNotFound
}

func (r *companionReplay) modelInput(snap corecontext.Snapshot) replayModelCall {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, call := range r.calls {
		if call.req.TraceID == snap.Manifest.Opportunity && call.req.ContextID == snap.ID && call.at.Equal(snap.CreatedAt) {
			if !strings.Contains(call.req.User, snap.Rendered) || call.req.System != r.app.Persona.SystemPrompt() {
				r.t.Fatalf("假模型实际收到的请求与快照不一致：%s", snap.ID)
			}
			return call
		}
	}
	r.t.Fatalf("找不到快照 %s 对应的模型请求", snap.ID)
	return replayModelCall{}
}

func (r *companionReplay) checkModelEvidence(snap corecontext.Snapshot, present, absent string) {
	r.t.Helper()
	prompt := r.modelInput(snap).req.User
	if !strings.Contains(prompt, present) || (absent != "" && strings.Contains(prompt, absent)) {
		r.t.Fatalf("模型请求证据不符，应含 %q，应排除 %q", present, absent)
	}
}

func (r *companionReplay) noExtraWork(wantOpportunities, wantSnapshots, wantCalls, wantSent int) {
	r.t.Helper()
	opportunities, err := r.app.Stores.Attention.ListOpportunities(r.ctx, "", 100)
	if err != nil {
		r.t.Fatal(err)
	}
	snapshots, err := r.app.Stores.Contexts.ListSnapshots(r.ctx, replayRoom, 100)
	if err != nil {
		r.t.Fatal(err)
	}
	actions, err := r.backend.Actions.ListActions(r.ctx, "", 100)
	if err != nil {
		r.t.Fatal(err)
	}
	r.mu.Lock()
	calls := len(r.calls)
	r.mu.Unlock()
	stats := r.sender.Stats()
	if len(opportunities) != wantOpportunities || len(snapshots) != wantSnapshots || calls != wantCalls ||
		len(actions) != wantSent || stats.Sent != wantSent || stats.Attempts != int64(wantSent) || stats.Duplicates != 0 {
		r.t.Fatalf("回放累计数不符：机会/快照/模型/动作=%d/%d/%d/%d，发送=%+v",
			len(opportunities), len(snapshots), calls, len(actions), stats)
	}
	r.note("累计 机会=%d 快照=%d 模型=%d 动作=%d dry-run=%+v", len(opportunities), len(snapshots), calls, len(actions), stats)
}

func hasReplayItem(snap corecontext.Snapshot, kind, id string) bool {
	return slices.ContainsFunc(snap.Manifest.Items, func(item corecontext.ItemRef) bool {
		return item.Kind == kind && item.ID == id
	})
}

func (r *companionReplay) roomReply(first, second event.Event) {
	r.t.Helper()
	ops, err := r.app.Stores.Attention.ListOpportunities(r.ctx, attention.StatusCompleted, 20)
	if err != nil {
		r.t.Fatal(err)
	}
	var op attention.Opportunity
	for _, candidate := range ops {
		if candidate.Kind == attention.KindLiveRoom {
			op = candidate
			break
		}
	}
	if op.ID == "" || op.ObservationID != "vision-crown" || op.AddresseeID != "" || op.AddresseeName != "" ||
		op.Mode != action.ModeFast || op.Topic != "歪王冠" || !strings.Contains(op.Reason, op.Topic) ||
		!slices.Equal(op.EventIDs, []string{first.ID, second.ID}) || r.modelCount(op.ID) != 1 {
		r.t.Fatalf("房间机会来源或目标不符：%+v", op)
	}
	snap, err := r.latestSnapshot(op.ID)
	if err != nil || !hasReplayItem(snap, "observation", op.ObservationID) ||
		!hasReplayItem(snap, "trigger_event", first.ID) || !hasReplayItem(snap, "trigger_event", second.ID) {
		r.t.Fatalf("房间快照缺少可回查证据：%+v，%v", snap.Manifest.Items, err)
	}
	call := r.modelInput(snap)
	trigger := replaySection(call.req.User, "本轮触发")
	visual := replaySection(call.req.User, "最近感知")
	if call.req.Purpose != "reply" || !strings.Contains(trigger, first.Text) || !strings.Contains(trigger, second.Text) ||
		strings.Contains(trigger, "本轮要回复") || !strings.Contains(visual, "空纸箱扣成一顶歪王冠") ||
		!strings.Contains(call.req.User, "给房间里的人接一句") {
		r.t.Fatal("模型请求没有使用房间触发与视觉证据")
	}
	act, err := r.app.Stores.Actions.GetByKey(r.ctx, "reply:"+op.ID)
	if err != nil || !act.Said() || act.AddresseeID != "" || act.ReplyToEventID != "" ||
		!slices.Equal(act.EvidenceEventIDs, op.EventIDs) || act.ContextSnapshotID != snap.ID {
		r.t.Fatalf("房间动作不应绑定某位观众或回复消息：%+v，%v", act, err)
	}
	var metadata action.LiveRoomReplyMetadata
	if err := json.Unmarshal(act.Metadata, &metadata); err != nil || !metadata.OpportunityCreatedAt.Equal(op.CreatedAt) {
		r.t.Fatalf("房间动作应保留原接话机会的时间：%s，%v", act.Metadata, err)
	}
	attempts := r.backend.Actions.Attempts(act.ID)
	receipt, found := r.backend.Actions.Receipt(act.ID)
	if len(attempts) != 1 || attempts[0].Status != "sent" || !found || !receipt.Verified {
		r.t.Fatalf("房间动作缺少一次已验证投递：%+v，%+v", attempts, receipt)
	}
	r.scene()
	sent, err := r.app.Stores.Events.List(r.ctx, event.Query{ThreadIDs: []string{replayRoom}, Kinds: []event.Kind{event.KindActionSent}})
	if err != nil || !slices.ContainsFunc(sent, func(row event.Event) bool {
		return row.Text == act.Text && row.AddresseeID == "" && row.ReplyTo == "" && row.OccurredAt.Equal(attempts[0].StartedAt)
	}) {
		r.t.Fatalf("房间发言未按确认结果记账：%v", err)
	}
	digest := sha256.Sum256([]byte(call.req.System + "\x00" + call.req.User))
	r.note("房间机会 target=room evidence=%s/%v reason=%q model=+%dms hash=%x trigger=%q visual=%q status=%s sent=+%dms text=%q",
		op.ObservationID, op.EventIDs, op.Reason, r.ms(call.at), digest, trigger, visual, act.Status, r.ms(attempts[0].StartedAt), act.Text)
}

func (r *companionReplay) expired(op attention.Opportunity) {
	r.t.Helper()
	key := "reply:" + replayRoom + ":" + strings.Join(op.EventIDs, ",")
	if op.Kind == attention.KindLiveRoom {
		key = "reply:" + op.ID
	}
	_, actionErr := r.app.Stores.Actions.GetByKey(r.ctx, key)
	_, snapshotErr := r.latestSnapshot(op.ID)
	if op.Status != attention.StatusExpired || op.LastError != attention.ExpiredBeforeContext || !r.clock.Now().After(op.Deadline) ||
		r.modelCount(op.ID) != 0 || !errors.Is(actionErr, action.ErrNotFound) || !errors.Is(snapshotErr, corecontext.ErrNotFound) {
		r.t.Fatalf("过期机会应在上下文、调用和动作之前收口：%+v，快照=%v，动作=%v", op, snapshotErr, actionErr)
	}
	r.note("过期 kind=%s evidence=%v reason=%s deadline=+%dms 快照=0 模型=0 动作=0 投递=0",
		op.Kind, op.EventIDs, op.LastError, r.ms(op.Deadline))
}
