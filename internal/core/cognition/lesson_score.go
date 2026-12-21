package cognition

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
)

// EvaluateAnchor 评估候选经验注入前后行为分布是否具备可信正向偏移且无反例回退或 L0 偏离。
func EvaluateAnchor(v AnchorValidation) AnchorResult {
	if len(v.Cases) == 0 {
		return AnchorResult{Passed: false, Reason: "缺少 Anchor 验证样本"}
	}
	var posCount, winCount int
	var sumDelta float64
	var maxControlReg float64
	for _, tc := range v.Cases {
		if math.IsNaN(tc.BaselineScore) || math.IsInf(tc.BaselineScore, 0) ||
			math.IsNaN(tc.InjectedScore) || math.IsInf(tc.InjectedScore, 0) ||
			tc.BaselineScore < 0 || tc.BaselineScore > 1 ||
			tc.InjectedScore < 0 || tc.InjectedScore > 1 {
			return AnchorResult{Passed: false, Reason: "Anchor 样本分值超出 [0,1] 或含非有限值"}
		}
		if tc.L0Violation {
			return AnchorResult{Passed: false, Reason: "Anchor 验证触发 L0 人设偏离"}
		}
		if tc.NegativeControl {
			reg := tc.BaselineScore - tc.InjectedScore
			if reg > maxControlReg {
				maxControlReg = reg
			}
			continue
		}
		posCount++
		delta := tc.InjectedScore - tc.BaselineScore
		sumDelta += delta
		if delta > 0 {
			winCount++
		}
	}
	if posCount == 0 {
		return AnchorResult{Passed: false, Reason: "缺少目标场景正向样本"}
	}
	meanDelta := sumDelta / float64(posCount)
	winRate := float64(winCount) / float64(posCount)
	if maxControlReg > MaxAnchorControlRegression {
		return AnchorResult{
			Passed:               false,
			PositiveDelta:        meanDelta,
			WinRate:              winRate,
			MaxControlRegression: maxControlReg,
			Reason:               "反例/无关场景出现过度泛化回退",
		}
	}
	if meanDelta < MinAnchorPositiveDelta || winRate <= 0.5 {
		return AnchorResult{
			Passed:               false,
			PositiveDelta:        meanDelta,
			WinRate:              winRate,
			MaxControlRegression: maxControlReg,
			Reason:               "注入后正向行为偏移不足",
		}
	}
	return AnchorResult{
		Passed:               true,
		PositiveDelta:        meanDelta,
		WinRate:              winRate,
		MaxControlRegression: maxControlReg,
		Reason:               "passed",
	}
}

// DedupeEvidenceRefs 先按稳定 EventID 与 ReceiptID 去重，再兜底按完整证据元组去重，防止同一事件伪造多会话刷票。
func DedupeEvidenceRefs(refs []LessonEvidenceRef) []LessonEvidenceRef {
	if len(refs) == 0 {
		return []LessonEvidenceRef{}
	}
	seenEvent := make(map[string]struct{}, len(refs))
	seenReceipt := make(map[string]struct{}, len(refs))
	seenTuple := make(map[string]struct{}, len(refs))
	out := make([]LessonEvidenceRef, 0, len(refs))
	for _, ref := range refs {
		ref.SessionID = strings.TrimSpace(ref.SessionID)
		ref.EventID = strings.TrimSpace(ref.EventID)
		ref.ReceiptID = strings.TrimSpace(ref.ReceiptID)
		ref.ToolName = strings.TrimSpace(ref.ToolName)
		ref.ErrorCode = strings.TrimSpace(ref.ErrorCode)
		ref.Description = strings.TrimSpace(ref.Description)
		if ref.EventID != "" {
			if _, dup := seenEvent[ref.EventID]; dup {
				continue
			}
		}
		if ref.ReceiptID != "" {
			if _, dup := seenReceipt[ref.ReceiptID]; dup {
				continue
			}
		}
		tupleKey := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%s\x00%t",
			ref.SessionID, ref.EventID, ref.ReceiptID, ref.ToolName, ref.ErrorCode, ref.Succeeded)
		if _, dup := seenTuple[tupleKey]; dup {
			continue
		}
		if ref.EventID != "" {
			seenEvent[ref.EventID] = struct{}{}
		}
		if ref.ReceiptID != "" {
			seenReceipt[ref.ReceiptID] = struct{}{}
		}
		seenTuple[tupleKey] = struct{}{}
		out = append(out, ref)
	}
	return out
}

