package postgres_test

import (
	"RaiseMyFish/internal/obs"
	"testing"
	"time"
)

func TestPG17UsagePeak(t *testing.T) {
	db, _ := openSingleConnIsolatedPGForRLS(t)
	n, zero := 1000000, 0
	for _, hour := range []int{9, 12, 14, 18} {
		if ok, err := db.Usage.RecordUsage(t.Context(), obs.LLMUsageRecord{Model: "deepseek-chat", Purpose: "gate_fast", OK: true, PromptTokens: &n, CompletionTokens: &zero, CreatedAt: time.Date(2026, 12, 21, hour-8, 0, 0, 0, time.UTC)}); err != nil || !ok {
			t.Fatal(err)
		}
	}
	s, err := db.Usage.SummarizeUsage(t.Context(), obs.UsageQuery{})
	if err != nil {
		t.Fatal(err)
	}
	e := obs.EstimateCost(s, obs.PricingCatalog{Prices: []obs.ModelPrice{{Model: "deepseek-chat", InputPer1M: 1, PeakMultiplier: 2}}})
	if e.TotalCost != 6 || s.Total.Calls != 4 {
		t.Fatal(e, s)
	}
}
