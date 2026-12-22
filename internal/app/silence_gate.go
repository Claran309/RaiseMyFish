package app

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"

	"RaiseMyFish/internal/adapters/inmem"
	"RaiseMyFish/internal/adapters/postgres"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	coresilence "RaiseMyFish/internal/core/silence"
	gatesilence "RaiseMyFish/internal/runtime/silence"
)

const (
	defaultSilenceQueueCap   = 256
	defaultSilenceRetryBase  = 200 * time.Millisecond
	maxSilenceRetryBackoff   = 5 * time.Second
	silenceEnqueueOpTimeout  = 3 * time.Second
	peerResolvedWindow       = 90 * time.Second
	peerResolvedMaxFollowups = 4
)

type silenceAuditReader interface {
	Records() []coresilence.Decision
}

type silenceEnqueueItem struct {
	owner string
	ev    event.Event
}

type silenceGateDeps struct {
	source  gatesilence.Source
	store   coresilence.Store
	audit   coresilence.Audit
	closeFn func() error
	enqueue func(context.Context, string, event.Event) error
	reader  silenceAuditReader
}

func (a *App) buildSilenceGateDeps(ctx context.Context) silenceGateDeps {
	if events, ok := a.Stores.Events.(*postgres.EventStore); ok {
		shadow := events.Shadow()
		pgAudit := shadow.NewGateAuditWithContext(ctx)
		return silenceGateDeps{
			source:  shadow,
			store:   shadow,
			audit:   pgAudit,
			closeFn: pgAudit.Close,
			enqueue: shadow.Enqueue,
		}
	}
	if shared, ok := a.Stores.Experiences.(*inmem.ShadowStore); ok {
		memAudit := newInmemSilenceAudit()
		return silenceGateDeps{
			source:  shared,
			store:   inmem.NewCooldowns(),
			audit:   memAudit,
			closeFn: memAudit.Close,
			enqueue: shared.Enqueue,
			reader:  memAudit,
		}
	}
	q := newInmemSilenceQueue(a.Now)
	memAudit := newInmemSilenceAudit()
	return silenceGateDeps{
		source:  q,
		store:   inmem.NewCooldowns(),
		audit:   memAudit,
		closeFn: memAudit.Close,
		enqueue: q.Enqueue,
		reader:  memAudit,
	}
}

