// Package selfperception 实现 V4-M3.5 自身与时间感知生产者、SelfExperienceIngestor 闭环与运行时被动上下文投影。
package selfperception

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"

	"RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/self"
)

const (
	DefaultTimeZone             = "Asia/Shanghai"
	DefaultHeartbeatInterval    = 60 * time.Second
	DefaultRestartMinDowntime   = 300 * time.Second
	DefaultChannelDebounce      = 30 * time.Second
	DefaultChannelMaxWait       = 60 * time.Second
	DefaultChannelSustainedMin  = 60 * time.Second
	DefaultRoutingWindow        = 5 * time.Minute
	DefaultRoutingSustainedMin  = 2 * time.Minute
	DefaultRuntimeContextWindow = 24 * time.Hour
	DefaultRuntimeMaxNotes      = 5
)

// DefaultIdleMilestonesHours 是通道静默时长粗粒度阶梯（小时）。
var DefaultIdleMilestonesHours = []int{6, 24, 72}

// Options 配置自身与时间感知节律阈值及注入时钟。
type Options struct {
	OwnerID              string
	TimeZone             string
	HeartbeatInterval    time.Duration
	RestartMinDowntime   time.Duration
	ChannelDebounce      time.Duration
	ChannelSustainedMin  time.Duration
	RoutingWindow        time.Duration
	RoutingSustainedMin  time.Duration
	IdleMilestonesHours  []int
	RuntimeContextWindow time.Duration
	RuntimeMaxNotes      int
	Now                  func() time.Time
}

