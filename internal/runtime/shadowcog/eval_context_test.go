package shadowcog

import (
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"context"
	"strings"
	"testing"
)

type evalSource struct{ sample c.EvalSample }

func (s evalSource) EvalSample(context.Context, person.Audience, person.Access, int64) (c.EvalSample, error) {
	return s.sample, nil
}

func TestEvalCausality(t *testing.T) {
	a := person.Access{Scope: event.ScopePublic}
	raw := func(id, body string, seq int64) c.ExperienceEvent {
		return c.ExperienceEvent{ID: id, SourceSeq: seq, SourceEventID: id, Body: body, Access: a, Status: c.Active, SourceType: c.UserClaim, ClaimVeracity: c.UnverifiedClaim, EventAuthenticity: c.RecordedInbound}
	}
	view := func(body string, ids ...string) c.CognitionUnit {
		v := c.CognitionUnit{Projection: c.Projection{ID: body, Body: body, Access: a, Status: c.Active}}
		for _, id := range ids {
			v.EvidenceIDs = append(v.EvidenceIDs, c.Evidence{ID: id})
		}
		return v
	}
	s := evalSource{c.EvalSample{Raw: []c.ExperienceEvent{raw("a", "旧的颜色", 1), raw("b", "纸张", 2), raw("c", "墨水", 3)}, Derived: []c.CognitionUnit{view("颜色情景", "a", "b"), view("重叠摘要", "b", "c")}}}
	compilePair := func() (EvalPair, error) { return CompileEval(t.Context(), s, person.Audience{}, a, 3, "颜色", 16) }
	p, err := compilePair()
	if err != nil || !strings.Contains(p.G0, "旧的颜色") || p.G1 != "颜色情景\n旧的颜色\n墨水\n纸张" || max(cc.EstimateTokens(p.G0), cc.EstimateTokens(p.G1)) > 16 {
		t.Error(p, err)
	}
	// 旧原文的连续词组应优先于新消息里的零散同字，派生超长时继续补原文。
	tight := evalSource{c.EvalSample{Raw: []c.ExperienceEvent{raw("a", "蓝色车票", 1), raw("b", "票在车里", 2)}, Derived: []c.CognitionUnit{view("这是放不下的长摘要", "a")}}}
	pair, err := CompileEval(t.Context(), tight, person.Audience{}, a, 2, "车票", cc.EstimateTokens("蓝色车票"))
	if err != nil || pair.G0 != "蓝色车票" || pair.G1 != pair.G0 {
		t.Fatal(pair, err)
	}
	// 同一证据的压缩摘要丢了站名，另一条摘要仅部分重叠。
	for _, tc := range []struct {
		q, body, other string
		views          []c.CognitionUnit
		budget         int
		want           string
	}{
		{"票价", "票价10", "票价100", []c.CognitionUnit{view("票价100", "a", "b")}, 30, "票价100\n票价10"},
		{"A1", "A1", "A10", []c.CognitionUnit{view("A10", "a", "b")}, 30, "A10\nA1"},
		{"A1", "A1", "BA1", []c.CognitionUnit{view("BA1", "a", "b")}, 30, "BA1\nA1"},
		{"站", "站", "北站", []c.CognitionUnit{view("北站", "a", "b")}, 30, "北站\n站"},
		{"站", "站", "站台", []c.CognitionUnit{view("站台", "a", "b")}, 30, "站台\n站"},
		{"A1", "A1", "普通", []c.CognitionUnit{view("A10，BA1；（A1）", "a")}, 30, "A10，BA1；（A1）\n普通"},
		{"设备放哪", "设备放东侧耳房", "普通", []c.CognitionUnit{view("设备放哪里", "a")}, 30, "设备放哪里\n设备放东侧耳房\n普通"},
		{"设备", "东侧耳房", "普通", []c.CognitionUnit{view("设备存放", "a")}, 30, "设备存放\n普通\n东侧耳房"},
		{"设备", "设备甲", "设备乙", []c.CognitionUnit{view("设备甲", "a", "b")}, 30, "设备甲\n设备乙"},
		{"设备", "设备甲", "设备乙", []c.CognitionUnit{view("设备甲", "b")}, 30, "设备甲\n设备乙\n设备甲"},
		{"设备", "设备  甲", "普通", []c.CognitionUnit{view("说明：设备 甲", "a")}, 30, "说明：设备 甲\n普通"},
		{"站", "北站", "聊天", []c.CognitionUnit{view("天气", "b")}, 1, "北站"},
		{"车票 站", "北站", "车票", []c.CognitionUnit{view("车票", "a", "b")}, 20, "车票\n北站"},
		{"车票 站", "北站", "普通", []c.CognitionUnit{view("车票", "a"), view("站名", "a", "b")}, 20, "车票\n站名\n北站\n普通"},
		{"车票", "车票", "普通", []c.CognitionUnit{view("车票这段太长", "a")}, 1, "车票"},
		{"站", "北站", "聊天", []c.CognitionUnit{view("晴朗", "a")}, 20, "北站\n聊天"},
	} {
		src := evalSource{c.EvalSample{Raw: []c.ExperienceEvent{raw("a", tc.body, 1), raw("b", tc.other, 2)}, Derived: tc.views}}
		got, err := CompileEval(t.Context(), src, person.Audience{}, a, 2, tc.q, tc.budget)
		if err != nil || got.G1 != tc.want {
			t.Errorf("%q want %q: %v", got.G1, tc.want, err)
		}
	}
	for _, body := range []string{"未来更正", "未来偏好"} {
		s.sample.Raw = append(s.sample.Raw, raw("future", body, 4))
		if _, err = compilePair(); err == nil {
			t.Fatal("未来经历进入早期探针")
		}
		s.sample.Raw = s.sample.Raw[:3]
	}
	s.sample.Derived = append(s.sample.Derived, view("未来认知", "a", "future"))
	if _, err = compilePair(); err == nil {
		t.Fatal("跨界派生认知")
	}
}
