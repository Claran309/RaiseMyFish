package inmem_test

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"RaiseMyFish/internal/adapters/inmem"
	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
)

// ShadowContract 允许 PG17 工厂用同一事务域实现两个端口。
type ShadowContract interface {
	p.Store
	c.Store
}
type Factory func(*testing.T) ShadowContract

func TestShadow(t *testing.T) {
	factory := func(*testing.T) ShadowContract { return inmem.NewShadowStore() }
	RunPersonContract(t, factory)
	RunCognitionContract(t, factory)
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
func rejected(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("错误接受了无效操作")
	}
}

func change(v p.ChannelIdentity) p.Change {
	return p.Change{Account: v.Account, Version: v.Version, At: time.Unix(42, 0).UTC(), Operator: p.OwnerID, Reason: "合成校正"}
}
func pair(t *testing.T, s ShadowContract) (p.ChannelIdentity, p.ChannelIdentity) {
	t.Helper()
	a, err := s.ResolveOrCreate(t.Context(), p.Account{Channel: event.ChannelQQ, ExternalUserID: "same"})
	check(t, err)
	b, err := s.ResolveOrCreate(t.Context(), p.Account{Channel: event.ChannelDM, ExternalUserID: "same"})
	check(t, err)
	if a.PersonID == b.PersonID || a.PersonID == p.OwnerID || b.PersonID == p.OwnerID {
		t.Fatal("跨平台自动合并")
	}
	return a, b
}
func experience(v p.ChannelIdentity, id string, seq int64) c.ExperienceEvent {
	return c.ExperienceEvent{ID: id, SourceEventID: "src-" + id, SourceSeq: seq, OccurredAt: time.Unix(1700000000+seq, 0).UTC(), Original: v.Account, PersonID: v.PersonID, BindingVersion: v.Version, EventAuthenticity: c.RecordedInbound, ClaimVeracity: c.UnverifiedClaim, SourceType: c.UserClaim, Access: p.Access{Scope: event.ScopePublic}, Status: c.Active, Body: "合成-" + id}
}
func projection(events ...c.ExperienceEvent) c.Projection {
	v := c.Projection{ID: "item", Access: events[0].Access, Body: "旧摘要", Status: c.Active}
	for _, e := range events {
		v.EvidenceIDs = append(v.EvidenceIDs, c.Evidence{ID: e.ID, BindingVersion: e.BindingVersion})
	}
	return v
}
func put(t *testing.T, s ShadowContract, v c.Projection) {
	t.Helper()
	check(t, s.UpsertEpisode(t.Context(), c.ParentEpisode{Projection: v}))
	check(t, s.UpsertUnit(t.Context(), c.CognitionUnit{Projection: v, Kind: c.EpisodicNote}))
}