func (o Options) withDefaults() (Options, *time.Location, error) {
	if strings.TrimSpace(o.OwnerID) == "" {
		o.OwnerID = person.OwnerID
	}
	if strings.TrimSpace(o.TimeZone) == "" {
		o.TimeZone = DefaultTimeZone
	}
	loc, err := LoadLocation(o.TimeZone)
	if err != nil {
		return Options{}, nil, err
	}
	if o.HeartbeatInterval <= 0 {
		o.HeartbeatInterval = DefaultHeartbeatInterval
	}
	if o.RestartMinDowntime <= 0 {
		o.RestartMinDowntime = DefaultRestartMinDowntime
	}
	if o.ChannelDebounce <= 0 {
		o.ChannelDebounce = DefaultChannelDebounce
	}
	if o.ChannelSustainedMin <= 0 {
		o.ChannelSustainedMin = DefaultChannelSustainedMin
	}
	if o.RoutingWindow <= 0 {
		o.RoutingWindow = DefaultRoutingWindow
	}
	if o.RoutingSustainedMin <= 0 {
		o.RoutingSustainedMin = DefaultRoutingSustainedMin
	}
	if len(o.IdleMilestonesHours) == 0 {
		o.IdleMilestonesHours = append([]int(nil), DefaultIdleMilestonesHours...)
	}
	if o.RuntimeContextWindow <= 0 {
		o.RuntimeContextWindow = DefaultRuntimeContextWindow
	}
	if o.RuntimeMaxNotes <= 0 {
		o.RuntimeMaxNotes = DefaultRuntimeMaxNotes
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o, loc, nil
}

// LoadLocation 加载配置的 IANA 时区，默认支持 Asia/Shanghai（内置 time/tzdata 兼容 Windows）。
func LoadLocation(tz string) (*time.Location, error) {
	name := strings.TrimSpace(tz)
	if name == "" {
		name = DefaultTimeZone
	}
	if strings.EqualFold(name, "UTC+8") {
		return time.FixedZone("Asia/Shanghai", 8*3600), nil
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("无效时区 %q: %w", name, err)
	}
	return loc, nil
}

// Publisher 将一等公民事件落入事件日志与 event_outbox；优先复用 QueuedLog 事务原子入口。
type Publisher struct {
	Owner  string
	Events event.Log
	Queue  event.Queue
}

// Publish 幂等发布事件；事件日志分配正整数全局 seq，供后续 cog_experience 幂等沉淀使用。
func (p Publisher) Publish(ctx context.Context, input event.Event) (event.Event, bool, error) {
	owner := strings.TrimSpace(p.Owner)
	if owner == "" {
		owner = person.OwnerID
	}
	if qlog, ok := p.Events.(event.QueuedLog); ok && p.Events != nil {
		res, err := qlog.AppendQueued(ctx, owner, input)
		if err != nil {
			return event.Event{}, false, err
		}
		return res.Event, res.Inserted, nil
	}
	ev := input
	inserted := true
	if p.Events != nil {
		res, err := p.Events.Append(ctx, input)
		if err != nil {
			return event.Event{}, false, err
		}
		ev = res.Event
		inserted = res.Inserted
		if !inserted {
			return ev, false, nil
		}
		ev.RawPayload = input.RawPayload
	}
	if p.Queue == nil {
		return ev, inserted, errors.New("自身感知缺少事件出队仓储")
	}
	if err := p.Queue.Enqueue(ctx, owner, ev); err != nil {
		return event.Event{}, false, err
	}
	return ev, inserted, nil
}

// Deps 汇总自身与时间感知运行闭环所需的持久化端口。
type Deps struct {
	Events      event.Log
	Queue       event.SelfQueue
	Snapshots   self.StateSnapshotStore
	Experiences cognition.ExperienceService
	Options     Options
}

// Service 统一编排 system / environment 生产者与 SelfExperienceIngestor 闭环，
// 同时作为 self.RuntimePerceptionReader 供 contextproviders 注入 Tier 2 动态上下文。
type Service struct {
	billing          billingState
	accountStore     self.StateSnapshotStore
	accountPublisher Publisher
	opts             Options
	loc              *time.Location
	Heartbeat        *HeartbeatMonitor
	Channels         *ChannelMonitor
	Routing          *RoutingMonitor
	Capabilities     *CapabilityDetector
	TimeRhythm       *TimeRhythmProducer
	Idle             *IdleMilestoneTracker
	Ingestor         *Ingestor
}

var _ self.RuntimePerceptionReader = (*Service)(nil)

// NewService 构造自身与时间感知完整运行服务。
func NewService(d Deps) (*Service, error) {
	if d.Snapshots == nil {
		return nil, errors.New("自身感知缺少 StateSnapshotStore")
	}
	if d.Queue == nil {
		return nil, errors.New("自身感知缺少 SelfQueue")
	}
	opts, loc, err := d.Options.withDefaults()
	if err != nil {
		return nil, err
	}
	pub := Publisher{
		Owner:  opts.OwnerID,
		Events: d.Events,
		Queue:  selfQueueEnqueuer{q: d.Queue},
	}
	ingestor, err := NewIngestor(IngestorDeps{
		Queue:       d.Queue,
		Events:      d.Events,
		Snapshots:   d.Snapshots,
		Experiences: d.Experiences,
		Options:     opts,
	})
	if err != nil {
		return nil, err
	}
	return &Service{
		accountStore: d.Snapshots, accountPublisher: pub,
		opts:         opts,
		loc:          loc,
		Heartbeat:    NewHeartbeatMonitor(d.Snapshots, pub, opts),
		Channels:     NewChannelMonitor(d.Snapshots, pub, opts),
		Routing:      NewRoutingMonitor(d.Snapshots, pub, opts),
		Capabilities: NewCapabilityDetector(d.Snapshots, pub, opts),
		TimeRhythm:   NewTimeRhythmProducer(d.Snapshots, pub, opts, loc),
		Idle:         NewIdleMilestoneTracker(d.Snapshots, pub, opts),
		Ingestor:     ingestor,
	}, nil
}

// Startup 执行进程启动期的三项自省：恢复停机检测、能力清单 Diff、时间节律核对与运行时上下文预热。
func (s *Service) Startup(ctx context.Context, manifest CapabilityManifest) error {
	if err := s.Ingestor.Warm(ctx); err != nil {
		return err
	}
	if _, err := s.Heartbeat.CheckRestart(ctx); err != nil {
		return err
	}
	if _, _, err := s.Capabilities.Check(ctx, manifest); err != nil {
		return err
	}
	if err := s.TimeRhythm.Check(ctx); err != nil {
		return err
	}
	return nil
}

// TickPeriodic 执行周期性节律与持续故障晋升检查（时间段/跨日、断连持续、降级持续、通道静默阶梯）。
func (s *Service) TickPeriodic(ctx context.Context) error {
	var errs []error
	if err := s.TimeRhythm.Check(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := s.Channels.Tick(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := s.Routing.Tick(ctx); err != nil {
		errs = append(errs, err)
	}
	if err := s.Idle.Check(ctx); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// RuntimeView 返回面向 PromptTier2Dynamic 的精简 24h 自身感知与时间节律只读视图。
func (s *Service) RuntimeView(ctx context.Context, q self.RuntimePerceptionQuery) self.RuntimePerceptionView {
	v := s.Ingestor.RuntimeView(ctx, q)
	v.Billing = s.Billing()
	return v
}

// RecordInteraction 记录房间或私聊新互动，立即重置静默阶梯并在该线程已有历史记录时持久化清除静默提示。
func (s *Service) RecordInteraction(ctx context.Context, ch event.Channel, threadID string, at time.Time) error {
	return s.RecordInteractionWithActor(ctx, ch, threadID, "", at)
}

// RecordInteractionWithActor 记录带发言者身份（仅作单向哈希隔离）的房间或私聊新互动，
// 重置静默阶梯并保留上一次互动时间戳供同作用域间隔查询。
func (s *Service) RecordInteractionWithActor(ctx context.Context, ch event.Channel, threadID, actorID string, at time.Time) error {
	if at.IsZero() {
		at = s.opts.Now().UTC()
	} else {
		at = at.UTC()
	}
	hadPrev, snapState, errIdle := s.Idle.recordInteraction(ctx, ch, threadID, actorID, at)
	if errIdle == nil {
		s.Ingestor.RecordThreadInteraction(ch, threadID, snapState, actorID, at)
	}
	var errClear error
	if hadPrev || s.Ingestor.HasThreadIdle(ch, threadID) {
		errClear = s.Ingestor.ClearThreadIdle(ctx, ch, threadID, at)
	}
	return errors.Join(errIdle, errClear)
}

// OnChannelDisconnected 转发通道断连信号给 ChannelMonitor。
func (s *Service) OnChannelDisconnected(ctx context.Context, ch event.Channel, rawDetail string) error {
	return s.Channels.OnDisconnected(ctx, ch, rawDetail)
}

// OnChannelReconnected 转发通道重连信号给 ChannelMonitor。
func (s *Service) OnChannelReconnected(ctx context.Context, ch event.Channel) error {
	return s.Channels.OnReconnected(ctx, ch)
}

// OnRoutingDegraded 转发路由降级信号给 RoutingMonitor。
func (s *Service) OnRoutingDegraded(ctx context.Context, tier string, rawMeta map[string]any) error {
	return s.Routing.OnDegraded(ctx, tier, rawMeta)
}

// OnRoutingRecovered 转发路由恢复信号给 RoutingMonitor。
func (s *Service) OnRoutingRecovered(ctx context.Context, tier string) error {
	return s.Routing.OnRecovered(ctx, tier)
}

type selfQueueEnqueuer struct {
	q event.SelfQueue
}

func (e selfQueueEnqueuer) Enqueue(ctx context.Context, owner string, ev event.Event) error {
	return e.q.Enqueue(ctx, owner, ev)
}

func (selfQueueEnqueuer) Claim(context.Context) (event.Delivery, error) {
	return event.Delivery{}, event.ErrNotFound
}

func (selfQueueEnqueuer) Finish(context.Context, event.Delivery, time.Time) error {
	return nil
}
