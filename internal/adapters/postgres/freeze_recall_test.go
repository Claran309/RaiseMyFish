package postgres_test

import (
	"RaiseMyFish/internal/adapters/inmem"
	pg "RaiseMyFish/internal/adapters/postgres"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	p "RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/core/persona"
	"RaiseMyFish/internal/core/scene"
	cp "RaiseMyFish/internal/runtime/contextproviders"
	"RaiseMyFish/internal/runtime/toolruntime"
	"context"
	"strings"
	"testing"
	"time"
)

type freezeGrowth struct{}

func (freezeGrowth) ReadGrowthPromptState(context.Context, cc.GrowthPromptQuery) (cc.GrowthPromptState, error) {
	return cc.GrowthPromptState{}, nil
}

func TestFreezeRecall(t *testing.T) {
	t.Run("inmem", func(t *testing.T) { checkFreezeRecall(t, inmem.NewShadowStore()) })
	t.Run("postgres", func(t *testing.T) { _, s, _ := openIsolatedPGForExperience(t); checkFreezeRecall(t, s) })
}

func checkFreezeRecall(t *testing.T, s interface {
	schemeStore
	cp.TemporalSource
	cp.CoreMemorySource
	SetCrossChannelMode(string)
}) {
	ingestAt := time.Now().UTC().Truncate(time.Microsecond)
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const actor = "fixture"
	const stranger = "stranger"
	const ownerActor = "owner-fixture"
	const query = "山茶海棠"
	const fact = "山茶海棠蓝色"
	const sysQuery = "系统机密"
	const sysFact = "山茶海棠系统机密"
	var personID string
	for _, ch := range []event.Channel{event.ChannelDM, event.ChannelLive, event.ChannelComment} {
		a := p.Account{Channel: ch, ExternalUserID: actor}
		v, err := s.ResolveOrCreate(ctx, a)
		must(err)
		if personID == "" {
			personID = v.PersonID
		}
		_, err = s.Bind(ctx, p.Change{Account: a, Version: v.Version, Operator: p.OwnerID, At: ingestAt, Reason: "合成绑定"}, personID, ch == event.ChannelDM)
		must(err)
		_, err = s.ResolveOrCreate(ctx, p.Account{Channel: ch, ExternalUserID: stranger})
		must(err)
	}
	ownerAcc := p.Account{Channel: event.ChannelDM, ExternalUserID: ownerActor}
	ownerIdent, err := s.ResolveOrCreate(ctx, ownerAcc)
	must(err)
	_, err = s.Bind(ctx, p.Change{Account: ownerAcc, Version: ownerIdent.Version, Operator: p.OwnerID, At: ingestAt, Reason: "主人合成绑定"}, p.OwnerID, true)
	must(err)
	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{ID: "flower", SourceEventID: "seed", SourceSeq: 1, Original: p.Account{Channel: event.ChannelDM, ExternalUserID: actor}, OccurredAt: ingestAt.Add(-time.Minute), Access: p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: personID}, IngestSource: c.IngestInboundEvent, Body: fact})
	must(err)
	_, err = s.IngestExperience(ctx, c.ExperienceIngestInput{ID: "sys-secret", SourceEventID: "seed-sys", SourceSeq: 2, Original: ownerAcc, OccurredAt: ingestAt.Add(-time.Minute), Access: p.Access{Scope: event.ScopeSystem, OwnerPersonID: p.OwnerID}, IngestSource: c.IngestInboundEvent, Body: sysFact})
	must(err)
	// PG cog_experience.valid_from 默认取数据库写入时刻 now()；模拟查询时刻须晚于写入时刻以避免时钟抖动。
	now := time.Now().UTC().Add(time.Minute).Truncate(time.Microsecond)
	ctx = pg.WithSimNow(t.Context(), now)
	hasFact := func(snap cc.Snapshot, needle string) bool {
		msgs, _ := snap.PromptPlan.BuildMessages("", "")
		for _, msg := range msgs {
			if strings.Contains(msg.Content, needle) {
				return true
			}
		}
		return false
	}
	for _, mode := range []string{"shared_all", "scheme_c"} {
		s.SetCrossChannelMode(mode)
		compiler, err := cc.NewCompiler(cp.All(cp.Deps{Self: inmem.New().Self, Temporal: s, CoreMemory: s, GrowthPrompt: freezeGrowth{}, Persona: persona.Pack{Soul: "核心"}}), nil, 12000, nil)
		must(err)
		for _, ch := range []event.Channel{event.ChannelDM, event.ChannelLive, event.ChannelComment} {
			private := ch == event.ChannelDM
			thread := string(ch) + ":fixture"
			r := cc.Request{ThreadID: thread, Now: now, Audience: event.Audience{Channel: ch, ActorID: actor, ThreadID: thread, Private: private}, PrivateMemoryAuthorized: private, Scene: scene.Scene{Channel: ch, ThreadID: thread}, Opportunity: &cc.Opportunity{AddresseeID: actor, Triggers: []cc.Trigger{{EventID: "question", ActorID: actor, Text: query}}}}
			u, err := toolruntime.TemporalAudience(ctx, s, r)
			must(err)
			if u.PersonID != personID || u.IsPrivate != private {
				t.Fatal("受众不一致", ch)
			}
			hits, err := s.RecallExperiences(ctx, u, c.RecallQuery{Query: query, Now: now, PersonID: personID})
			must(err)
			want := private || mode == "shared_all"
			snap, err := compiler.Compile(ctx, r)
			must(err)
			answer := "未知"
			if hasFact(snap, fact) {
				answer = "蓝色"
			}
			t.Logf("%s %s private=%t 原查询 候选=%d 合成回答=%s", mode, ch, private, len(hits), answer)
			if (len(hits) > 0) != want || len(hits) > 0 && hits[0].Experience.ID != "flower" || (answer == "蓝色") != want {
				t.Errorf("召回与快照不一致 %s %s", mode, ch)
			}

			// 反例 1：系统私密内容（ScopeSystem）在 shared_all 与 scheme_c 下均不对普通用户可见。
			sysHits, err := s.RecallExperiences(ctx, u, c.RecallQuery{Query: sysQuery, Now: now})
			must(err)
			if len(sysHits) != 0 || hasFact(snap, sysQuery) {
				t.Errorf("系统私密内容泄漏 %s %s hits=%d", mode, ch, len(sysHits))
			}

			// 反例 2：非授权/陌生身份在三通道下均不得召回目标私有事实或系统私密内容。
			strangerReq := cc.Request{ThreadID: thread, Now: now, Audience: event.Audience{Channel: ch, ActorID: stranger, ThreadID: thread, Private: private}, PrivateMemoryAuthorized: false, Scene: scene.Scene{Channel: ch, ThreadID: thread}, Opportunity: &cc.Opportunity{AddresseeID: stranger, Triggers: []cc.Trigger{{EventID: "q-stranger", ActorID: stranger, Text: query}}}}
			strangerAud, err := toolruntime.TemporalAudience(ctx, s, strangerReq)
			must(err)
			strangerHits, err := s.RecallExperiences(ctx, strangerAud, c.RecallQuery{Query: query, Now: now, PersonID: strangerAud.PersonID})
			must(err)
			strangerSnap, err := compiler.Compile(ctx, strangerReq)
			must(err)
			if len(strangerHits) != 0 || hasFact(strangerSnap, fact) || hasFact(strangerSnap, sysQuery) {
				t.Errorf("非授权身份召回泄漏 %s %s hits=%d", mode, ch, len(strangerHits))
			}
		}

		// 反例 2b：私聊伪造身份（陌生账号冒充目标 personID 且声称允许私聊）物理不可读。
		forgedDM := p.Audience{Account: p.Account{Channel: event.ChannelDM, ExternalUserID: stranger}, PersonID: personID, ThreadID: "dm:fixture", IsPrivate: true, AllowPrivateChannel: true}
		forgedHits, err := s.RecallExperiences(ctx, forgedDM, c.RecallQuery{Query: query, Now: now, PersonID: personID})
		must(err)
		if len(forgedHits) != 0 {
			t.Errorf("私聊伪造身份泄漏 %s hits=%d", mode, len(forgedHits))
		}

		// 反例 3：空线程在 live/comment 保持 ScopePublic，即使 shared_all 也不得读取私有记忆；编译器同样拒绝空线程。
		for _, ch := range []event.Channel{event.ChannelLive, event.ChannelComment} {
			emptyAud := p.Audience{Account: p.Account{Channel: ch, ExternalUserID: actor}, PersonID: personID, ThreadID: "", IsPrivate: false}
			emptyHits, err := s.RecallExperiences(ctx, emptyAud, c.RecallQuery{Query: query, Now: now, PersonID: personID})
			must(err)
			emptyReq := cc.Request{ThreadID: "", Now: now, Audience: event.Audience{Channel: ch, ActorID: actor, ThreadID: "", Private: false}, Scene: scene.Scene{Channel: ch, ThreadID: ""}, Opportunity: &cc.Opportunity{AddresseeID: actor, Triggers: []cc.Trigger{{EventID: "q-empty", ActorID: actor, Text: query}}}}
			if _, err := compiler.Compile(ctx, emptyReq); err == nil {
				t.Errorf("空线程未被编译器拒绝 %s %s", mode, ch)
			}
			if len(emptyHits) != 0 {
				t.Errorf("空线程隐私隔离被绕过 %s %s hits=%d", mode, ch, len(emptyHits))
			}
		}
	}
}
