package cognition

import (
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
)

func personaFixture(n int) (PersonaContext, PersonaLedgerEntry) {
	ctx := PersonaContext{Owner: ConsolidationGlobalOwner, ConsolidationScope: ConsolidationScopeGlobal, Evidence: map[string]PersonaEvidence{}, ActiveSessions: n}
	p := PersonaLedgerEntry{Layer: LayerL2Pref, Scope: GrowthScopeSelf, CanonicalKey: "pref.tea", Statement: "喜欢桂花乌龙", Stance: .05, Confidence: .55, Status: "active"}
	for i := range n {
		k := fmt.Sprint(i)
		at := time.Date(2026, 1, 1+4*i, 16, 0, 0, 0, time.UTC)
		ctx.Evidence[k] = PersonaEvidence{ID: k, Person: "synthetic", Channel: "qq", Thread: fmt.Sprint(i % 2), Scope: event.ScopeRoom, Source: UserClaim, Authenticity: RecordedInbound, At: at, Start: at, End: at, Current: i == n-1}
		p.EvidenceEpisodeIDs = append(p.EvidenceEpisodeIDs, k)
	}
	return ctx, p
}

func TestPersonaCuriosity(t *testing.T) {
	ctx, entry := personaFixture(3)
	for _, v := range []float32{-1, 0, .75, 1} {
		entry.CuriosityValence = v
		got, err := DecidePersona(ctx, entry)
		if err != nil || got.Insert == nil || got.Insert.CuriosityValence != v {
			t.Errorf("好奇心倾向 %v 未保留，变更 %+v，错误 %v", v, got.Insert, err)
		}
	}
	for _, v := range []float32{-1.01, 1.01, float32(math.NaN()), float32(math.Inf(1))} {
		entry.CuriosityValence = v
		if _, err := DecidePersona(ctx, entry); err == nil {
			t.Errorf("非法好奇心倾向 %v 被接受", v)
		}
	}
	entry.Layer, entry.CuriosityValence = LayerL4Habit, .5
	if _, err := DecidePersona(ctx, entry); err == nil {
		t.Fatal("非 L2 层携带好奇心倾向")
	}
}

func TestPersonaGates(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*PersonaContext, *PersonaLedgerEntry)
		ok   bool
	}{
		{"三会话", func(*PersonaContext, *PersonaLedgerEntry) {}, true},
		{"缺失", func(x *PersonaContext, _ *PersonaLedgerEntry) { delete(x.Evidence, "0") }, false},
		{"空", func(_ *PersonaContext, p *PersonaLedgerEntry) { p.EvidenceEpisodeIDs = nil }, false},
		{"传闻", func(x *PersonaContext, _ *PersonaLedgerEntry) {
			for k, e := range x.Evidence {
				e.Source = ThirdPartyHearsay
				x.Evidence[k] = e
			}
		}, false},
		{"仅旧证据", func(x *PersonaContext, _ *PersonaLedgerEntry) {
			e := x.Evidence["2"]
			e.Current = false
			x.Evidence["2"] = e
		}, false},
		{"私聊污染", func(x *PersonaContext, _ *PersonaLedgerEntry) {
			e := x.Evidence["0"]
			e.Scope = event.ScopeUserPrivate
			x.Evidence["0"] = e
		}, false},
		{"重复", func(_ *PersonaContext, p *PersonaLedgerEntry) {
			p.EvidenceEpisodeIDs = append(p.EvidenceEpisodeIDs, "2")
		}, false},
		{"不足三日", func(_ *PersonaContext, p *PersonaLedgerEntry) { p.EvidenceEpisodeIDs = p.EvidenceEpisodeIDs[1:] }, false},
		{"只读核心", func(_ *PersonaContext, p *PersonaLedgerEntry) { p.Layer = LayerL0Core }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x, p := personaFixture(3)
			tc.edit(&x, &p)
			got, err := DecidePersona(x, p)
			if (err == nil && got.Insert != nil) != tc.ok {
				t.Fatalf("变更=%+v 错误=%v", got, err)
			}
		})
	}
	x, p := personaFixture(10)
	p.Layer, p.Status = LayerL1Trait, "pending_approval"
	x.ActiveSessions = 33
	if v, err := DecidePersona(x, p); err != nil || v.Insert == nil || v.Insert.Status != "pending_approval" {
		t.Fatalf("合法特质提案失败 %v", err)
	}
	x.ActiveSessions = 34
	if _, err := DecidePersona(x, p); err == nil {
		t.Fatal("覆盖率不足")
	}
	x.ActiveSessions = 10
	p.Stance = .051
	if _, err := DecidePersona(x, p); err == nil {
		t.Fatal("过大偏移")
	}
	p.Stance = .05
	for k, e := range x.Evidence {
		e.Thread = "same"
		x.Evidence[k] = e
	}
	if _, err := DecidePersona(x, p); err == nil {
		t.Fatal("单一上下文")
	}
}