// startSilenceGate 按配置启动 V4 主动沉默门控后台循环。
// 1. 影子入队通过有界非阻塞 channel 交由单一后台 goroutine 带超时异步消费，绝不阻塞 App.Ingest V2 热路径；
// 2. gate.Run 遇可恢复错误时按指数退避重启，仅在 ctx.Done() 时优雅退出并关闭审计器刷盘。
func (a *App) startSilenceGate(ctx context.Context) error {
	if !a.Config.SilenceGate.Enabled {
		return nil
	}
	strong := a.StrongReasoner
	if strong == nil {
		strong = a.Reasoner
	}
	if a.Reasoner == nil || strong == nil {
		return errors.New("沉默门控缺少推理模型")
	}

	active := !a.Config.SilenceGate.ShadowMode
	var submit func(context.Context, event.Delivery, gatesilence.Result) error
	if active {
		submit = a.SilenceSubmit
		if submit == nil {
			return errors.New("主动沉默门控缺少提案入口")
		}
	}

	deps := a.buildSilenceGateDeps(ctx)
	enqueueFn := deps.enqueue
	if a.silenceEnqueueOverride != nil {
		enqueueFn = a.silenceEnqueueOverride
	}
	gate, err := gatesilence.New(gatesilence.Options{
		Fast:   a.Reasoner,
		Strong: strong,
		Store:  deps.store,
		Audit:  deps.audit,
		Read:   a.readSilenceSnapshot,
		Active: active,
	})
	if err != nil {
		_ = deps.closeFn()
		return err
	}

	queueCap := a.silenceQueueCap
	if queueCap <= 0 {
		queueCap = defaultSilenceQueueCap
	}
	enqueueCh := make(chan silenceEnqueueItem, queueCap)

	a.silenceMu.Lock()
	a.silenceEnqueueCh = enqueueCh
	a.silenceAudit = deps.reader
	a.silenceMu.Unlock()

	// 单一受控异步入队消费者：带单次超时，ctx 取消即优雅退出，严禁逐事件起无界 goroutine。
	a.background.Add(1)
	go func() {
		defer a.background.Done()
		defer func() {
			a.silenceMu.Lock()
			if a.silenceEnqueueCh == enqueueCh {
				a.silenceEnqueueCh = nil
			}
			a.silenceMu.Unlock()
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case item := <-enqueueCh:
				enqCtx, cancel := context.WithTimeout(ctx, silenceEnqueueOpTimeout)
				err := enqueueFn(enqCtx, item.owner, item.ev)
				cancel()
				if err != nil && ctx.Err() == nil && a.Metrics != nil {
					a.Metrics.IncFailed()
				}
			}
		}
	}()

	// 门控主循环：遇可恢复错误按指数退避重启，绝不永久停摆；仅在 ctx.Done() 时关闭审计器刷盘。
	retryBase := a.silenceRetryBase
	if retryBase <= 0 {
		retryBase = defaultSilenceRetryBase
	}
	a.background.Add(1)
	go func() {
		defer a.background.Done()
		defer func() {
			_ = deps.closeFn()
		}()
		backoff := retryBase
		for ctx.Err() == nil {
			started := time.Now()
			err := gate.Run(ctx, deps.source, submit)
			if err == nil || ctx.Err() != nil {
				return
			}
			if a.Metrics != nil {
				a.Metrics.IncFailed()
			}
			if time.Since(started) >= maxSilenceRetryBackoff {
				backoff = retryBase
			}
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(maxSilenceRetryBackoff, backoff*2)
		}
	}()
	return nil
}

// SilenceAuditRecords 返回内存模式下已记录的门控审计副本（用于离线测试与诊断）。
func (a *App) SilenceAuditRecords() []coresilence.Decision {
	a.silenceMu.RLock()
	r := a.silenceAudit
	a.silenceMu.RUnlock()
	if r == nil {
		return nil
	}
	return r.Records()
}

// enqueueSilenceShadow 在 V2 主链路落库后以非阻塞旁路投递到有界入队通道。
// 队列满时立即丢弃并记失败指标，绝不阻塞 App.Ingest 或改变既有 V2 发送行为。
func (a *App) enqueueSilenceShadow(res event.AppendResult) {
	if !res.Inserted {
		return
	}
	a.silenceMu.RLock()
	ch := a.silenceEnqueueCh
	a.silenceMu.RUnlock()
	if ch == nil {
		return
	}
	owner := strings.TrimSpace(res.Event.ActorID)
	if owner == "" {
		owner = strings.TrimSpace(a.Config.Identity.SelfID)
	}
	if owner == "" {
		owner = "system"
	}
	select {
	case ch <- silenceEnqueueItem{owner: owner, ev: res.Event}:
	default:
		if a.Metrics != nil {
			a.Metrics.IncDropped(1)
		}
	}
}

