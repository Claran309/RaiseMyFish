package legacy

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
)

type evidenceSummary struct {
	Total             int
	Matched           int
	PublicInbound     []EventRecord
	PrivateEvents     []EventRecord
	PublicAuthorIDs   []string
	PublicAuthorNames map[string]string
	PrivateSessions   []string
}

func inspectEvidence(sourceEventIDs []string, events map[string]EventRecord) evidenceSummary {
	summary := evidenceSummary{
		Total:             len(sourceEventIDs),
		PublicAuthorNames: map[string]string{},
	}
	seenID := map[string]struct{}{}
	seenAuthor := map[string]struct{}{}
	seenSession := map[string]struct{}{}
	for _, rawID := range sourceEventIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, ok := seenID[id]; ok {
			continue
		}
		seenID[id] = struct{}{}
		ev, ok := events[id]
		if !ok {
			continue
		}
		summary.Matched++
		isPrivate := ev.Private || strings.EqualFold(strings.TrimSpace(ev.Channel), "dm")
		if isPrivate {
			summary.PrivateEvents = append(summary.PrivateEvents, ev)
			if sess := strings.TrimSpace(ev.Session); sess != "" {
				if _, ok := seenSession[sess]; !ok {
					seenSession[sess] = struct{}{}
					summary.PrivateSessions = append(summary.PrivateSessions, sess)
				}
			}
			continue
		}
		dir := strings.ToLower(strings.TrimSpace(ev.Direction))
		if dir == "" || dir == "in" || dir == "inbound" {
			summary.PublicInbound = append(summary.PublicInbound, ev)
			uid := strings.TrimSpace(ev.FromID)
			if uid != "" {
				if _, ok := seenAuthor[uid]; !ok {
					seenAuthor[uid] = struct{}{}
					summary.PublicAuthorIDs = append(summary.PublicAuthorIDs, uid)
				}
				if name := strings.TrimSpace(ev.FromName); name != "" && summary.PublicAuthorNames[uid] == "" {
					summary.PublicAuthorNames[uid] = name
				}
			}
		}
	}
	return summary
}

func resolveLegacyScope(record MemoryRecord, ev evidenceSummary) (event.Scope, string) {
	threadID := strings.TrimSpace(record.ThreadID)
	isPrivate := record.Private ||
		strings.EqualFold(strings.TrimSpace(record.Channel), "dm") ||
		record.Scope == event.ScopeUserPrivate ||
		len(ev.PrivateEvents) > 0
	if isPrivate {
		if threadID == "" && len(ev.PrivateSessions) == 1 {
			sess := ev.PrivateSessions[0]
			if !strings.HasPrefix(sess, "dm:") {
				sess = "dm:" + sess
			}
			threadID = sess
		}
		return event.ScopeUserPrivate, threadID
	}
	scope := record.Scope
	if !scope.Valid() {
		if threadID == "" {
			scope = event.ScopePublic
		} else {
			scope = event.ScopeRoom
		}
	}
	return scope, threadID
}

func inferStructuredKind(rawKind, content string, isManual bool) memory.Kind {
	k := normalizeKind(rawKind)
	if k != "" {
		// 对通用 fact / preference，如文本明确属于承诺/称呼/边界/关系，可保留更具体类别。
		if k == memory.KindFact || k == memory.KindPreference {
			if specific := detectHighSignalKind(content); specific != "" {
				return specific
			}
		}
		return k
	}
	if strings.EqualFold(strings.TrimSpace(rawKind), "session") {
		return ""
	}
	if specific := detectHighSignalKind(content); specific != "" {
		return specific
	}
	if isManual {
		return memory.KindCore
	}
	return memory.KindFact
}