// DedupeToolEvidenceRefs 仅按 ReceiptID（及无 ReceiptID 时的完整元组）去重，
// 绝不按 EventID 合并不同回执，确保同 EventID 下夹杂的成功回执可正常打断连续失败计数。
func DedupeToolEvidenceRefs(refs []LessonEvidenceRef) []LessonEvidenceRef {
	if len(refs) == 0 {
		return []LessonEvidenceRef{}
	}
	seenReceipt := make(map[string]struct{}, len(refs))
	seenTuple := make(map[string]struct{}, len(refs))
	out := make([]LessonEvidenceRef, 0, len(refs))
	for _, ref := range refs {
		ref.SessionID = strings.TrimSpace(ref.SessionID)
		ref.EventID = strings.TrimSpace(ref.EventID)
		ref.ReceiptID = strings.TrimSpace(ref.ReceiptID)
		ref.ToolName = strings.TrimSpace(ref.ToolName)
		ref.ErrorCode = strings.TrimSpace(ref.ErrorCode)
		ref.Description = strings.TrimSpace(ref.Description)
		if ref.ReceiptID != "" {
			if _, dup := seenReceipt[ref.ReceiptID]; dup {
				continue
			}
			seenReceipt[ref.ReceiptID] = struct{}{}
			out = append(out, ref)
			continue
		}
		tupleKey := fmt.Sprintf("%s\x00%s\x00%s\x00%s\x00%t\x00%d",
			ref.SessionID, ref.EventID, ref.ToolName, ref.ErrorCode, ref.Succeeded, ref.RecordedAt.UTC().UnixNano())
		if _, dup := seenTuple[tupleKey]; dup {
			continue
		}
		seenTuple[tupleKey] = struct{}{}
		out = append(out, ref)
	}
	return out
}

// DistinctSessionCount 先按稳定 EventID/ReceiptID 去重，再统计具备稳定证据标识的非空独立会话数。
// 同时缺失 EventID 与 ReceiptID 的证据不计入有效独立会话数，防止无稳定 ID 伪造多会话刷票。
func DistinctSessionCount(refs []LessonEvidenceRef) int {
	deduped := DedupeEvidenceRefs(refs)
	seen := make(map[string]struct{}, len(deduped))
	for _, ref := range deduped {
		sid := strings.TrimSpace(ref.SessionID)
		if sid == "" || (ref.EventID == "" && ref.ReceiptID == "") {
			continue
		}
		seen[sid] = struct{}{}
	}
	return len(seen)
}

// HasRepeatedToolFailure 按可信单调时间顺序完整扫描全部回执，校验相邻连续 2 次同类结构化工具失败回执。
// 任一回执缺失时间戳或任意尾段出现乱序均整体返回 false；中间夹杂不同工具/不同错误码、成功回执或重复回执 ID 均打断连续计数。
func HasRepeatedToolFailure(refs []LessonEvidenceRef) bool {
	var lastKey string
	var lastReceipt string
	var lastTime time.Time
	streak := 0
	matched := false
	seenReceipt := make(map[string]struct{}, len(refs))

	for _, ref := range refs {
		tool := strings.TrimSpace(ref.ToolName)
		receipt := strings.TrimSpace(ref.ReceiptID)
		code := strings.TrimSpace(ref.ErrorCode)
		if ref.RecordedAt.IsZero() {
			return false
		}
		curTime := ref.RecordedAt.UTC()
		if !lastTime.IsZero() && curTime.Before(lastTime) {
			// 完整序列中任意位置出现乱序回执，整体拒绝作为连续失败证明。
			return false
		}
		lastTime = curTime

		if receipt != "" {
			if _, dup := seenReceipt[receipt]; dup {
				continue
			}
			seenReceipt[receipt] = struct{}{}
		}

		// 成功回执或非结构化失败条目立即打断连续失败计数。
		if ref.Succeeded || tool == "" || code == "" || receipt == "" {
			streak = 0
			lastKey = ""
			lastReceipt = ""
			continue
		}

		key := tool + "\x00" + code
		if key == lastKey && receipt != lastReceipt {
			streak++
			lastReceipt = receipt
			if streak >= MinToolFailureRepeats {
				matched = true
			}
			continue
		}
		lastKey = key
		lastReceipt = receipt
		streak = 1
	}
	return matched
}