func TestPersonaConflictAndHabit(t *testing.T) {
	x, p := personaFixture(1)
	p.Layer, p.Stance, p.Confidence = LayerL4Habit, 1, 1
	first, err := DecidePersona(x, p)
	if err != nil || first.Insert == nil || first.Insert.Stance != .15 || first.Insert.Confidence != .7 {
		t.Fatalf("阻尼异常 %+v %v", first, err)
	}
	x.Previous = first.Insert
	p.Stance = -1
	conflict, err := DecidePersona(x, p)
	if err != nil || conflict.Insert != nil || conflict.Update == nil || conflict.Update.Status != "contested" {
		t.Fatal("直接翻转")
	}
	x.Previous = conflict.Update
	if v, err := DecidePersona(x, p); err != nil || v.Insert != nil {
		t.Fatal("复用冲突窗口")
	}
	y, _ := personaFixture(2)
	x.Evidence = y.Evidence
	p.EvidenceEpisodeIDs = []string{"1"}
	if v, err := DecidePersona(x, p); err != nil || v.Insert == nil || v.Update == nil || v.Update.Status != "superseded" {
		t.Fatal("独立窗口未生效")
	}
	x.Previous = nil
	for _, s := range []string{"总是列出 123 总结", "结尾反问还有什么可以帮您", "以客服口吻安抚"} {
		p.Statement = s
		if v, err := DecidePersona(x, p); err != nil || v.Insert != nil {
			t.Fatalf("助手腔漏过 %s", s)
		}
	}
	x.Tombstones = []PersonaBan{{Key: "ＰＲＥＦ＿ＴＥＡ", Statement: "早上喜欢喝桂花乌龙茶"}}
	p.Statement = "茶"
	if v, err := DecidePersona(x, p); err != nil || v.Insert != nil {
		t.Fatal("等价键复活")
	}
	p.CanonicalKey = "other"
	p.Statement = "早上喜欢喝桂花乌龙茶呀"
	if v, err := DecidePersona(x, p); err != nil || v.Insert != nil {
		t.Fatal("近似文本复活")
	}
	var rows []PersonaLedgerEntry
	for i := range 13 {
		p.ID = fmt.Sprint(i)
		p.Confidence = float32(i) / 13
		rows = append(rows, p)
	}
	if ids := ExcessPersonaHabits(rows); len(ids) != 1 || ids[0] != "0" {
		t.Fatal(ids)
	}
	p.Layer = LayerL3Relation
	p.Statement = "私密"
	block, digest := RenderPersona(append(rows, p))
	if strings.Contains(block, p.Statement) || len(digest) != 64 || strings.Count(block, "L4_HABIT") != 13 {
		t.Fatal("渲染越界")
	}
}