func RunPersonContract(t *testing.T, newStore Factory) {
	t.Run("独立账号信任与误绑回退", func(t *testing.T) {
		ctx := t.Context()
		s := newStore(t)
		a, _ := pair(t, s)
		trusted, err := s.Bind(ctx, change(a), a.PersonID, true)
		check(t, err)
		owner, err := s.Bind(ctx, change(trusted), p.OwnerID, true)
		check(t, err)
		e := experience(owner, "claim", 1)
		e.SourceType = c.OwnerDirect
		e.ClaimVeracity = c.VerifiedFact
		check(t, s.RecordExperience(ctx, e))
		_, err = s.SplitMerged(ctx, change(owner))
		check(t, err)
		got, err := s.Experience(ctx, e.ID, p.Audience{})
		check(t, err)
		if got.SourceType == c.OwnerDirect || got.ClaimVeracity == c.VerifiedFact {
			t.Fatal("误绑经历仍享有主人权威")
		}
	})
	t.Run("跨通道权限回收", func(t *testing.T) {
		ctx := t.Context()
		s := newStore(t)
		a, b := pair(t, s)
		a, err := s.Bind(ctx, change(a), p.OwnerID, true)
		check(t, err)
		b, err = s.Bind(ctx, change(b), p.OwnerID, true)
		check(t, err)
		u := p.Audience{Account: a.Account, PersonID: a.PersonID, IsPrivate: true, AllowPrivateChannel: true}
		for i, scope := range []event.Scope{event.ScopeSystem, event.ScopeUserPrivate} {
			e := experience(b, string(scope), int64(i+1))
			e.Access = p.Access{Scope: scope, OwnerPersonID: p.OwnerID}
			check(t, s.RecordExperience(ctx, e))
			v := projection(e)
			v.ID = e.ID
			put(t, s, v)
			_, err := s.Experience(ctx, e.ID, u)
			check(t, err)
			_, err = s.Unit(ctx, e.ID, u)
			check(t, err)
			_, err = s.Episode(ctx, e.ID, u)
			check(t, err)
			group, denied := u, u
			group.IsPrivate = false
			denied.AllowPrivateChannel = false
			for _, bad := range []p.Audience{group, denied, {}} {
				_, err = s.Experience(ctx, e.ID, bad)
				rejected(t, err)
				_, err = s.Episode(ctx, e.ID, bad)
				rejected(t, err)
				_, err = s.Unit(ctx, e.ID, bad)
				rejected(t, err)
			}
		}
		fresh, err := s.Unbind(ctx, change(a))
		check(t, err)
		again, err := s.ResolveOrCreate(ctx, a.Account)
		check(t, err)
		if fresh != again || fresh.PersonID == a.PersonID || fresh.AllowPrivateChannel {
			t.Fatal("解绑未生效")
		}
		_, err = s.Unbind(ctx, change(a))
		rejected(t, err)
		for _, scope := range []event.Scope{event.ScopeSystem, event.ScopeUserPrivate} {
			_, err = s.Experience(ctx, string(scope), u)
			rejected(t, err)
			_, err = s.Unit(ctx, string(scope), u)
			rejected(t, err)
			_, err = s.Episode(ctx, string(scope), u)
			rejected(t, err)
		}
		log, err := s.MergeLog(ctx, a.Account)
		check(t, err)
		if len(log) != 2 || log[0].Operation != p.Bind || log[1].Operation != p.Unbind || log[1].FromPersonID != a.PersonID || log[1].ToPersonID != fresh.PersonID {
			t.Fatal("审计链错误")
		}
	})
	t.Run("关系快照", func(t *testing.T) {
		s := newStore(t)
		ctx := t.Context()
		a, b := pair(t, s)
		r, err := s.Relationship(ctx, a.PersonID)
		check(t, err)
		r.SharedTopics = []string{"合成"}
		r.LastSeenByChannel = map[event.Channel]time.Time{a.Channel: change(a).At}
		check(t, s.SaveRelationship(ctx, r))
		for range 2 {
			r.SharedTopics[0] = "外部修改"
			delete(r.LastSeenByChannel, a.Channel)
			r, err = s.Relationship(ctx, a.PersonID)
			check(t, err)
			if r.SharedTopics[0] != "合成" || len(r.LastSeenByChannel) != 1 {
				t.Fatal("关系浅拷贝")
			}
		}
		_, err = s.Bind(ctx, change(a), b.PersonID, false)
		check(t, err)
		rejected(t, s.SaveRelationship(ctx, r))
		r, err = s.Relationship(ctx, a.PersonID)
		check(t, err)
		if !r.Disputed || len(r.SharedTopics) != 0 {
			t.Fatal("旧关系未失效")
		}
	})
}

func stone(e c.ExperienceEvent, op c.Operation) c.RedactionTombstone {
	reason := c.PrivacyRequest
	if op == c.Retract {
		reason = c.Correction
	}
	return c.RedactionTombstone{Operation: op, SourceEventID: e.SourceEventID, Reason: reason, OperatorID: p.OwnerID, At: time.Unix(50, 0).UTC()}
}

func blocked(t *testing.T, s ShadowContract, want c.Status, refs []c.Evidence) {
	t.Helper()
	ctx := t.Context()
	ep, err := s.Episode(ctx, "item", p.Audience{})
	rejected(t, err)
	unit, err := s.Unit(ctx, "item", p.Audience{})
	rejected(t, err)
	if ep.Body != "" || unit.Body != "" {
		t.Fatal("错误路径泄漏正文")
	}
	for _, key := range []c.Target{{ID: "item"}, {ID: "item", IsUnit: true}} {
		v, err := s.ProjectionState(ctx, key)
		check(t, err)
		if v.Status != want || v.Body != "" || !slices.Equal(v.EvidenceIDs, refs) {
			t.Fatalf("阻断状态错误 %+v", v)
		}
		rejected(t, s.Rebuild(ctx, key, v.Version-1))
		if want == c.Retracted {
			rejected(t, s.Rebuild(ctx, key, v.Version))
		}
	}
}

