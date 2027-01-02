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
	now := time.Now().UTC().Truncate(time.Microsecond)
	ctx := pg.WithSimNow(t.Context(), now)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	const actor = "fixture"
	const query = "山茶海棠"
	const fact = "山茶海棠蓝色"
	var personID string
	for _, ch := range []event.Channel{event.ChannelDM, event.ChannelLive, event.ChannelComment} {
		a := p.Account{Channel: ch, ExternalUserID: actor}
		v, err := s.ResolveOrCreate(ctx, a)
		must(err)
		if personID == "" {
			personID = v.PersonID
		}
		_, err = s.Bind(ctx, p.Change{Account: a, Version: v.Version, Operator: p.OwnerID, At: now, Reason: "合成绑定"}, personID, ch == event.ChannelDM)
		must(err)
	}
	_, err := s.IngestExperience(ctx, c.ExperienceIngestInput{ID: "flower", SourceEventID: "seed", SourceSeq: 1, Original: p.Account{Channel: event.ChannelDM, ExternalUserID: actor}, OccurredAt: now.Add(-time.Minute), Access: p.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: personID}, IngestSource: c.IngestInboundEvent, Body: fact})
	must(err)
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
			msgs, _ := snap.PromptPlan.BuildMessages("", "")
			answer := "未知"
			for _, msg := range msgs {
				if strings.Contains(msg.Content, fact) {
					answer = "蓝色"
				}
			}
			t.Logf("%s %s private=%t 原查询 候选=%d 合成回答=%s", mode, ch, private, len(hits), answer)
			if (len(hits) > 0) != want || len(hits) > 0 && hits[0].Experience.ID != "flower" || (answer == "蓝色") != want {
				t.Errorf("召回与快照不一致 %s %s", mode, ch)
			}
		}
	}
}