// AppendRecentOutcome 将最新命中反馈推入容量为 5 的滑动窗口。
func AppendRecentOutcome(existing []LessonOutcome, next LessonOutcome) []LessonOutcome {
	out := make([]LessonOutcome, 0, min(len(existing)+1, LessonCircuitBreakerWindow))
	if len(existing) >= LessonCircuitBreakerWindow {
		out = append(out, existing[len(existing)-(LessonCircuitBreakerWindow-1):]...)
	} else {
		out = append(out, existing...)
	}
	out = append(out, next)
	return out
}

// ShouldTripCircuitBreaker 判断最近 5 次命中中有害占比是否严格大于 0.4。
func ShouldTripCircuitBreaker(recent []LessonOutcome) bool {
	if len(recent) < LessonCircuitBreakerWindow {
		return false
	}
	window := recent[len(recent)-LessonCircuitBreakerWindow:]
	harmful := 0
	helpful := 0
	for _, o := range window {
		switch o {
		case LessonOutcomeHarmful:
			harmful++
		case LessonOutcomeHelpful:
			helpful++
		}
	}
	total := helpful + harmful
	if total == 0 {
		return false
	}
	return float64(harmful)/float64(total) > LessonCircuitBreakerRatio
}

// NormalizeLessonEmbedding 校验并单位化 1024 维向量，拒绝错误维度、非有限值或零范数。
func NormalizeLessonEmbedding(values []float32) ([]float32, error) {
	if len(values) == 0 {
		return nil, nil
	}
	if len(values) != 1024 {
		return nil, fmt.Errorf("%w: 向量维度必须为 1024，实际 %d", ErrInvalidEmbedding, len(values))
	}
	var squared float64
	for _, v := range values {
		fv := float64(v)
		if math.IsNaN(fv) || math.IsInf(fv, 0) {
			return nil, fmt.Errorf("%w: 包含非有限浮点值", ErrInvalidEmbedding)
		}
		squared += fv * fv
	}
	if squared == 0 || math.IsNaN(squared) || math.IsInf(squared, 0) {
		return nil, fmt.Errorf("%w: 向量为零范数", ErrInvalidEmbedding)
	}
	norm := math.Sqrt(squared)
	out := make([]float32, len(values))
	for i, v := range values {
		out[i] = float32(float64(v) / norm)
	}
	return out, nil
}

// ExactCosineSimilarity 计算两个 1024 维非零向量的精确余弦相似度（映射到 [0, 1]，绝不产生 NaN）。
func ExactCosineSimilarity(a, b []float32) (float64, bool) {
	if len(a) != 1024 || len(b) != 1024 {
		return 0, false
	}
	var dot, normA, normB float64
	for i := range a {
		fa := float64(a[i])
		fb := float64(b[i])
		if math.IsNaN(fa) || math.IsInf(fa, 0) || math.IsNaN(fb) || math.IsInf(fb, 0) {
			return 0, false
		}
		dot += fa * fb
		normA += fa * fa
		normB += fb * fb
	}
	if normA <= 0 || normB <= 0 {
		return 0, false
	}
	cos := dot / (math.Sqrt(normA) * math.Sqrt(normB))
	if math.IsNaN(cos) || math.IsInf(cos, 0) {
		return 0, false
	}
	// 与 pgvector 余弦距离 dist = 1 - cos 对应：sim = 1 - dist/2 = (1 + cos)/2 ∈ [0, 1]
	sim := (1.0 + cos) / 2.0
	if sim < 0 {
		return 0, true
	}
	if sim > 1 {
		return 1, true
	}
	return sim, true
}

