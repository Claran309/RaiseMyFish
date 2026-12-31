package obs

import (
	"encoding/json"
	"testing"
	"time"
)

func TestW1Billing(t *testing.T) {
	var cat PricingCatalog
	if err := json.Unmarshal([]byte(`{"prices":[{"model":"bocha","per_call":0.036},{"model":"deepseek-chat","peak_multiplier":2,"input_per_1m":1}]}`), &cat); err != nil {
		t.Fatal(err)
	}
	s := NewUsageSummary()
	s.Total.Calls = 1
	s.ByModel["bocha"] = UsageBucket{Calls: 1, OKCalls: 1}
	if e := EstimateCost(s, cat); e.TotalCost != 0.036 || e.Status != "estimated" {
		t.Fatal(e)
	}
}
func TestW1Peak(t *testing.T) {
	for _, hour := range []int{8, 9, 11, 12, 13, 14, 17, 18} {
		at := time.Date(2026, 12, 21, hour-8, 0, 0, 0, time.UTC)
		if BeijingPeak(at) != (hour == 9 || hour == 11 || hour == 14 || hour == 17) || BeijingPeak(at.Add(-24*time.Hour)) {
			t.Fatal(hour)
		}
	}
	s := NewUsageSummary()
	b := UsageBucket{Calls: 2, PromptKnownCalls: 2, UncachedPromptTokens: 2000000, CachedPromptTokens: 2000000, CompletionTokens: 2000000}
	s.Total = b
	s.ByModel["m"] = b
	s.PeakByModel["m"] = UsageBucket{UncachedPromptTokens: 1000000, CachedPromptTokens: 1000000, CompletionTokens: 1000000}
	rate := .02
	for multiplier, want := range map[float64]float64{0: 10.04, 2: 15.06} {
		e := EstimateCost(s, PricingCatalog{Prices: []ModelPrice{{Model: "m", PeakMultiplier: multiplier, InputPer1M: 1, CachedInputPer1M: &rate, OutputPer1M: 4}}})
		if e.TotalCost != want {
			t.Fatal(e)
		}
	}
}