func (a *App) readSilenceSnapshot(ctx context.Context, d event.Delivery) (gatesilence.Snapshot, error) {
	e := d.Event
	snap := gatesilence.Snapshot{
		System: strings.TrimSpace(strings.Join([]string{
			strings.TrimSpace(a.Persona.Constitution),
			strings.TrimSpace(a.Persona.Soul),
			strings.TrimSpace(a.Persona.Rules),
		}, "\n")),
		Seq:     max(int64(1), e.Seq),
		PeerSeq: max(int64(1), e.Seq),
		Direct:  isDirectSilenceEvent(e, a.Config.Identity.SelfID, a.Config.Identity.SelfName),
	}
	if strings.TrimSpace(e.ThreadID) == "" {
		return snap, nil
	}
	var sc scene.Scene
	if a.Stores.Scenes != nil {
		loaded, err := a.Stores.Scenes.Load(ctx, e.ThreadID)
		if err != nil {
			if !errors.Is(err, scene.ErrNotFound) {
				return gatesilence.Snapshot{}, err
			}
		} else {
			sc = loaded
		}
	}
	if sc.LastSeq > 0 {
		snap.Seq = sc.LastSeq
	}
	var lines []string
	for _, rec := range sc.Recent {
		if rec.ActorID != a.Config.Identity.SelfID && rec.Seq > snap.PeerSeq {
			snap.PeerSeq = rec.Seq
		}
		if text := strings.TrimSpace(rec.Text); text != "" {
			lines = append(lines, text)
		}
	}
	if len(lines) > 6 {
		lines = lines[len(lines)-6:]
	}
	snap.Context = strings.Join(lines, "\n")
	for i := len(sc.RecentActions) - 1; i >= 0 && len(snap.RecentSelf) < 5; i-- {
		act := sc.RecentActions[i]
		if act.Verified && strings.TrimSpace(act.Text) != "" {
			snap.RecentSelf = append(snap.RecentSelf, act.Text)
		}
	}
	if !e.Private() && !snap.Direct {
		followups := a.loadSilenceFollowups(ctx, e, sc)
		snap.PeerResolved = isPeerResolvedByFollowups(e, a.Config.Identity.SelfID, followups)
	}
	return snap, nil
}

func (a *App) loadSilenceFollowups(ctx context.Context, trigger event.Event, sc scene.Scene) []event.Event {
	if a.Stores.Events != nil {
		q := event.Query{ThreadIDs: []string{trigger.ThreadID}, Limit: 24}
		if trigger.Seq > 0 {
			q.AfterSeq = trigger.Seq
		}
		if listed, err := a.Stores.Events.List(ctx, q); err == nil && len(listed) > 0 {
			return listed
		}
	}
	out := make([]event.Event, 0, len(sc.Recent))
	for _, rec := range sc.Recent {
		out = append(out, event.Event{
			ID:          rec.ID,
			Seq:         rec.Seq,
			Channel:     rec.Channel,
			ThreadID:    rec.ThreadID,
			ActorID:     rec.ActorID,
			ActorName:   rec.ActorName,
			AddresseeID: rec.AddresseeID,
			Kind:        rec.Kind,
			Text:        rec.Text,
			Scope:       rec.Scope,
			OccurredAt:  rec.At,
		})
	}
	return out
}

// isPeerResolvedByFollowups 基于触发事件与同线程后续其他成员的明确回复关系或紧随实质性回答判断他人是否已答，
// 自动排除刷屏、纯感叹、无关插话及提问者/自身的后续发言。
func isPeerResolvedByFollowups(trigger event.Event, selfID string, followups []event.Event) bool {
	if trigger.Private() || len(followups) == 0 {
		return false
	}
	triggerText := strings.TrimSpace(trigger.Text)
	if triggerText == "" {
		return false
	}
	isQuestion := strings.ContainsAny(triggerText, "?？吗呢么")
	triggerGrams := silenceBigrams(triggerText)

	seenAfter := 0
	for _, ev := range followups {
		if ev.ID != "" && ev.ID == trigger.ID {
			continue
		}
		if trigger.Seq > 0 && ev.Seq > 0 && ev.Seq <= trigger.Seq {
			continue
		}
		if trigger.Seq == 0 && !trigger.OccurredAt.IsZero() && !ev.OccurredAt.IsZero() && ev.OccurredAt.Before(trigger.OccurredAt) {
			continue
		}
		if ev.Kind != "" && ev.Kind != event.KindMessage {
			continue
		}
		if ev.ActorID == "" || ev.ActorID == selfID || ev.ActorID == trigger.ActorID {
			continue
		}
		// 明确回复了另一条消息的发言，绝不当作回答当前 trigger。
		if ev.ReplyTo != "" && ev.ReplyTo != trigger.ID {
			continue
		}
		seenAfter++
		if !isSubstantivePeerAnswer(ev.Text) {
			continue
		}
		// 1. 明确回复关系：ReplyTo 命中或定向回复原提问者
		if trigger.ID != "" && ev.ReplyTo != "" && ev.ReplyTo == trigger.ID {
			return true
		}
		if trigger.ActorID != "" && ev.AddresseeID == trigger.ActorID {
			return true
		}
		if trigger.ActorName != "" && strings.Contains(ev.Text, trigger.ActorName) {
			return true
		}
		// 2. 紧随提问后的同主题实质性回答（有界步数与时间窗内，至少命中 2 个非停用共享二元词以排除无关插话）
		if isQuestion && seenAfter <= peerResolvedMaxFollowups {
			if !trigger.OccurredAt.IsZero() && !ev.OccurredAt.IsZero() && ev.OccurredAt.Sub(trigger.OccurredAt) > peerResolvedWindow {
				continue
			}
			if sharedBigramCount(triggerGrams, silenceBigrams(ev.Text)) >= 2 {
				return true
			}
		}
	}
	return false
}