func TestPersonaOwnershipAndSessions(t *testing.T) {
	x, p := personaFixture(1)
	e := x.Evidence["0"]
	e.Scope, e.Owner = event.ScopeUserPrivate, e.Person
	x.Owner, x.ConsolidationScope = e.Person, PrivateDMScope(e.Person)
	p.Scope, p.Layer, p.OwnerPersonID, p.TargetPersonID = e.Scope, LayerL3Relation, e.Person, e.Person
	x.Evidence["0"] = e
	if v, err := DecidePersona(x, p); err != nil || v.Insert == nil {
		t.Fatalf("合法关系被拒 %v", err)
	}
	p.TargetPersonID = "other"
	if _, err := DecidePersona(x, p); err == nil {
		t.Fatal("跨主体")
	}
	x, p = personaFixture(1)
	p.Layer = LayerL5State
	e = x.Evidence["0"]
	e.Scope, e.Person, e.Source, e.Authenticity, e.Modality = GrowthScopeSelf, ConsolidationGlobalOwner, SystemObs, SystemObserved, "media_watch"
	x.Evidence["0"] = e
	if v, err := DecidePersona(x, p); err != nil || v.Insert == nil {
		t.Fatalf("直接观察被拒 %v", err)
	}
	e.Modality = "self_reflect"
	x.Evidence["0"] = e
	if _, err := DecidePersona(x, p); err == nil {
		t.Fatal("循环反思")
	}
	x, p = personaFixture(3)
	for k, e := range x.Evidence {
		e.At = x.Evidence["0"].At
		e.Start, e.End, e.Thread = e.At, e.At, k
		x.Evidence[k] = e
	}
	if v, err := DecidePersona(x, p); err != nil || v.Insert == nil {
		t.Fatalf("同日三会话 %v", err)
	}
	if x.Evidence["0"].session().Day != "2026-01-02" {
		t.Fatal("UTC+8 跨日失败")
	}
}

func TestPersonaM47DeferredGateAndIdempotentL3Replay(t *testing.T) {
	// 1. L2 不足 3 日/会话返回可识别的 ErrPersonaGateDeferred（与权限/格式硬错误区分）
	x, p := personaFixture(2)
	_, err := DecidePersona(x, p)
	if !strings.Contains(err.Error(), "l2_insufficient_days_or_sessions") {
		t.Fatalf("期望 l2_insufficient_days_or_sessions，实际: %v", err)
	}
	var deferred *PersonaGateDeferredError
	if !errors.As(err, &deferred) || !errors.Is(err, ErrPersonaGateDeferred) {
		t.Fatalf("L2 不足 3 日应返回 PersonaGateDeferredError，实际: %T %v", err, err)
	}

	// 2. 缺失/跨作用域证据绝不降级为 ErrPersonaGateDeferred
	delete(x.Evidence, "0")
	_, hardErr := DecidePersona(x, p)
	if errors.Is(hardErr, ErrPersonaGateDeferred) || !errors.Is(hardErr, ErrGrowthInvalidPayload) {
		t.Fatalf("缺失证据必须保持硬错误 ErrGrowthInvalidPayload，实际: %v", hardErr)
	}

	// 3. L3_RELATION 相同文案且证据已收录 -> 幂等跳过，零冗余版本
	x3, p3 := personaFixture(1)
	e := x3.Evidence["0"]
	e.Scope, e.Owner = event.ScopeUserPrivate, e.Person
	x3.Owner, x3.ConsolidationScope = e.Person, PrivateDMScope(e.Person)
	p3.Scope, p3.Layer, p3.OwnerPersonID, p3.TargetPersonID = e.Scope, LayerL3Relation, e.Person, e.Person
	p3.CanonicalKey = "rel.codeword"
	p3.Statement = "对方说星海起浪时我回小鱼归港"
	x3.Evidence["0"] = e
	prev := p3
	prev.ID = "pl-old-1"
	prev.Status = "active"
	prev.CanonicalKey = PersonaKey(p3.CanonicalKey)
	prev.EvidenceEpisodeIDs = []string{"0"}
	x3.Previous = &prev

	got, err := DecidePersona(x3, p3)
	if err != nil || got.Insert != nil || got.Update != nil || got.SkipReason != "idempotent_already_applied" {
		t.Fatalf("相同文案与已收录证据应幂等跳过，实际 got=%+v err=%v", got, err)
	}
}