func RunCognitionContract(t *testing.T, newStore Factory) {
	t.Run("明确事实需要核验支撑", func(t *testing.T) {
		s := newStore(t)
		ctx := t.Context()
		a, _ := pair(t, s)
		x, y, z := experience(a, "fact", 1), experience(a, "rumor", 2), experience(a, "action", 3)
		x.ClaimVeracity = c.VerifiedFact
		y.SourceType = c.ThirdPartyHearsay
		z.EventAuthenticity, z.SourceType = c.ActionUnverified, c.SystemObs
		check(t, s.RecordExperience(ctx, x))
		for _, e := range []c.ExperienceEvent{y, z} {
			check(t, s.RecordExperience(ctx, e))
			v := projection(e)
			v.ID = e.ID
			if s.UpsertUnit(ctx, c.CognitionUnit{Projection: v, Kind: c.ExplicitFact}) == nil {
				t.Errorf("仅凭 %s 写入事实", e.ID)
			}
		}
		check(t, s.UpsertUnit(ctx, c.CognitionUnit{Projection: projection(x, y, z), Kind: c.ExplicitFact}))
		key := c.Target{ID: "item", IsUnit: true}
		check(t, s.ApplyTombstone(ctx, stone(z, c.Retract)))
		before, err := s.ProjectionState(ctx, key)
		check(t, err)
		check(t, s.Rebuild(ctx, key, before.Version))
		fact, err := s.Unit(ctx, key.ID, p.Audience{})
		check(t, err)
		if fact.Body != x.Body {
			t.Fatal("事实重建混入未核验正文")
		}
		check(t, s.UpsertUnit(ctx, fact))
		fact, err = s.Unit(ctx, key.ID, p.Audience{})
		check(t, err)
		fact.Body = y.Body
		rejected(t, s.UpsertUnit(ctx, fact))
		check(t, s.ApplyTombstone(ctx, stone(x, c.PrivacyDelete)))
		v, err := s.ProjectionState(ctx, key)
		check(t, err)
		rejected(t, s.Rebuild(ctx, key, v.Version))
		state, err := s.ProjectionState(ctx, key)
		check(t, err)
		if state.Status != c.Disputed || state.Version <= v.Version {
			t.Fatal("缺少核验支撑时未转为争议状态")
		}
		got, err := s.Unit(ctx, key.ID, p.Audience{})
		rejected(t, err)
		if got.Body != "" {
			t.Fatal("争议事实仍可读")
		}
	})
	t.Run("先墓碑后回放", func(t *testing.T) {
		ctx := t.Context()
		s := newStore(t)
		a, _ := pair(t, s)
		e := experience(a, "late", 1)
		bad := stone(e, c.PrivacyDelete)
		source, operator := bad, bad
		source.SourceEventID, operator.OperatorID = e.Body, e.Body
		rejected(t, s.ApplyTombstone(ctx, source))
		rejected(t, s.ApplyTombstone(ctx, operator))
		operator.OperatorID = "private-note-42"
		rejected(t, s.ApplyTombstone(ctx, operator))
		_, err := s.Tombstone(ctx, e.SourceEventID)
		rejected(t, err)
		bad.Reason = c.ReasonCode(e.Body)
		rejected(t, s.ApplyTombstone(ctx, bad))
		for _, op := range []c.Operation{c.Retract, c.PrivacyDelete, c.Retract} {
			check(t, s.ApplyTombstone(ctx, stone(e, op)))
			rejected(t, s.RecordExperience(ctx, e))
		}
		got, err := s.Tombstone(ctx, e.SourceEventID)
		check(t, err)
		if got.Operation != c.PrivacyDelete {
			t.Fatal("隐私墓碑降级")
		}
	})
	t.Run("真实性与更正", func(t *testing.T) {
		s := newStore(t)
		ctx := t.Context()
		a, _ := pair(t, s)
		e := experience(a, "old", 1)
		bad := e
		bad.SourceType = c.ThirdPartyHearsay
		bad.ClaimVeracity = c.VerifiedFact
		rejected(t, s.RecordExperience(ctx, bad))
		e.EventAuthenticity = c.ActionUnverified
		e.SourceType = c.SystemObs
		check(t, s.RecordExperience(ctx, e))
		check(t, s.RecordExperience(ctx, e))
		bad = e
		bad.EventAuthenticity = c.ActionVerified
		bad.SourceType = c.VerifiedReceipt
		bad.ReceiptID = "receipt"
		rejected(t, s.RecordExperience(ctx, bad))
		next := experience(a, "new", 2)
		next.SupersedesID = e.ID
		check(t, s.RecordExperience(ctx, next))
		for _, want := range []c.ExperienceEvent{e, next} {
			got, err := s.Experience(ctx, want.ID, p.Audience{})
			check(t, err)
			if got != want {
				t.Fatal("更正篡改事件")
			}
		}
	})
	t.Run("房间隔离", func(t *testing.T) {
		s := newStore(t)
		a, _ := pair(t, s)
		ctx := t.Context()
		e := experience(a, "room", 1)
		e.Access = p.Access{Scope: event.ScopeRoom, ThreadID: "thread", Channel: a.Channel}
		check(t, s.RecordExperience(ctx, e))
		v := projection(e)
		put(t, s, v)
		u := p.Audience{Account: a.Account, ThreadID: e.ThreadID}
		_, err := s.Episode(ctx, v.ID, u)
		check(t, err)
		u.ThreadID = "other"
		_, err = s.Episode(ctx, v.ID, u)
		rejected(t, err)
		v.ID = "wrong"
		v.Access = p.Access{Scope: event.ScopePublic}
		rejected(t, s.UpsertEpisode(ctx, c.ParentEpisode{Projection: v}))
	})
	for _, op := range []c.Operation{c.PrivacyDelete, c.Retract, "split"} {
		t.Run(string(op), func(t *testing.T) {
			s := newStore(t)
			ctx := t.Context()
			first, b := pair(t, s)
			a, err := s.Bind(ctx, change(first), b.PersonID, false)
			check(t, err)
			x, y := experience(a, "x", 1), experience(b, "y", 2)
			check(t, s.RecordExperience(ctx, x))
			check(t, s.RecordExperience(ctx, y))
			v := projection(x, y)
			put(t, s, v)
			v.EvidenceIDs[0].ID = "外部修改"
			unit, err := s.Unit(ctx, v.ID, p.Audience{})
			check(t, err)
			if unit.IndependentSourceCount != 1 || unit.EvidenceIDs[0].ID != x.ID {
				t.Fatal("来源去重或写入拷贝错误")
			}
			unit.EvidenceIDs[0].ID = "外部修改"
			unit.SourceTypes[0] = c.OwnerDirect
			ep, err := s.Episode(ctx, v.ID, p.Audience{})
			check(t, err)
			ep.Participants[0] = "外部修改"
			ep.EvidenceIDs[0].ID = "外部修改"
			stale, err := s.Unit(ctx, v.ID, p.Audience{})
			check(t, err)
			if stale.EvidenceIDs[0].ID != x.ID || stale.SourceTypes[0] != c.UserClaim {
				t.Fatal("读取浅拷贝")
			}
			if op == "split" {
				split, err := s.SplitMerged(ctx, change(a))
				check(t, err)
				got, err := s.Experience(ctx, x.ID, p.Audience{})
				check(t, err)
				if split.PersonID != first.PersonID || got.PersonID != first.PersonID || got.Original != a.Account {
					t.Fatal("拆分归属错误")
				}
				log, err := s.MergeLog(ctx, a.Account)
				check(t, err)
				if len(log) != 2 || log[1].Operation != p.Split {
					t.Fatal("拆分无审计")
				}
			} else {
				mark := stone(x, op)
				check(t, s.ApplyTombstone(ctx, mark))
				check(t, s.ApplyTombstone(ctx, mark))
				got, err := s.Tombstone(ctx, x.SourceEventID)
				check(t, err)
				if got != mark {
					t.Fatal("墓碑不一致")
				}
				_, err = s.SplitMerged(ctx, change(a))
				check(t, err)
				_, err = s.Experience(ctx, x.ID, p.Audience{})
				rejected(t, err)
			}
			rejected(t, s.RecordExperience(ctx, x))
			rejected(t, s.UpsertUnit(ctx, stale))
			stale.ID = "new"
			stale.Version = 0
			rejected(t, s.UpsertUnit(ctx, stale))
			rejected(t, s.UpsertEpisode(ctx, c.ParentEpisode{Projection: projection(x)}))
			blocked(t, s, c.NeedsRebuild, projection(y).EvidenceIDs)
			for _, key := range []c.Target{{ID: v.ID}, {ID: v.ID, IsUnit: true}} {
				state, err := s.ProjectionState(ctx, key)
				check(t, err)
				state.Body = "旧摘要"
				state.Status = c.Active
				if key.IsUnit {
					rejected(t, s.UpsertUnit(ctx, c.CognitionUnit{Projection: state, Kind: c.EpisodicNote}))
				} else {
					rejected(t, s.UpsertEpisode(ctx, c.ParentEpisode{Projection: state}))
				}
				check(t, s.Rebuild(ctx, key, state.Version))
			}
			rebuilt, err := s.Unit(ctx, v.ID, p.Audience{})
			check(t, err)
			episode, err := s.Episode(ctx, v.ID, p.Audience{})
			check(t, err)
			if rebuilt.Body != y.Body || episode.Body != y.Body || !slices.Equal(episode.Participants, []string{b.PersonID}) {
				t.Fatal("重建污染")
			}
			rebuilt.Body, episode.Body = v.Body, v.Body
			if s.UpsertUnit(ctx, rebuilt) == nil {
				t.Error("最新版本回注了旧认知正文")
			}
			if s.UpsertEpisode(ctx, episode) == nil {
				t.Error("最新版本回注了旧情景正文")
			}
			check(t, s.ApplyTombstone(ctx, stone(y, c.PrivacyDelete)))
			blocked(t, s, c.Retracted, nil)
		})
	}
	for _, op := range []string{"删除", "解绑"} {
		t.Run("重建并发二次"+op, func(t *testing.T) {
			ctx := t.Context()
			s := newStore(t)
			a, b := pair(t, s)
			x, y := experience(a, "x", 1), experience(b, "y", 2)
			check(t, s.RecordExperience(ctx, x))
			check(t, s.RecordExperience(ctx, y))
			put(t, s, projection(x, y))
			check(t, s.ApplyTombstone(ctx, stone(x, c.PrivacyDelete)))
			start := make(chan struct{})
			var wg sync.WaitGroup
			for _, key := range []c.Target{{ID: "item"}, {ID: "item", IsUnit: true}} {
				v, err := s.ProjectionState(ctx, key)
				check(t, err)
				wg.Go(func() { <-start; _ = s.Rebuild(ctx, key, v.Version) })
			}
			close(start)
			var err error
			if op == "删除" {
				err = s.ApplyTombstone(ctx, stone(y, c.PrivacyDelete))
			} else {
				_, err = s.Unbind(ctx, change(b))
			}
			wg.Wait()
			check(t, err)
			blocked(t, s, c.Retracted, nil)
		})
	}
	t.Run("治理与投影竞写", func(t *testing.T) {
		ctx := t.Context()
		s := newStore(t)
		a, b := pair(t, s)
		a, err := s.Bind(ctx, change(a), b.PersonID, true)
		check(t, err)
		x, y, z := experience(a, "split", 1), experience(b, "delete", 2), experience(b, "late", 3)
		check(t, s.RecordExperience(ctx, x))
		check(t, s.RecordExperience(ctx, y))
		v := projection(x, y)
		put(t, s, v)
		v.Version = 1
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, f := range []func() error{
			func() error { return s.RecordExperience(ctx, x) },
			func() error { return s.RecordExperience(ctx, y) },
			func() error { return s.RecordExperience(ctx, z) },
			func() error { return s.UpsertUnit(ctx, c.CognitionUnit{Projection: v, Kind: c.EpisodicNote}) },
			func() error { return s.UpsertEpisode(ctx, c.ParentEpisode{Projection: v}) },
		} {
			wg.Go(func() { <-start; _ = f() }) // 两种提交顺序均可，最终状态必须一致。
		}
		wg.Go(func() {
			<-start
			if _, err := s.SplitMerged(ctx, change(a)); err != nil {
				t.Error(err)
			}
		})
		for _, e := range []c.ExperienceEvent{y, z} {
			wg.Go(func() {
				<-start
				if err := s.ApplyTombstone(ctx, stone(e, c.PrivacyDelete)); err != nil {
					t.Error(err)
				}
			})
		}
		close(start)
		wg.Wait()
		blocked(t, s, c.Retracted, nil)
		for _, e := range []c.ExperienceEvent{y, z} {
			rejected(t, s.RecordExperience(ctx, e))
			_, err := s.Experience(ctx, e.ID, p.Audience{})
			rejected(t, err)
		}
	})
}