func detectHighSignalKind(content string) memory.Kind {
	text := strings.TrimSpace(content)
	if text == "" {
		return ""
	}
	for _, kw := range []string{"别说", "不要说", "禁止", "不能说", "别叫", "不要叫", "不再出现", "底线", "边界", "禁忌"} {
		if strings.Contains(text, kw) {
			return memory.KindBoundary
		}
	}
	for _, kw := range []string{"答应", "约定", "承诺", "保证", "说好了", "下次一定", "会记得"} {
		if strings.Contains(text, kw) {
			return memory.KindCommitment
		}
	}
	for _, kw := range []string{"称呼", "叫我", "自称", "昵称", "外号", "改名", "别称"} {
		if strings.Contains(text, kw) {
			return memory.KindAlias
		}
	}
	for _, kw := range []string{"的关系", "关系阶段", "是好朋友", "是朋友", "的妈妈", "的爸爸", "的家长", "代播", "搭档", "师徒", "表白"} {
		if strings.Contains(text, kw) {
			return memory.KindRelationship
		}
	}
	return ""
}

func isHighPriorityKind(kind memory.Kind) bool {
	switch kind {
	case memory.KindCommitment, memory.KindRelationship, memory.KindAlias, memory.KindBoundary, memory.KindCore:
		return true
	default:
		return false
	}
}

func computePriority(isManual bool, kind memory.Kind, ev evidenceSummary, archived bool, isSession bool) string {
	if archived || isSession {
		return "low"
	}
	if isManual {
		return "high"
	}
	if isHighPriorityKind(kind) && (ev.Matched > 0 || ev.Total > 0) {
		return "high"
	}
	if isHighPriorityKind(kind) {
		return "normal"
	}
	if len(ev.PublicInbound) > 0 {
		return "normal"
	}
	return "low"
}

// evaluateLegacyContent 判断旧资料正文是否具备保留价值；
// 不把实时聊天的短句第一人称规则当成旧资料的唯一判断。
func evaluateLegacyContent(content string, kind memory.Kind, isManual bool, confidence, importance float64, ev evidenceSummary) (bool, string) {
	text := strings.TrimSpace(content)
	if text == "" {
		return false, "empty"
	}
	if isSymbolOnly(text) {
		return false, "symbol_only"
	}
	if isManual {
		if utf8.RuneCountInString(text) < 2 {
			return false, "too_short"
		}
		return true, ""
	}
	if isLegacyNoise(text) {
		return false, "low_quality"
	}
	if isHighPriorityKind(kind) {
		if utf8.RuneCountInString(text) < 3 {
			return false, "too_short"
		}
		return true, ""
	}
	if kind == memory.KindEpisode {
		if utf8.RuneCountInString(text) < 4 {
			return false, "too_short"
		}
		return true, ""
	}
	// 实时聊天规则通过时直接放行。
	if memory.ClassifyValue(text).Keep {
		return true, ""
	}
	// 旧库结构化摘要常常不带实时聊天的第一人称前缀，只要具备明确结构化语义或有证据支撑，不应仅因短句规则误杀。
	if utf8.RuneCountInString(text) < 4 || looksLikePureQuestion(text) {
		return false, "low_quality"
	}
	if hasStructuredLegacySignal(text) {
		return true, ""
	}
	if (ev.Matched > 0 || len(ev.PublicInbound) > 0) && (confidence >= 0.7 || importance >= 0.7) {
		return true, ""
	}
	return false, "low_quality"
}

func isSymbolOnly(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return false
		}
	}
	return true
}

func isLegacyNoise(text string) bool {
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "" {
		return true
	}
	if detectHighSignalKind(text) != "" || hasStructuredLegacySignal(text) {
		return false
	}
	for _, joke := range []string{"哈哈", "hhh", "笑死", "随便说说", "开玩笑", "玩梗", "复读", "整活"} {
		if strings.Contains(lower, joke) {
			return true
		}
	}
	return false
}

func looksLikePureQuestion(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if detectHighSignalKind(trimmed) != "" || hasStructuredLegacySignal(trimmed) {
		return false
	}
	if strings.HasSuffix(trimmed, "?") || strings.HasSuffix(trimmed, "？") {
		return true
	}
	for _, marker := range []string{"是啥", "是什么", "怎么了", "干嘛", "在吗", "吗"} {
		if strings.HasSuffix(trimmed, marker) && utf8.RuneCountInString(trimmed) <= 12 {
			return true
		}
	}
	return false
}