// isSubstantivePeerAnswer 过滤刷屏梗、纯感叹附和、单字符重复与纯反问句，仅保留实质性回答。
func isSubstantivePeerAnswer(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" || coresilence.Empty(trimmed) {
		return false
	}
	if strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "？") {
		return false
	}
	cleanRunes := silenceCleanRunes(trimmed)
	if len(cleanRunes) < 3 {
		return false
	}
	// 过滤纯数字/纯同字刷屏（如 666666、233333、哈哈哈哈）
	allDigits := true
	unique := make(map[rune]struct{}, len(cleanRunes))
	for _, r := range cleanRunes {
		if !unicode.IsDigit(r) {
			allDigits = false
		}
		unique[r] = struct{}{}
	}
	if allDigits || len(unique) <= 1 {
		return false
	}
	switch string(cleanRunes) {
	case "好家伙", "牛蛙", "绝了", "笑死", "离谱", "加油", "收到", "明白", "知道啦", "确实啊":
		return false
	}
	return true
}

func silenceCleanRunes(s string) []rune {
	out := make([]rune, 0, len(s))
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			out = append(out, unicode.ToLower(r))
		}
	}
	return out
}

func silenceBigrams(s string) map[[2]rune]struct{} {
	rs := silenceCleanRunes(s)
	if len(rs) < 2 {
		return nil
	}
	stop := map[[2]rune]struct{}{
		{'今', '晚'}: {}, {'今', '天'}: {}, {'明', '天'}: {}, {'昨', '天'}: {},
		{'刚', '才'}: {}, {'现', '在'}: {}, {'时', '候'}: {}, {'一', '下'}: {},
		{'大', '家'}: {}, {'估', '计'}: {}, {'可', '能'}: {}, {'应', '该'}: {},
		{'真', '的'}: {}, {'感', '觉'}: {}, {'已', '经'}: {}, {'不', '是'}: {},
		{'没', '有'}: {}, {'什', '么'}: {}, {'怎', '么'}: {}, {'是', '不'}: {},
		{'有', '没'}: {}, {'可', '以'}: {}, {'知', '道'}: {}, {'这', '个'}: {},
		{'那', '个'}: {}, {'我', '们'}: {}, {'你', '们'}: {}, {'他', '们'}: {},
	}
	out := make(map[[2]rune]struct{}, len(rs)-1)
	for i := 1; i < len(rs); i++ {
		bg := [2]rune{rs[i-1], rs[i]}
		if _, skip := stop[bg]; skip {
			continue
		}
		out[bg] = struct{}{}
	}
	return out
}

func sharedBigramCount(a, b map[[2]rune]struct{}) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	hits := 0
	for bg := range a {
		if _, ok := b[bg]; ok {
			hits++
		}
	}
	return hits
}

func isDirectSilenceEvent(e event.Event, selfID, selfName string) bool {
	if selfID != "" && e.AddresseeID == selfID {
		return true
	}
	if selfName != "" && strings.Contains(e.Text, selfName) {
		return true
	}
	return false
}
