package selfperception

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"RaiseMyFish/internal/core/account"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/self"
)

type accountBreaker struct {
	Level   int
	RetryAt time.Time
	Probe   account.Part
}

func (p *SelfPoller) save(ctx context.Context, key string, state any, at time.Time) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = p.svc.accountStore.UpsertSnapshot(ctx, self.StateSnapshot{
		SnapshotKey: key, Domain: event.Account, Scope: event.ScopeSystem, OwnerPersonID: person.OwnerID,
		Channel: event.ChannelSystem, StateJSON: raw, ObservedAt: at, UpdatedAt: p.svc.opts.Now().UTC(),
	})
	return err
}

func (p *SelfPoller) restoreBreaker(ctx context.Context) error {
	snap, err := p.svc.accountStore.GetSnapshot(ctx, p.key+"breaker")
	if errors.Is(err, self.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	b := accountBreaker{Level: -1, Probe: -1}
	if json.Unmarshal(snap.StateJSON, &b) != nil || b.Level < 0 || b.Level > 4 || b.Probe < account.Nav || b.Probe > account.LiveRoom ||
		(b.Level > 0) == b.RetryAt.IsZero() || snap.Scope != event.ScopeSystem || snap.Domain != event.Account {
		return errors.New("账号熔断快照无效")
	}
	p.level, p.retryAt, p.probe = b.Level, b.RetryAt, b.Probe
	if p.probe == account.LiveRoom && p.room == "" {
		p.probe = account.Nav
	}
	return nil
}

// 请求前预留下一档冷却，覆盖进程在收到风控响应、写回截止时间之间退出的窗口。
func (p *SelfPoller) reserve(ctx context.Context, part account.Part) error {
	op, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	now := p.svc.opts.Now().UTC()
	level := min(p.level+1, 4)
	return p.save(op, p.key+"breaker", accountBreaker{level, now.Add(4*time.Second + accountReadTimeout + riskDelay(level)), part}, now)
}

func (p *SelfPoller) syncBreaker(ctx context.Context) error {
	op, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	var b accountBreaker
	if p.level > 0 {
		b = accountBreaker{p.level, p.retryAt, p.probe}
	}
	err := p.save(op, p.key+"breaker", b, p.svc.opts.Now().UTC())
	p.dirty = err != nil
	return err
}

// 仅保存投影所需的封闭字段与已经脱敏的原始负载，不序列化完整平台响应。
type accountPending struct {
	Kind     event.Kind
	At       time.Time
	Severity int
	Delta    int64
	Key      string
	Fields   []string `json:",omitempty"`
	Payload  json.RawMessage
}

func (p *SelfPoller) flushPending(ctx context.Context, key string, st *accountState) error {
	pending := st.Pending
	if pending == nil {
		return nil
	}
	switch pending.Kind {
	case event.KindAccountProfileChanged, event.KindAccountFollowerDeltaSummary, event.KindAccountLiveStarted, event.KindAccountLiveEnded:
	default:
		return errors.New("账号快照待发类型无效")
	}
	if pending.Key == "" || pending.At.IsZero() {
		return errors.New("账号快照待发标识或时间缺失")
	}
	e := accountEvent(pending.Kind, pending.Severity, pending.At)
	e.DedupeKey, e.Tags, e.RawPayload, e.Delta = pending.Key, pending.Fields, pending.Payload, pending.Delta
	if _, _, err := p.svc.accountPublisher.Publish(ctx, e); err != nil {
		return err
	}
	st.Pending = nil
	return p.save(ctx, key, st, pending.At)
}

// 单写者启动及上次写入结果不确定时优先补发，包括已切换房间的历史待发。
func (p *SelfPoller) recoverPending(ctx context.Context) error {
	if p.recovered {
		return nil
	}
	after := ""
	for {
		rows, err := p.svc.accountStore.ListSnapshotsByPrefix(ctx, event.Account, p.key, after, 64)
		if err != nil {
			return err
		}
		for _, row := range rows {
			after = row.SnapshotKey
			if row.Scope != event.ScopeSystem || after == p.key+"breaker" {
				continue
			}
			var st accountState
			if err = json.Unmarshal(row.StateJSON, &st); err != nil {
				return fmt.Errorf("读取账号待发快照: %w", err)
			}
			if err = p.flushPending(ctx, after, &st); err != nil {
				return err
			}
		}
		if len(rows) < 64 {
			p.recovered = true
			return nil
		}
	}
}