func hasStructuredLegacySignal(text string) bool {
	for _, kw := range []string{
		"喜欢", "讨厌", "偏爱", "害怕", "习惯", "不吃", "常玩", "爱吃", "爱看",
		"自称", "称呼", "叫我", "昵称", "外号", "改名",
		"答应", "约定", "承诺", "保证", "说好了",
		"关系", "朋友", "妈妈", "爸爸", "家长", "代播", "房主", "主播", "搭档",
		"在读", "学生", "工作", "住在", "养了", "有一只", "职业", "专业",
		"别说", "不要", "禁止", "不能", "边界", "底线",
		"形象", "口头禅", "风格", "设定",
	} {
		if strings.Contains(text, kw) {
			return true
		}
	}
	return false
}

// discussesThirdPartyOrNonSpeaker 判断文本是否在以主持人口吻或第三方视角谈论他人，
// 避免把来源发言人的 UID 自动当成被谈论对象的 UID。规则完全通用，不针对任何特定昵称。
func discussesThirdPartyOrNonSpeaker(content, speakerName string) bool {
	text := strings.TrimSpace(content)
	if text == "" {
		return false
	}
	speaker := strings.TrimSpace(speakerName)
	// 若文本以第一人称自述开头或明确描述发言人自身，且不含第三方关系指向，则归属发言人自身。
	if startsWithSelfReference(text) && !containsExplicitThirdPartyRelation(text) {
		return false
	}
	// 如果文本开头明确提到发言人自己的昵称（如「<speaker>喜欢…」），且未在介绍第三方关系，则归属发言人自身。
	if speaker != "" && strings.HasPrefix(text, speaker) && !containsExplicitThirdPartyRelation(text) {
		return false
	}
	if containsExplicitThirdPartyRelation(text) {
		return true
	}
	// 检查是否以「<某对象>是/喜欢/讨厌/答应/称呼/被叫...」开头，且主语不是「我」也不是发言人昵称。
	if subj, ok := extractLeadingSubject(text); ok {
		if isSelfWord(subj) {
			return false
		}
		if speaker != "" && (subj == speaker || strings.Contains(speaker, subj) || strings.Contains(subj, speaker)) {
			return false
		}
		return true
	}
	return false
}

func startsWithSelfReference(text string) bool {
	for _, prefix := range []string{"我", "本人", "自己", "以后叫我", "叫我", "请叫我"} {
		if strings.HasPrefix(text, prefix) {
			return true
		}
	}
	return false
}

func containsExplicitThirdPartyRelation(text string) bool {
	for _, marker := range []string{
		"他是", "她是", "对方是", "这位是", "那位是", "别人", "他人",
		"给观众", "介绍一位", "介绍一下", "欢迎", "主持",
		"的妈妈", "的爸爸", "的家长", "的妹妹", "的姐姐", "的哥哥", "的弟弟",
		"把", "称呼为", "称作", "叫做", "的关系",
	} {
		if marker == "把" {
			// 只匹配「把 X 叫/称作 Y」这种命名句式，避免误伤普通「把」字句。
			if strings.Contains(text, "把") && (strings.Contains(text, "叫") || strings.Contains(text, "称")) {
				return true
			}
			continue
		}
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func extractLeadingSubject(text string) (string, bool) {
	// 去掉常见前缀冒号（如「主人相关：xxx」不作为第三方主语，除非内部再陈述）。
	for _, sep := range []string{"是", "喜欢", "讨厌", "答应", "承诺", "约定", "习惯", "住在", "养了", "在读", "工作在"} {
		idx := strings.Index(text, sep)
		if idx <= 0 {
			continue
		}
		subj := strings.TrimSpace(text[:idx])
		if subj == "" {
			continue
		}
		// 主语不应包含整句标点。
		if strings.ContainsAny(subj, "，。！？；,!?;：:\n") {
			continue
		}
		if utf8.RuneCountInString(subj) <= 16 {
			return subj, true
		}
	}
	return "", false
}

func isSelfWord(word string) bool {
	switch strings.TrimSpace(word) {
	case "我", "本人", "自己", "咱", "咱们", "本鱼":
		return true
	default:
		return false
	}
}
