package shadowcog

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"RaiseMyFish/internal/config"
	c "RaiseMyFish/internal/core/cognition"
	cc "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"RaiseMyFish/internal/obs"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

func TestCompareWindow(t *testing.T) {
	x := c.Projection{Body: "甲乙 ab", EvidenceIDs: []c.Evidence{{ID: "A"}}}
	y := c.Projection{Body: "乙", EvidenceIDs: []c.Evidence{{ID: "B"}}}
	z := c.Projection{Body: "不能拆分的摘要", EvidenceIDs: []c.Evidence{{ID: "A"}, {ID: "B"}}}
	n, m := cc.EstimateTokens(x.Body), cc.EstimateTokens(y.Body)
	got := compile([]c.Projection{x, x}, []c.Projection{z, y}, n+m)
	if got.Main != n || got.Drill != m || got.Saved != n+cc.EstimateTokens(z.Body) || got.Truncated != 0 {
		t.Fatal(got)
	}
	if compile([]c.Projection{x}, nil, n-1).Truncated != 1 {
		t.Fatal("未截断")
	}
	var w Consumer
	if empty := w.Compare(); empty.Count != 0 || empty.P50 != nil || empty.P95 != nil {
		t.Fatal(empty)
	}
	for i := 1; i <= 201; i++ {
		w.samples.add(got, time.Duration(i)*time.Millisecond)
	}
	if v := w.Compare(); v.Count != 200 || *v.P50 != 101 || *v.P95 != 191 {
		t.Fatal(v)
	}
}

type leakFixture struct {
	Store
	marker string
}

func (f leakFixture) Views(context.Context, person.Audience, bool, int) ([]c.Projection, error) {
	return []c.Projection{{Body: f.marker, EvidenceIDs: []c.Evidence{{ID: f.marker}}}}, nil
}
func (f leakFixture) Watermark(context.Context) (c.WatermarkState, error) {
	return c.WatermarkState{}, errors.New(f.marker)
}

func TestPrivacyLogMetrics(t *testing.T) {
	for _, scope := range []event.Scope{event.ScopePublic, event.ScopeRoom, event.ScopeUserPrivate, event.ScopeSystem} {
		marker := string(scope) + "-synthetic-sensitive"
		metrics := obs.NewMetrics(200)
		core, logs := observer.New(zap.WarnLevel)
		w := New(leakFixture{marker: marker}, config.Default().ShadowMemory, metrics, zap.New(core))
		w.sample(t.Context(), person.Audience{Account: person.Account{ExternalUserID: marker}}, true)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		w.Run(ctx)
		cancel()
		snap := metrics.Snapshot()
		if logs.Len() == 0 || len(snap.Latency) != 1 || snap.Latency["shadow_compare"].N != 1 {
			t.Fatal("缺少样本")
		}
		raw, err := json.Marshal([]any{logs.All(), snap, w.Status(), w.Compare()})
		if err != nil || strings.Contains(string(raw), marker) {
			t.Fatal("泄漏", scope)
		}
	}
}