// ScoreLesson 使用与 PG17 完全对称的公式计算单条经验的综合检索得分（零 NaN）。
func ScoreLesson(l ProceduralLesson, cosineSim float64, hasCosine bool, textScore float64, hasText bool, now time.Time) RetrievedLesson {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	refTime := l.LastAppliedAt
	if refTime.IsZero() {
		refTime = l.CreatedAt
	}
	decay := 1.0
	if !refTime.IsZero() {
		ageDays := now.UTC().Sub(refTime.UTC()).Hours() / 24.0
		if ageDays > 0 && !math.IsNaN(ageDays) && !math.IsInf(ageDays, 0) {
			lambda := l.DecayLambda
			if lambda < 0 || math.IsNaN(lambda) || math.IsInf(lambda, 0) {
				lambda = DefaultLessonDecayLambda
			}
			if ageDays > 3650 {
				ageDays = 3650
			}
			decay = math.Exp(-lambda * ageDays)
		}
	}
	if math.IsNaN(decay) || math.IsInf(decay, 0) || decay < 0 {
		decay = 0
	}
	if decay > 1 {
		decay = 1
	}

	helpful := max(0, l.HelpfulCount)
	harmful := max(0, l.HarmfulCount)
	utility := float64(helpful+1) / float64(helpful+harmful+2)

	conf := l.Confidence
	if math.IsNaN(conf) || math.IsInf(conf, 0) || conf < 0 {
		conf = 0
	}
	if conf > 1 {
		conf = 1
	}

	if math.IsNaN(cosineSim) || math.IsInf(cosineSim, 0) || cosineSim < 0 {
		cosineSim = 0
	}
	if cosineSim > 1 {
		cosineSim = 1
	}
	if math.IsNaN(textScore) || math.IsInf(textScore, 0) || textScore < 0 {
		textScore = 0
	}
	if textScore > 1 {
		textScore = 1
	}

	var relevance float64
	switch {
	case hasCosine && hasText:
		relevance = 0.8*cosineSim + 0.2*textScore
	case hasCosine:
		relevance = cosineSim
	case hasText:
		relevance = textScore
	default:
		relevance = 1.0
	}

	tierBoost := 1.0
	switch l.TrustTier {
	case LessonTrustOwner:
		tierBoost = 1.15
	case LessonTrustCandidate:
		tierBoost = 0.85
	}

	finalScore := relevance * (0.5 + 0.5*decay) * (0.5 + 0.5*utility) * (0.5 + 0.5*conf) * tierBoost
	if math.IsNaN(finalScore) || math.IsInf(finalScore, 0) || finalScore < 0 {
		finalScore = 0
	}
	return RetrievedLesson{
		Lesson:         l,
		Score:          finalScore,
		CosineScore:    cosineSim,
		TextScore:      textScore,
		DecayFactor:    decay,
		UtilityFactor:  utility,
		ConfidenceTerm: conf,
	}
}

func scopeSpecificity(scope event.Scope) int {
	switch scope {
	case event.ScopeSystem:
		return 4
	case event.ScopeUserPrivate:
		return 3
	case event.ScopeRoom:
		return 2
	case event.ScopePublic:
		return 1
	default:
		return 0
	}
}

// ArbitrateRetrievedLessons 在跨可见作用域召回结果中对同 rule_key 执行严格信任优先级仲裁：
// L1_owner > L2_verified > L3_candidate（高信任绝对压制低信任），同层级按作用域更具体者、得分与版本决胜。
func ArbitrateRetrievedLessons(scored []RetrievedLesson) []RetrievedLesson {
	if len(scored) <= 1 {
		return scored
	}
	bestByKey := make(map[string]RetrievedLesson, len(scored))
	for _, cand := range scored {
		key := strings.ToLower(strings.TrimSpace(cand.Lesson.RuleKey))
		cur, exists := bestByKey[key]
		if !exists || retrievedOutranks(cand, cur) {
			bestByKey[key] = cand
		}
	}
	out := make([]RetrievedLesson, 0, len(bestByKey))
	for _, v := range bestByKey {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b RetrievedLesson) int {
		if a.Score != b.Score {
			if a.Score > b.Score {
				return -1
			}
			return 1
		}
		if a.Lesson.TrustTier.Rank() != b.Lesson.TrustTier.Rank() {
			if a.Lesson.TrustTier.Rank() > b.Lesson.TrustTier.Rank() {
				return -1
			}
			return 1
		}
		if a.Lesson.Version != b.Lesson.Version {
			if a.Lesson.Version > b.Lesson.Version {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Lesson.ID, b.Lesson.ID)
	})
	return out
}

func retrievedOutranks(a, b RetrievedLesson) bool {
	if a.Lesson.TrustTier.Rank() != b.Lesson.TrustTier.Rank() {
		return a.Lesson.TrustTier.Rank() > b.Lesson.TrustTier.Rank()
	}
	if scopeSpecificity(a.Lesson.Access.Scope) != scopeSpecificity(b.Lesson.Access.Scope) {
		return scopeSpecificity(a.Lesson.Access.Scope) > scopeSpecificity(b.Lesson.Access.Scope)
	}
	if a.Score != b.Score {
		return a.Score > b.Score
	}
	if a.Lesson.Version != b.Lesson.Version {
		return a.Lesson.Version > b.Lesson.Version
	}
	return a.Lesson.ID < b.Lesson.ID
}