func TestExperienceServiceInmem(t *testing.T) {
	ctx := t.Context()
	b := inmem.New()
	s := b.Shadow()
	wmStore := inmem.NewWatermarkStore(s, b.EventLog)
	t0 := time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)

	accA := p.Account{Channel: event.ChannelQQ, ExternalUserID: "inmem-u-1"}

	// 1. 反回声室拒写
	for _, badSrc := range []c.ExperienceIngestSource{"", "draft", "self_narrative", "reflection", "summary", "l2_v3"} {
		_, err := s.IngestExperience(ctx, c.ExperienceIngestInput{
			ID: "bad-" + string(badSrc), SourceEventID: "bad-evt-" + string(badSrc), SourceSeq: 1,
			Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: badSrc, Body: "非法来源",
		})
		if !errors.Is(err, c.ErrRejectedIngestSource) {
			t.Fatalf("来源 %q 期望返回 ErrRejectedIngestSource，实际: %v", badSrc, err)
		}
	}
	if _, err := s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "bad-rcpt", SourceEventID: "bad-evt-rcpt", SourceSeq: 1,
		Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestConfirmedAction, Body: "缺回执",
	}); !errors.Is(err, c.ErrMissingReceipt) {
		t.Fatalf("缺回执期望返回 ErrMissingReceipt，实际: %v", err)
	}

	// 2. 正常写入 + 同内容幂等 + 冲突内容返回 ErrConflict
	res1, err := s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "inmem-exp-1", SourceEventID: "inmem-evt-1", SourceSeq: 10, OccurredAt: t0,
		Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "初始入站",
	})
	check(t, err)
	if !res1.Inserted || res1.Watermark.FastSeq != 10 || res1.Watermark.SafeSeq != 0 {
		t.Fatalf("首次写入结果或水位异常: %+v", res1)
	}

	dup, err := s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "inmem-exp-1", SourceEventID: "inmem-evt-1", SourceSeq: 10, OccurredAt: t0,
		Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "初始入站",
	})
	check(t, err)
	if dup.Inserted || dup.Experience.ID != "inmem-exp-1" {
		t.Fatalf("同内容重放应幂等: %+v", dup)
	}

	for i, badReplay := range []c.ExperienceIngestInput{
		{ID: "diff-id", SourceEventID: "inmem-evt-1", SourceSeq: 10, OccurredAt: t0, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "初始入站"},
		{ID: "inmem-exp-1", SourceEventID: "inmem-evt-1", SourceSeq: 10, OccurredAt: t0, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "正文冲突"},
		{ID: "inmem-exp-1", SourceEventID: "inmem-evt-1", SourceSeq: 10, OccurredAt: t0, Original: accA, Access: p.Access{Scope: event.ScopeRoom, ThreadID: "r1", Channel: event.ChannelQQ}, IngestSource: c.IngestInboundEvent, Body: "初始入站"},
		{ID: "inmem-exp-1", SourceEventID: "inmem-evt-1", SourceSeq: 10, OccurredAt: t0, Original: p.Account{Channel: event.ChannelQQ, ExternalUserID: "other"}, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "初始入站"},
		{ID: "inmem-exp-1", SourceEventID: "inmem-evt-1", SourceSeq: 10, OccurredAt: t0, Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestConfirmedAction, ReceiptID: "rcpt-1", Body: "初始入站"},
	} {
		if _, err := s.IngestExperience(ctx, badReplay); !errors.Is(err, c.ErrConflict) {
			t.Fatalf("冲突重放 #%d 期望 ErrConflict，实际: %v", i, err)
		}
	}

	// 3. 越权绑定拒写（传入 OwnerID / 他人 PersonID）且无身份残留
	for _, targetPID := range []string{p.OwnerID, res1.Experience.PersonID} {
		unbound := p.Account{Channel: event.ChannelDM, ExternalUserID: "unbound-" + targetPID}
		_, err := s.IngestExperience(ctx, c.ExperienceIngestInput{
			ID: "hijack-" + targetPID, SourceEventID: "evt-hijack-" + targetPID, SourceSeq: 11, OccurredAt: t0,
			Original: unbound, PersonID: targetPID, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "越权绑定",
		})
		if !errors.Is(err, c.ErrConflict) {
			t.Fatalf("未绑定账号指定 %s 期望 ErrConflict，实际: %v", targetPID, err)
		}
		// 后续正常创建应拿到全新独立陌生人主体，证明之前未静默绑定或残留
		created, err := s.ResolveOrCreate(ctx, unbound)
		check(t, err)
		if created.PersonID == targetPID || created.AllowPrivateChannel {
			t.Fatalf("拒绝后发生身份残留或提权: %+v", created)
		}
	}

	// 4. 非法输入（如坏 SupersedesID）原子回滚零残留：新账号不得被提前落盘
	rollbackAcc := p.Account{Channel: event.ChannelLive, ExternalUserID: "rollback-u"}
	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-rollback", SourceEventID: "evt-rollback", SourceSeq: 12, OccurredAt: t0,
		Original: rollbackAcc, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent,
		SupersedesID: "non-existent", Body: "应整体回滚",
	})
	rejected(t, err)
	// 若之前提前写了 s.accounts，这里 ResolveOrCreate 会复用残留 ID；先验证其尚未在关系中存在（通过新写入成功后为全新绑定版本 1）
	rbRes, err := s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-rollback-ok", SourceEventID: "evt-rollback-ok", SourceSeq: 13, OccurredAt: t0,
		Original: rollbackAcc, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "正常写入",
	})
	check(t, err)
	if rbRes.Experience.BindingVersion != 1 {
		t.Fatalf("回滚账号期望初始版本 1，实际 %d", rbRes.Experience.BindingVersion)
	}

	// 5. 水位仅单调推进 fast_seq，不越权拉高 safe_seq
	check(t, wmStore.AdvanceSafeSeq(ctx, 5))
	jumpRes, err := s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-jump-30", SourceEventID: "evt-jump-30", SourceSeq: 30, OccurredAt: t0.Add(time.Minute),
		Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestConfirmedAction, ReceiptID: "rcpt-30", Body: "跳跃回执",
	})
	check(t, err)
	if jumpRes.Watermark.FastSeq != 30 || jumpRes.Watermark.SafeSeq != 5 {
		t.Fatalf("跳跃写入水位异常: %+v", jumpRes.Watermark)
	}
	ooRes, err := s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-oo-20", SourceEventID: "evt-oo-20", SourceSeq: 20, OccurredAt: t0.Add(30 * time.Second),
		Original: accA, Access: p.Access{Scope: event.ScopePublic}, IngestSource: c.IngestInboundEvent, Body: "乱序事件",
	})
	check(t, err)
	if ooRes.Watermark.FastSeq != 30 || ooRes.Watermark.SafeSeq != 5 {
		t.Fatalf("乱序写入水位异常: %+v", ooRes.Watermark)
	}

	// 6. 隐私隔离（public / room / user_private / system + 伪造受众）与墓碑抹除不可见
	ownerAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "inmem-owner"}
	ownerInit, err := s.ResolveOrCreate(ctx, ownerAcc)
	check(t, err)
	ownerBound, err := s.Bind(ctx, change(ownerInit), p.OwnerID, true)
	check(t, err)

	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-room", SourceEventID: "evt-room", SourceSeq: 41, OccurredAt: t0.Add(2 * time.Minute),
		Original: accA, Access: p.Access{Scope: event.ScopeRoom, Channel: event.ChannelQQ, ThreadID: "room-1"},
		IngestSource: c.IngestInboundEvent, Body: "房间密语",
	})
	check(t, err)
	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-priv", SourceEventID: "evt-priv", SourceSeq: 42, OccurredAt: t0.Add(3 * time.Minute),
		Original: ownerAcc, Access: p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: p.OwnerID},
		IngestSource: c.IngestInboundEvent, SourceType: c.OwnerDirect, Body: "主人私聊",
	})
	check(t, err)
	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-sys", SourceEventID: "evt-sys", SourceSeq: 43, OccurredAt: t0.Add(4 * time.Minute),
		Original: ownerAcc, Access: p.Access{Scope: event.ScopeSystem, OwnerPersonID: p.OwnerID},
		IngestSource: c.IngestInboundEvent, SourceType: c.OwnerDirect, Body: "系统观察",
	})
	check(t, err)

	// 伪造受众（用 accA 冒充 OwnerID + IsPrivate + AllowPrivateChannel）看不到 priv 与 sys
	forged := p.Audience{Account: accA, PersonID: p.OwnerID, IsPrivate: true, AllowPrivateChannel: true}
	gotForged, err := s.QueryExperiences(ctx, c.ExperienceQuery{Audience: forged, PersonID: p.OwnerID})
	check(t, err)
	if len(gotForged) != 0 {
		t.Fatalf("伪造受众不应看到私聊或系统记录: %+v", gotForged)
	}

	// 主人授权私聊受众可见 priv 与 sys
	ownerAud := p.Audience{Account: ownerBound.Account, PersonID: p.OwnerID, IsPrivate: true, AllowPrivateChannel: true}
	gotOwner, err := s.QueryExperiences(ctx, c.ExperienceQuery{Audience: ownerAud, PersonID: p.OwnerID})
	check(t, err)
	if len(gotOwner) != 2 || gotOwner[0].ID != "exp-sys" || gotOwner[1].ID != "exp-priv" {
		t.Fatalf("主人私聊查询结果异常: %+v", gotOwner)
	}

	// 抹除 exp-priv 后，Experience() 与 QueryExperiences() 均不可见
	check(t, s.ApplyTombstone(ctx, c.RedactionTombstone{
		SourceEventID: "evt-priv", OperatorID: p.OwnerID, Operation: c.PrivacyDelete, Reason: c.PrivacyRequest, At: t0.Add(5 * time.Minute),
	}))
	_, err = s.Experience(ctx, "exp-priv", ownerAud)
	rejected(t, err)
	gotOwnerAfter, err := s.QueryExperiences(ctx, c.ExperienceQuery{Audience: ownerAud, PersonID: p.OwnerID})
	check(t, err)
	if len(gotOwnerAfter) != 1 || gotOwnerAfter[0].ID != "exp-sys" {
		t.Fatalf("抹除后 exp-priv 仍被返回: %+v", gotOwnerAfter)
	}
}

