package memory

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"RaiseMyFish/internal/core/event"
)

// ExtractionCandidate 是规则提炼出的长期记忆候选，尚未落库。
type ExtractionCandidate struct {
	Kind           Kind
	Content        string
	Topic          string
	Confidence     float64
	Importance     float64
	Stable         bool
	SourceEventID  string
	SourceEventIDs []string
	Evidence       string
	Reason         string
	ThreadID       string
	Scope          event.Scope
	OwnerID        string
}

// ExtractEvent 从一条用户消息提炼偏好/事实/claim；普通噪音返回空。
func ExtractEvent(e event.Event, _ []string, selfIDs ...string) []ExtractionCandidate {
	if e.Kind != event.KindMessage || strings.TrimSpace(e.ActorID) == "" || strings.TrimSpace(e.Text) == "" {
		return nil
	}
	if containsString(selfIDs, e.ActorID) {
		return nil
	}
	text := strings.TrimSpace(e.Text)
	if e.Channel == event.ChannelQQ {
		text = strings.TrimSpace(strings.ReplaceAll(text, "【引用回复】", ""))
		if text == "" {
			return nil
		}
	}
	if utf8.RuneCountInString(text) > 1000 || symbolOnly(text) || repeatedPunctuation(text) {
		return nil
	}
	lower := strings.ToLower(text)
	if IsQuestion(text) || jokeOnly(lower) {
		return nil
	}
	value := ClassifyValue(text)
	if !value.Keep && !looksLikeClaim(text) {
		return nil
	}
	var out []ExtractionCandidate
	memoryThread := e.ThreadID
	if topic, ok := preferenceTopic(text); ok {
		content := clipRunes(text, 180)
		out = append(out, ExtractionCandidate{
			Kind: KindPreference, Content: content, Topic: topic,
			Confidence: 0.86, Importance: 0.78, Stable: true,
			SourceEventID: e.ID, SourceEventIDs: []string{e.ID}, Evidence: clipRunes(text, 200),
			Reason: "明确第一人称偏好", ThreadID: memoryThread, Scope: scopeForEvent(e), OwnerID: e.ActorID,
		})
	}
	if topic, ok := stableFactTopic(text); ok {
		content := clipRunes(text, 180)
		out = append(out, ExtractionCandidate{
			Kind: KindFact, Content: content, Topic: topic,
			Confidence: 0.8, Importance: 0.7, Stable: true,
			SourceEventID: e.ID, SourceEventIDs: []string{e.ID}, Evidence: clipRunes(text, 200),
			Reason: "稳定自述事实", ThreadID: memoryThread, Scope: scopeForEvent(e), OwnerID: e.ActorID,
		})
	}
	if looksLikeClaim(text) {
		out = append(out, ExtractionCandidate{
			Kind: KindClaim, Content: clipRunes(text, 180), Topic: topicOfText(text),
			Confidence: 0.45, Importance: 0.35,
			SourceEventID: e.ID, SourceEventIDs: []string{e.ID}, Evidence: clipRunes(text, 200),
			Reason: "未核实 claim，不写结构化事实", ThreadID: memoryThread,
			Scope: scopeForEvent(e), OwnerID: e.ActorID,
		})
	}
	return out
}

