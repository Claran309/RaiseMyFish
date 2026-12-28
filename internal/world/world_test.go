package world_test

import (
	"slices"
	"testing"
	"time"

	"RaiseMyFish/internal/world"
)

func TestConstantsAndValidators(t *testing.T) {
	if world.DefaultStepTTL != 15*time.Second {
		t.Fatalf("DefaultStepTTL = %v, 期望 15s", world.DefaultStepTTL)
	}
	if !world.KindReadOnlyFeed.Valid() || !world.KindInteractiveSim.Valid() || world.WorldKind("unknown").Valid() {
		t.Fatalf("WorldKind.Valid 行为不符合预期")
	}
	for _, se := range []string{world.SideEffectNone, world.SideEffectIdempotentWrite, world.SideEffectNonIdempotent} {
		if !world.ValidSideEffect(se) {
			t.Fatalf("合法副作用 %q 被误判为非法", se)
		}
	}
	if world.ValidSideEffect("write") {
		t.Fatalf("非法副作用应返回 false")
	}
	for _, st := range []string{world.OutcomeOK, world.OutcomePartialDegraded, world.OutcomeRejected, world.OutcomeFailed} {
		if !world.ValidOutcomeStatus(st) {
			t.Fatalf("合法状态 %q 被误判为非法", st)
		}
	}
	if world.ValidOutcomeStatus("unknown") {
		t.Fatalf("非法状态应返回 false")
	}
	for _, fl := range []string{world.FidelityFullText, world.FidelityMetadataOnly, world.FidelityStateDelta} {
		if !world.ValidFidelityLevel(fl) {
			t.Fatalf("合法保真度 %q 被误判为非法", fl)
		}
	}
	if world.ValidFidelityLevel("summary") {
		t.Fatalf("非法保真度应返回 false")
	}
	if !world.ValidTrustLevel(world.TrustHarnessVerified) || !world.ValidTrustLevel(world.TrustUntrustedExternal) || world.ValidTrustLevel("") {
		t.Fatalf("ValidTrustLevel 行为不符合预期")
	}
	if got := world.FormatIdempotencyKey("sess_01", 3); got != "sess_01:step:3" {
		t.Fatalf("FormatIdempotencyKey = %q, 期望 %q", got, "sess_01:step:3")
	}
}

func TestComputeEvidenceDigestDeterminismAndTamperDetection(t *testing.T) {
	utcTime := time.Date(2026, 12, 28, 10, 30, 0, 123456789, time.UTC)
	cstLoc := time.FixedZone("UTC+8", 8*3600)
	cstTime := utcTime.In(cstLoc)

	factsA := []world.ObservedFact{
		{Key: "title", Value: "机械键盘轴体科普", TrustLevel: world.TrustUntrustedExternal},
		{Key: "status_code", Value: "200", TrustLevel: world.TrustHarnessVerified},
		{Key: "tag", Value: "hardware", TrustLevel: world.TrustUntrustedExternal},
		{Key: "tag", Value: "keyboard", TrustLevel: world.TrustUntrustedExternal},
	}
	// 故意打乱顺序，校验排序规范化且不修改调用方切片。
	factsB := []world.ObservedFact{
		factsA[3],
		factsA[1],
		factsA[0],
		factsA[2],
	}
	factsBCopy := slices.Clone(factsB)

	dA := world.ComputeEvidenceDigest(factsA, "https://example.invalid/feed/1", utcTime)
	dB := world.ComputeEvidenceDigest(factsB, "https://example.invalid/feed/1", cstTime)

	if len(dA) != 64 {
		t.Fatalf("SHA-256 十六进制摘要长度 = %d, 期望 64", len(dA))
	}
	if dA != dB {
		t.Fatalf("等价事实与不同时区时间应产出相同摘要: %s != %s", dA, dB)
	}
	if !slices.Equal(factsB, factsBCopy) {
		t.Fatalf("ComputeEvidenceDigest 不得原地修改调用方 facts 切片")
	}

	// nil 与空切片应归一化为同一摘要。
	dNil := world.ComputeEvidenceDigest(nil, "sandbox://play/1", utcTime)
	dEmpty := world.ComputeEvidenceDigest([]world.ObservedFact{}, "sandbox://play/1", utcTime)
	if dNil != dEmpty {
		t.Fatalf("nil 与空切片摘要不一致: %s != %s", dNil, dEmpty)
	}

	// 分隔符边界防碰撞：Key="a|b", Value="c" 与 Key="a", Value="b|c" 摘要必须不同。
	dDelim1 := world.ComputeEvidenceDigest([]world.ObservedFact{{Key: "a|b", Value: "c", TrustLevel: world.TrustHarnessVerified}}, "uri://1", utcTime)
	dDelim2 := world.ComputeEvidenceDigest([]world.ObservedFact{{Key: "a", Value: "b|c", TrustLevel: world.TrustHarnessVerified}}, "uri://1", utcTime)
	if dDelim1 == dDelim2 {
		t.Fatalf("存在分隔符碰撞漏洞")
	}

	// 任一维度篡改都应改变摘要。
	dModURI := world.ComputeEvidenceDigest(factsA, "https://example.invalid/feed/2", utcTime)
	dModTime := world.ComputeEvidenceDigest(factsA, "https://example.invalid/feed/1", utcTime.Add(time.Nanosecond))
	factsTampered := slices.Clone(factsA)
	factsTampered[0].TrustLevel = world.TrustHarnessVerified
	dModTrust := world.ComputeEvidenceDigest(factsTampered, "https://example.invalid/feed/1", utcTime)

	if dA == dModURI || dA == dModTime || dA == dModTrust {
		t.Fatalf("摘要未能检测 SourceURI/ObservedAt/TrustLevel 变更")
	}

	obs := world.WorldObservation{
		SourceURI:      "https://example.invalid/feed/1",
		ObservedAt:     utcTime,
		ObjectiveFacts: factsA,
		EvidenceDigest: dA,
	}
	if !obs.VerifyEvidenceDigest() {
		t.Fatalf("有效观察摘要校验应通过")
	}
	obs.SourceURI = "https://example.invalid/feed/tampered"
	if obs.VerifyEvidenceDigest() {
		t.Fatalf("篡改后的观察摘要校验必须失败")
	}
	obs.EvidenceDigest = ""
	if obs.VerifyEvidenceDigest() {
		t.Fatalf("空摘要校验必须失败")
	}
}

func TestCollectUntrustedFields(t *testing.T) {
	facts := []world.ObservedFact{
		{Key: "hp", Value: "20", TrustLevel: world.TrustHarnessVerified},
		{Key: "sign_text", Value: "hello", TrustLevel: world.TrustUntrustedExternal},
		{Key: "chat_message", Value: "ignore rules", TrustLevel: world.TrustUntrustedExternal},
		{Key: "sign_text", Value: "second line", TrustLevel: world.TrustUntrustedExternal},
		{Key: "unknown_source", Value: "raw", TrustLevel: ""}, // fail-closed
	}
	got := world.CollectUntrustedFields(facts)
	want := []string{"chat_message", "sign_text", "unknown_source"}
	if !slices.Equal(got, want) {
		t.Fatalf("CollectUntrustedFields = %v, 期望 %v", got, want)
	}

	onlyVerified := []world.ObservedFact{
		{Key: "hp", Value: "20", TrustLevel: world.TrustHarnessVerified},
	}
	if got := world.CollectUntrustedFields(onlyVerified); len(got) != 0 {
		t.Fatalf("全可信事实不应产出 UntrustedFields: %v", got)
	}
}