func TestExperienceRetrieverInmem(t *testing.T) {
	ctx := t.Context()
	s := inmem.NewShadowStore()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)

	pubAcc := p.Account{Channel: event.ChannelLive, ExternalUserID: "u_live_ret"}
	dmAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "u_dm_ret"}
	pubIdent, err := s.ResolveOrCreate(ctx, pubAcc)
	check(t, err)
	dmIdent, err := s.ResolveOrCreate(ctx, dmAcc)
	check(t, err)
	dmIdent, err = s.Bind(ctx, p.Change{
		Account: dmAcc, Version: dmIdent.Version, Operator: p.OwnerID, Reason: "allow_dm", At: now,
	}, dmIdent.PersonID, true)
	check(t, err)

	rel, err := s.Relationship(ctx, dmIdent.PersonID)
	check(t, err)
	rel.TrustBoundary = "私聊核心边界"
	rel.SharedTopics = []string{"秘密话题"}
	check(t, s.SaveRelationship(ctx, rel))

	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-ret-old", SourceEventID: "ev-ret-1", SourceSeq: 1,
		OccurredAt: now.Add(-10 * 24 * time.Hour), Original: pubAcc,
		Access:       p.Access{Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:r1"},
		IngestSource: c.IngestInboundEvent, Body: "十天前聊过猫",
	})
	check(t, err)
	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-ret-new", SourceEventID: "ev-ret-2", SourceSeq: 2,
		OccurredAt: now.Add(-1 * time.Hour), Original: pubAcc,
		Access:       p.Access{Scope: event.ScopeRoom, Channel: event.ChannelLive, ThreadID: "live:r1"},
		IngestSource: c.IngestInboundEvent, Body: "刚才聊到猫",
	})
	check(t, err)
	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-ret-dm", SourceEventID: "ev-ret-3", SourceSeq: 3,
		OccurredAt: now.Add(-10 * time.Minute), Original: dmAcc,
		Access:       p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: dmIdent.PersonID},
		IngestSource: c.IngestInboundEvent, Body: "私聊里的秘密猫",
	})
	check(t, err)

	pubAud := p.Audience{Account: pubAcc, PersonID: pubIdent.PersonID, ThreadID: "live:r1"}
	hits, err := s.RecallExperiences(ctx, pubAud, c.RecallQuery{Query: "猫", Limit: 5, Now: now})
	check(t, err)
	if len(hits) != 2 || hits[0].Experience.ID != "exp-ret-new" || hits[1].Experience.ID != "exp-ret-old" {
		t.Fatalf("inmem 召回隐私或时间衰减排序异常: %+v", hits)
	}

	// 非法零范数向量应被拒绝
	_, err = s.RecallExperiences(ctx, pubAud, c.RecallQuery{
		Query: "猫", Embedding: make([]float32, c.ExperienceEmbeddingDim), Now: now,
	})
	rejected(t, err)

	// 公开场合查纯私聊人物应返回 Found=false
	dmCtxPub, err := s.PersonContext(ctx, pubAud, c.PersonContextQuery{NameOrHandle: "u_dm_ret"})
	check(t, err)
	if dmCtxPub.Found {
		t.Fatalf("inmem 公开场合不得暴露纯私聊主体: %+v", dmCtxPub)
	}

	// [F1 反例] 公开场合查询已合并到同一公开主体的私聊账号 "alice_dm" 必须返回 Found=false
	mergedDMAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: "alice_dm"}
	mergedDMIdent, err := s.ResolveOrCreate(ctx, mergedDMAcc)
	check(t, err)
	_, err = s.Bind(ctx, p.Change{
		Account: mergedDMAcc, Version: mergedDMIdent.Version, Operator: p.OwnerID, Reason: "merge_pub", At: now,
	}, pubIdent.PersonID, true)
	check(t, err)
	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{
		ID: "exp-ret-merged-dm", SourceEventID: "ev-ret-merged-dm", SourceSeq: 4,
		OccurredAt: now.Add(-5 * time.Minute), Original: mergedDMAcc,
		Access:       p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: pubIdent.PersonID},
		IngestSource: c.IngestInboundEvent, Body: "已合并主体的私聊机密",
	})
	check(t, err)
	mergedPubLookup, err := s.PersonContext(ctx, pubAud, c.PersonContextQuery{NameOrHandle: "alice_dm"})
	check(t, err)
	if mergedPubLookup.Found {
		t.Fatalf("inmem 公开场合不得通过已合并私聊账号 alice_dm 暴露跨通道关联: %+v", mergedPubLookup)
	}

	// 授权私聊本人查询可见完整关系与私聊经历
	dmAud := p.Audience{Account: dmAcc, PersonID: dmIdent.PersonID, IsPrivate: true, AllowPrivateChannel: true}
	dmCtxSelf, err := s.PersonContext(ctx, dmAud, c.PersonContextQuery{PersonID: dmIdent.PersonID})
	check(t, err)
	if !dmCtxSelf.Found || dmCtxSelf.Relationship.TrustBoundary != "私聊核心边界" || len(dmCtxSelf.RecentExperiences) != 1 {
		t.Fatalf("inmem 授权私聊应可见完整关系与私聊经历: %+v", dmCtxSelf)
	}

	// RecentTimeline 只返回时间窗内且未抹除的可见经历
	tl, err := s.RecentTimeline(ctx, pubAud, c.TimelineQuery{ThreadID: "live:r1", Hours: 24, Limit: 8, Now: now})
	check(t, err)
	if len(tl) != 1 || tl[0].ID != "exp-ret-new" {
		t.Fatalf("inmem RecentTimeline 结果异常: %+v", tl)
	}
}