// ExtractEpisodes 为本批次里活跃线程生成有界情景摘要，不复制完整原文。
func ExtractEpisodes(events []event.Event, _ []string, selfIDs ...string) []ExtractionCandidate {
	type bucket struct {
		threadID string
		ownerID  string
		channel  event.Channel
		scope    event.Scope
		actors   map[string]struct{}
		names    map[string]struct{}
		topics   map[string]int
		samples  []string
		signals  map[string]struct{}
		ids      []string
		from     time.Time
		to       time.Time
	}
	groups := map[string]*bucket{}
	for _, e := range events {
		if e.Kind != event.KindMessage || e.ActorID == "" || containsString(selfIDs, e.ActorID) {
			continue
		}
		key := e.ThreadID + "|" + string(scopeForEvent(e)) + "|" + e.OccurredAt.UTC().Format("2006010215")
		if e.Private() {
			key += "|" + e.ActorID
		}
		group := groups[key]
		if group == nil {
			group = &bucket{
				threadID: e.ThreadID, channel: e.Channel, scope: scopeForEvent(e),
				actors: map[string]struct{}{}, names: map[string]struct{}{},
				topics: map[string]int{}, signals: map[string]struct{}{}, from: e.OccurredAt,
			}
			if e.Private() {
				group.ownerID = e.ActorID
			}
			groups[key] = group
		}
		group.actors[e.ActorID] = struct{}{}
		if e.ActorName != "" {
			group.names[e.ActorName] = struct{}{}
		}
		for _, tag := range e.Tags {
			group.topics[tag]++
		}
		if len(group.ids) < 12 {
			group.ids = append(group.ids, e.ID)
		}
		if e.OccurredAt.After(group.to) {
			group.to = e.OccurredAt
		}
		if len(group.samples) < 3 && utf8.RuneCountInString(strings.TrimSpace(e.Text)) >= 4 {
			group.samples = append(group.samples, clipRunes(e.Text, 60))
		}
		for signal, markers := range map[string][]string{
			"冲突": {"吵", "争", "反对", "不满", "生气", "骂"},
			"承诺": {"答应", "承诺", "以后", "一定", "约好"},
			"情绪": {"开心", "难过", "哭", "笑死", "喜欢", "讨厌", "害怕"},
		} {
			for _, marker := range markers {
				if strings.Contains(e.Text, marker) {
					group.signals[signal] = struct{}{}
				}
			}
		}
	}
	out := make([]ExtractionCandidate, 0, len(groups))
	for _, group := range groups {
		if len(group.actors) == 0 || len(group.ids) < 2 {
			continue
		}
		topics := topTopics(group.topics)
		if len(topics) == 0 && len(group.samples) == 0 {
			continue
		}
		names := topNames(group.names, 3)
		summary := fmt.Sprintf("在%s里，%s围绕%s互动",
			group.threadID, strings.Join(names, "、"), firstOr(topics, "日常话题"))
		if len(group.samples) > 0 {
			summary += "；有人提到「" + strings.Join(group.samples[:minInt(2, len(group.samples))], "」「") + "」"
		}
		if len(group.signals) > 0 {
			summary += "；显著点：" + strings.Join(sortedKeys(group.signals), "、")
		}
		summary += "。"
		sourceIDs := append([]string(nil), group.ids...)
		out = append(out, ExtractionCandidate{
			Kind: KindEpisode, Content: summary, Topic: firstOr(topics, "general"),
			Confidence: 0.7, Importance: 0.45, SourceEventID: firstOr(sourceIDs, ""),
			SourceEventIDs: sourceIDs, Evidence: summary, Reason: "批次情景摘要（真实事件来源）",
			ThreadID: group.threadID, Scope: group.scope, OwnerID: group.ownerID,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		left, right := firstOr(out[i].SourceEventIDs, ""), firstOr(out[j].SourceEventIDs, "")
		return left < right
	})
	return out
}

// IsQuestion 防止回忆提问被当成新的偏好或档案。
func IsQuestion(text string) bool {
	if strings.ContainsAny(text, "?？") || strings.Contains(text, "是不是") || strings.Contains(text, "有没有") {
		return true
	}
	text = strings.TrimRight(text, " \t\n。！!，,~～啊呀吧")
	for _, suffix := range []string{"啥", "什么", "吗", "呢", "哪个", "哪种", "哪里", "多少", "谁", "哪儿"} {
		if strings.HasSuffix(text, suffix) {
			return true
		}
	}
	return false
}
func jokeOnly(lower string) bool {
	if containsStableSignal(lower) {
		return false
	}
	for _, joke := range []string{"哈哈", "hhh", "笑死", "草", "乐", "绷", "复读", "整活", "开玩笑", "玩梗"} {
		if strings.Contains(lower, joke) {
			return true
		}
	}
	return false
}

func topNames(values map[string]struct{}, limit int) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		if strings.TrimSpace(value) != "" {
			out = append(out, value)
		}
	}
	sort.Strings(out)
	if len(out) > limit {
		out = out[:limit]
	}
	if len(out) == 0 {
		out = append(out, "几位参与者")
	}
	return out
}

