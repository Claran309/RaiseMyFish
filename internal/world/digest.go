package world

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"time"
)

// canonicalEvidencePayload 定义用于计算 EvidenceDigest 的规范化载荷。
// 采用结构化 JSON 编码避免分隔符注入碰撞，并对 ObjectiveFacts 进行确定性排序与时间 UTC 归一化。
type canonicalEvidencePayload struct {
	ObjectiveFacts []ObservedFact `json:"objective_facts"`
	SourceURI      string         `json:"source_uri"`
	ObservedAt     string         `json:"observed_at"`
}

// ComputeEvidenceDigest 计算规范化客观证据的确定性 SHA-256 十六进制摘要。
//
// 规范化规则：
//  1. 复制并按 (Key, TrustLevel, Value) 字典序稳定排序 ObjectiveFacts（不修改调用方切片）；
//     nil 与空切片均归一化为空数组，确保摘要一致。
//  2. ObservedAt 统一转换至 UTC 并按 RFC3339Nano 序列化，消除时区与单调时钟差异。
//  3. 关闭 HTML 转义进行确定性 JSON 编码后计算小写十六进制 SHA-256。
func ComputeEvidenceDigest(facts []ObservedFact, sourceURI string, observedAt time.Time) string {
	canonicalFacts := make([]ObservedFact, len(facts))
	copy(canonicalFacts, facts)
	slices.SortFunc(canonicalFacts, func(a, b ObservedFact) int {
		if c := cmp.Compare(a.Key, b.Key); c != 0 {
			return c
		}
		if c := cmp.Compare(a.TrustLevel, b.TrustLevel); c != 0 {
			return c
		}
		return cmp.Compare(a.Value, b.Value)
	})

	payload := canonicalEvidencePayload{
		ObjectiveFacts: canonicalFacts,
		SourceURI:      sourceURI,
		ObservedAt:     observedAt.UTC().Format(time.RFC3339Nano),
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	// canonicalEvidencePayload 仅包含字符串与字符串字段结构体切片，Marshal 不会失败。
	_ = enc.Encode(payload)

	// 去掉 json.Encoder 追加的末尾换行，保证纯 JSON 字节序列。
	raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ComputeEvidenceDigest 基于当前 WorldObservation 字段计算期望摘要。
func (o WorldObservation) ComputeEvidenceDigest() string {
	return ComputeEvidenceDigest(o.ObjectiveFacts, o.SourceURI, o.ObservedAt)
}

// VerifyEvidenceDigest 校验 WorldObservation.EvidenceDigest 是否与规范摘要一致。
func (o WorldObservation) VerifyEvidenceDigest() bool {
	if o.EvidenceDigest == "" {
		return false
	}
	return o.EvidenceDigest == o.ComputeEvidenceDigest()
}

// CollectUntrustedFields 收集所有非 harness_verified 事实的去重排序键名（默认 fail-closed）。
func CollectUntrustedFields(facts []ObservedFact) []string {
	var keys []string
	seen := make(map[string]struct{})
	for _, f := range facts {
		if f.TrustLevel == TrustHarnessVerified {
			continue
		}
		if _, exists := seen[f.Key]; exists {
			continue
		}
		seen[f.Key] = struct{}{}
		keys = append(keys, f.Key)
	}
	slices.Sort(keys)
	return keys
}