func sortedKeys(values map[string]struct{}) []string {
	out := make([]string, 0, len(values))
	for value := range values {
		out = append(out, value)
	}
	sort.Strings(out)
	return out
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// ClassifyValue 判断文本是否具备长期价值。
func ClassifyValue(text string) ValueDecision {
	text = strings.TrimSpace(text)
	switch {
	case text == "":
		return ValueDecision{Reason: "empty"}
	case symbolOnly(text):
		return ValueDecision{Reason: "symbol_only"}
	case utf8.RuneCountInString(text) < 4:
		return ValueDecision{Reason: "too_short"}
	case !containsStableSignal(text):
		return ValueDecision{Reason: "no_stable_signal"}
	default:
		return ValueDecision{Keep: true, Reason: "stable_signal"}
	}
}

// ValueDecision 是可解释的质量门结果。
type ValueDecision struct {
	Keep   bool
	Reason string
}

func preferenceTopic(text string) (string, bool) {
	clause, ok := selfStatementClause(text, func(value string) bool {
		if strings.HasPrefix(value, "我最近更喜欢") {
			return true
		}
		for _, marker := range []string{
			"我喜欢", "我最喜欢", "我爱吃", "我爱", "我讨厌", "我害怕", "我习惯",
			"确实喜欢", "就喜欢", "一直喜欢", "偏爱", "受不了", "不吃",
		} {
			if strings.Contains(value, marker) {
				return true
			}
		}
		return false
	})
	if !ok {
		return "", false
	}
	return topicOfText(clause), true
}

func stableFactTopic(text string) (string, bool) {
	clause, ok := selfStatementClause(text, func(value string) bool {
		for _, marker := range []string{"我养了", "我有一只", "我住在", "我每天", "我长期", "我工作在", "我上学"} {
			if strings.Contains(value, marker) {
				return true
			}
		}
		return false
	})
	if !ok {
		return "", false
	}
	return topicOfText(clause), true
}

func looksLikeClaim(text string) bool {
	for _, marker := range []string{
		"你说过", "你说你", "你说我", "听说", "据说", "别人说", "有人讲",
		"他说", "她说", "他们", "大家说", "转述", "引用",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

// selfStatementClause 只接受当前说话人自己的第一人称陈述；
// 转述、引用、第三人称评价和混合主语不会进入稳定偏好/事实。
func selfStatementClause(text string, matches func(string) bool) (string, bool) {
	replacer := strings.NewReplacer(
		"，", "\n", "。", "\n", "！", "\n", "？", "\n", "；", "\n",
		",", "\n", ".", "\n", "!", "\n", "?", "\n", ";", "\n",
		"但是", "\n", "不过", "\n", "可是", "\n", "但", "\n",
	)
	for _, clause := range strings.Split(replacer.Replace(text), "\n") {
		clause = strings.TrimSpace(clause)
		if clause == "" || !strings.Contains(clause, "我") {
			continue
		}
		if thirdPartyClause(clause) {
			continue
		}
		if containsAnyText(clause, []string{
			"你说过", "你说你", "你说我", "听说", "据说", "别人说", "有人讲",
			"他说", "她说", "他们", "她们", "大家说", "转述", "引用",
		}) {
			continue
		}
		if matches(clause) {
			return clause, true
		}
	}
	return "", false
}

func thirdPartyClause(clause string) bool {
	clause = strings.TrimSpace(clause)
	for _, prefix := range []string{"他", "她"} {
		if strings.HasPrefix(clause, prefix) {
			return true
		}
	}
	for _, marker := range []string{"和他", "和她", "跟他", "跟她", "他们", "她们"} {
		if strings.Contains(clause, marker) {
			return true
		}
	}
	return false
}

func containsAnyText(text string, markers []string) bool {
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func containsStableSignal(text string) bool {
	for _, marker := range []string{
		"喜欢", "讨厌", "爱吃", "不吃", "习惯", "以后", "记得", "答应", "承诺",
		"我是", "我在", "养了", "住在", "每天", "长期", "每次", "一直", "从不", "总是",
	} {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func symbolOnly(text string) bool {
	for _, r := range text {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func repeatedPunctuation(text string) bool {
	var last rune
	run := 0
	for _, r := range text {
		if unicode.IsPunct(r) || unicode.IsSymbol(r) {
			if r == last {
				run++
				if run >= 3 && (run > 3 || !strings.ContainsRune("…！？.!?", r)) {
					return true
				}
			} else {
				last, run = r, 1
			}
			continue
		}
		last, run = 0, 0
	}
	return false
}

func topicOfText(text string) string {
	for _, keyword := range []string{"猫", "狗", "游戏", "音乐", "工作", "学习", "吃", "动漫", "直播"} {
		if strings.Contains(text, keyword) {
			return keyword
		}
	}
	return "general"
}

// TopicOfContent 是给写入预算/档案重建使用的稳定主题投影。
func TopicOfContent(text string) string { return topicOfText(text) }

// SystemTopicTag 区分路由、来源标签与对话主题。
func SystemTopicTag(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	switch name {
	case "", "direct", "mention", "comment", "dm", "question":
		return true
	}
	return strings.HasPrefix(name, "dm_") || strings.HasPrefix(name, "comment_")
}

func topTopics(values map[string]int) []string {
	type pair struct {
		name string
		n    int
	}
	pairs := make([]pair, 0, len(values))
	for name, n := range values {
		if SystemTopicTag(name) {
			continue
		}
		pairs = append(pairs, pair{name: name, n: n})
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].n == pairs[j].n {
			return pairs[i].name < pairs[j].name
		}
		return pairs[i].n > pairs[j].n
	})
	out := make([]string, 0, 3)
	for i, pair := range pairs {
		if i >= 3 {
			break
		}
		out = append(out, pair.name)
	}
	return out
}

func firstOr(values []string, fallback string) string {
	if len(values) > 0 {
		return values[0]
	}
	return fallback
}

func clipRunes(text string, max int) string {
	text = strings.TrimSpace(text)
	if max <= 0 || utf8.RuneCountInString(text) <= max {
		return text
	}
	return string([]rune(text)[:max])
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if strings.TrimSpace(value) == target {
			return true
		}
	}
	return false
}

func scopeForEvent(e event.Event) event.Scope {
	if e.Private() {
		return event.ScopeUserPrivate
	}
	return event.ScopeRoom
}

// ExtractionCursorStore 让异步提炼能从事件 seq 继续，而不是每轮重扫全部历史。
type ExtractionCursorStore interface {
	LoadMemoryExtractSeq(context.Context, string) (int64, error)
	SaveMemoryExtractSeq(context.Context, string, int64) error
}

// OwnerTimeline 用于写入预算：最近 24 小时同一用户已有哪些长期记忆。
type OwnerTimeline interface {
	ListRecentByOwner(context.Context, string, time.Time, int) ([]Item, error)
}
