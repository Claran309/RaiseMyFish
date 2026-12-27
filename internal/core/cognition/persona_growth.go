package cognition

import (
	"cmp"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"RaiseMyFish/internal/core/event"
)

// ErrPersonaGateDeferred 表示提案触发了正常的确定性成熟度/阈值门控（非格式或权限异常），
// 应在提案级正常跳过/延后，不消耗重试、不触发退避或死信。
var ErrPersonaGateDeferred = errors.New("persona proposal deferred by deterministic gate")

// PersonaGateSkip 描述单条提案被确定性门控跳过时的结构化脱敏原因（不含正文、键名或 PII）。
type PersonaGateSkip struct {
	Layer  PersonaLayer
	Reason string
}

// PersonaGateDeferredError 包装正常确定性门控原因，供 DecidePersona 返回并由提交层提案级跳过。
type PersonaGateDeferredError struct {
	Layer  PersonaLayer
	Reason string
}

func (e *PersonaGateDeferredError) Error() string {
	if e == nil {
		return ErrPersonaGateDeferred.Error()
	}
	return fmt.Sprintf("%s: %s", ErrPersonaGateDeferred.Error(), e.Reason)
}

func (e *PersonaGateDeferredError) Unwrap() error { return ErrPersonaGateDeferred }

// PersonaEvidence 只能由仓储从已绑定的活跃经历及其来源作业构造。
type PersonaEvidence struct {
	ID, Owner, Person, Channel, Thread string
	Scope                              event.Scope
	Source                             SourceType
	Modality                           string
	Authenticity                       Authenticity
	At, Start, End                     time.Time
	Current                            bool
}

func (e PersonaEvidence) firstHand() bool {
	if e.Modality == "self_reflect" {
		return false
	}
	switch e.Source {
	case UserClaim, "user_stated":
		return e.Authenticity == RecordedInbound
	case OwnerDirect:
		return e.Authenticity == RecordedInbound && e.Person == ConsolidationGlobalOwner
	case SystemObs:
		return e.Authenticity == SystemObserved && e.Scope == GrowthScopeSelf && (e.Modality == "media_watch" || e.Modality == "sandbox_play" || e.Modality == "local_compute")
	case VerifiedReceipt:
		return e.Authenticity == ActionVerified
	case "direct_experience":
		return e.Authenticity == RecordedInbound || e.Authenticity == ActionVerified || e.Authenticity == SystemObserved
	}
	return false
}

type PersonaContext struct {
	Owner, ConsolidationScope string
	Evidence                  map[string]PersonaEvidence
	ActiveSessions            int
	Previous                  *PersonaLedgerEntry
	Tombstones                []PersonaBan
}
type PersonaBan struct{ Key, Statement, Target string }
type PersonaChange struct {
	Insert     *PersonaLedgerEntry
	Update     *PersonaLedgerEntry
	SkipReason string
}

// PersonaKey 折叠全角 ASCII、大小写、空白和标点，保留汉字。
func PersonaKey(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 0xff01 && r <= 0xff5e {
			r -= 0xfee0
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

// 以字符二元组 Dice 系数判定近似，短键只接受精确相等。
func personaSimilar(a, b string) bool {
	return personaDiceGe(a, b, 4, 4, 10)
}

// PersonaStatementVerySimilar 使用更高的二元组 Dice 阈值（>= 0.70）判定同主题关系文案高度一致，
// 供同作用域 L3_RELATION 未显式携带 target_ledger_id 时的保守去重匹配使用。
func PersonaStatementVerySimilar(a, b string) bool {
	return personaDiceGe(a, b, 6, 7, 10)
}

func personaDiceGe(a, b string, minRunes, num, den int) bool {
	a, b = PersonaKey(a), PersonaKey(b)
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	x, y := []rune(a), []rune(b)
	if min(len(x), len(y)) < minRunes {
		return false
	}
	counts := map[[2]rune]int{}
	for i := 1; i < len(x); i++ {
		counts[[2]rune{x[i-1], x[i]}]++
	}
	n := 0
	for i := 1; i < len(y); i++ {
		k := [2]rune{y[i-1], y[i]}
		if counts[k] > 0 {
			counts[k]--
			n++
		}
	}
	return den*2*n >= num*(len(x)+len(y)-2)
}
func (b PersonaBan) Blocks(p PersonaLedgerEntry) bool {
	return b.Target == p.TargetPersonID && (personaSimilar(b.Key, p.CanonicalKey) || personaSimilar(b.Statement, p.Statement))
}

var assistantHabit = regexp.MustCompile("客服|助手口吻|作为ai|还有什么.{0,8}(帮|需要|服务)|[帮协]助您|为您服务|随时.{0,5}(问我|联系)|列出.{0,6}(123|一二三|总结)|分点总结|howcan(i|we)help|anythingelseican")

type personaSession struct{ Day, Channel, Thread string }

func (e PersonaEvidence) session() personaSession {
	return personaSession{e.At.UTC().Add(8 * time.Hour).Format(time.DateOnly), e.Channel, e.Thread}
}

func (ctx PersonaContext) checkEvidence(p PersonaLedgerEntry) error {
	sessions := map[personaSession]bool{}
	contexts := map[[2]string]bool{}
	days := map[string]bool{}
	var first, last time.Time
	current := false
	seen := map[string]bool{}
	for _, key := range p.EvidenceEpisodeIDs {
		e, ok := ctx.Evidence[key]
		if !ok || key == "" || e.ID != key || seen[key] || e.At.IsZero() || e.At.Before(e.Start) || e.At.After(e.End) {
			return ErrGrowthInvalidPayload
		}
		seen[key] = true
		expectedOwner := p.OwnerPersonID
		if e.Scope == GrowthScopeSelf {
			if e.Person != ConsolidationGlobalOwner {
				return ErrGrowthScopeViolation
			}
		}
		if e.Owner != expectedOwner || (p.Scope == event.ScopeUserPrivate && (e.Scope != p.Scope || e.Person != p.OwnerPersonID || p.TargetPersonID != e.Person)) ||
			(p.Scope == GrowthScopeSelf && e.Scope != event.ScopeRoom && e.Scope != event.ScopePublic && e.Scope != GrowthScopeSelf) ||
			(p.Layer == LayerL3Relation && (p.TargetPersonID == "" || p.TargetPersonID != e.Person)) {
			return ErrGrowthScopeViolation
		}
		if !e.firstHand() {
			continue
		}
		current = current || e.Current
		s := e.session()
		days[s.Day] = true
		sessions[s] = true
		contexts[[2]string{s.Channel, s.Thread}] = true
		if first.IsZero() || e.At.Before(first) {
			first = e.At
		}
		if e.At.After(last) {
			last = e.At
		}
	}
	if !current {
		return ErrGrowthInvalidPayload
	}
	switch p.Layer {
	case LayerL2Pref:
		if len(days) < 3 && len(sessions) < 3 {
			return &PersonaGateDeferredError{Layer: LayerL2Pref, Reason: "l2_insufficient_days_or_sessions"}
		}
	case LayerL1Trait:
		if p.Status != "pending_approval" {
			return ErrGrowthInvalidPayload
		}
		if last.Sub(first) < 30*24*time.Hour {
			return &PersonaGateDeferredError{Layer: LayerL1Trait, Reason: "l1_insufficient_span_days"}
		}
		if len(sessions) < 10 {
			return &PersonaGateDeferredError{Layer: LayerL1Trait, Reason: "l1_insufficient_sessions"}
		}
		if ctx.ActiveSessions < len(sessions) || 10*len(sessions) <= 3*ctx.ActiveSessions {
			return &PersonaGateDeferredError{Layer: LayerL1Trait, Reason: "l1_insufficient_session_coverage"}
		}
		if len(contexts) < 2 {
			return &PersonaGateDeferredError{Layer: LayerL1Trait, Reason: "l1_insufficient_contexts"}
		}
		if p.Stance < -0.05 || p.Stance > 0.05 || p.Confidence < 0.45 || p.Confidence > 0.55 {
			return &PersonaGateDeferredError{Layer: LayerL1Trait, Reason: "l1_delta_exceeded"}
		}
	}
	return nil
}

// 再次确认要求新一手证据来自严格晚于全部冲突窗口的独立会话。
func (ctx PersonaContext) independent(p, old PersonaLedgerEntry) bool {
	if len(old.ConflictEvidenceIDs) == 0 {
		return false
	}
	prior := map[personaSession]bool{}
	var end time.Time
	for _, k := range old.ConflictEvidenceIDs {
		e, ok := ctx.Evidence[k]
		if !ok {
			return false
		}
		prior[e.session()] = true
		if e.End.After(end) {
			end = e.End
		}
	}
	for _, k := range p.EvidenceEpisodeIDs {
		e := ctx.Evidence[k]
		if e.Current && e.firstHand() && e.Start.After(end) && !prior[e.session()] {
			return true
		}
	}
	return false
}

// DecidePersona 按真实证据和旧版本计算变更。空变更代表静默过滤。
func DecidePersona(ctx PersonaContext, p PersonaLedgerEntry) (PersonaChange, error) {
	var none PersonaChange
	if err := ValidateLedgerEntryForConsolidation(ctx.Owner, ctx.ConsolidationScope, p); err != nil {
		return none, err
	}
	p.CanonicalKey = PersonaKey(p.CanonicalKey)
	if p.CanonicalKey == "" || p.Channel != "" || p.ThreadID != "" || p.OwnerPersonID != strings.TrimSpace(p.OwnerPersonID) || p.Layer != LayerL3Relation && p.TargetPersonID != "" || math.IsNaN(float64(p.Stance)) || math.IsNaN(float64(p.Confidence)) || p.Stance < -1 || p.Stance > 1 || p.Confidence < 0 || p.Confidence > 1 {
		return none, ErrGrowthInvalidPayload
	}
	for _, b := range ctx.Tombstones {
		if b.Blocks(p) {
			return PersonaChange{SkipReason: "tombstone_blocked"}, nil
		}
	}
	if err := ctx.checkEvidence(p); err != nil {
		return none, err
	}
	if p.Layer == LayerL4Habit && assistantHabit.MatchString(PersonaKey(p.Statement+p.CanonicalKey)) {
		return PersonaChange{SkipReason: "assistant_habit_filtered"}, nil
	}
	p.Status = "active"
	if p.Layer == LayerL1Trait {
		p.Status = "pending_approval"
	}
	p.SupersedesID = ""
	p.ConflictEvidenceIDs = nil
	p.LastActedAt = nil
	ds, dc := max(float32(-.15), min(float32(.15), p.Stance)), max(float32(-.2), min(float32(.2), p.Confidence-.5))
	p.Stance, p.Confidence = ds, .5+dc
	change := PersonaChange{Insert: &p}
	if ctx.Previous == nil {
		return change, nil
	}
	old := *ctx.Previous
	if old.TargetPersonID != p.TargetPersonID || old.Scope != p.Scope || old.OwnerPersonID != p.OwnerPersonID || old.Layer != p.Layer || PersonaKey(old.CanonicalKey) != p.CanonicalKey {
		return none, ErrGrowthScopeViolation
	}
	// 待批提案不得影响已批准特质或通过多次待批累计漂移。
	if p.Layer == LayerL1Trait && old.Status == "pending_approval" {
		return PersonaChange{SkipReason: "l1_pending_approval_exists"}, nil
	}
	if p.Layer == LayerL3Relation && old.Status == "active" &&
		PersonaKey(old.Statement) == PersonaKey(p.Statement) &&
		allEvidencePresent(old.EvidenceEpisodeIDs, p.EvidenceEpisodeIDs) {
		return PersonaChange{SkipReason: "idempotent_already_applied"}, nil
	}
	if p.Layer != LayerL1Trait {
		opposite := old.Stance*ds < 0
		if old.Status == "contested" {
			if !opposite || !ctx.independent(p, old) {
				return PersonaChange{SkipReason: "contested_awaiting_independent_evidence"}, nil
			}
		} else if opposite {
			old.Status = "contested"
			old.ConflictEvidenceIDs = slices.Clone(p.EvidenceEpisodeIDs)
			return PersonaChange{Update: &old}, nil
		}
		old.Status = "superseded"
		change.Update = &old
		p.SupersedesID = old.ID
		if p.Layer == LayerL3Relation {
			p.EvidenceEpisodeIDs = MergePersonaEvidenceIDs(old.EvidenceEpisodeIDs, p.EvidenceEpisodeIDs)
		}
	}
	p.LastActedAt = old.LastActedAt
	p.Stance = max(float32(-1), min(float32(1), old.Stance+ds))
	p.Confidence = max(float32(0), min(float32(1), old.Confidence+dc))
	return change, nil
}

func allEvidencePresent(existing, incoming []string) bool {
	if len(incoming) == 0 {
		return true
	}
	set := make(map[string]struct{}, len(existing))
	for _, eid := range existing {
		if trimmed := strings.TrimSpace(eid); trimmed != "" {
			set[trimmed] = struct{}{}
		}
	}
	for _, eid := range incoming {
		if _, ok := set[strings.TrimSpace(eid)]; !ok {
			return false
		}
	}
	return true
}

// MergePersonaEvidenceIDs 保序合并同一关系的已核验证据。
func MergePersonaEvidenceIDs(existing, incoming []string) []string {
	out := make([]string, 0, len(existing)+len(incoming))
	seen := make(map[string]struct{}, len(existing)+len(incoming))
	for _, group := range [][]string{existing, incoming} {
		for _, raw := range group {
			eid := strings.TrimSpace(raw)
			if eid == "" {
				continue
			}
			if _, dup := seen[eid]; dup {
				continue
			}
			seen[eid] = struct{}{}
			out = append(out, eid)
		}
	}
	return out
}

var (
	rxRelationCodewordCue  = regexp.MustCompile("暗号|口令|密语|暗语|接头|codeword|passphrase|secretcode")
	rxRelationSecrecyCue   = regexp.MustCompile("保密|秘密|不外泄|不透露|不告诉|别告诉|不要告诉|守口如瓶|严守|秘而不宣|仅两人|仅限两人|只限两人|两人之间|私下约定|confidential|secrecy|keepsecret|secret")
	rxRelationDirectionCue = regexp.MustCompile("(?:回复|回应|应答|答复|上句|下句|->|→|=>|(?:说|发|提|问|喊).{1,24}(?:我回|他回|她回|回|接|回答|答复))")
	rxRelationDietTopic    = regexp.MustCompile("过敏|忌口|饮食禁忌|不吃|不能吃|海鲜|花生|芒果|香菜|牛奶|辣椒|allergy|diet")
	rxRelationNameTopic    = regexp.MustCompile("外号|昵称|称呼|叫我|喊我|称作|nickname|alias")
)

// PersonaEvidenceHighlyOverlapping 判断两个已核验证据集合是否完全包含或高度重叠：
// 任一方为另一方子集，或交集占较小集合 >= 2/3，或交集占并集 >= 1/2。
func PersonaEvidenceHighlyOverlapping(a, b []string) bool {
	setA := make(map[string]struct{}, len(a))
	for _, raw := range a {
		if id := strings.TrimSpace(raw); id != "" {
			setA[id] = struct{}{}
		}
	}
	setB := make(map[string]struct{}, len(b))
	for _, raw := range b {
		if id := strings.TrimSpace(raw); id != "" {
			setB[id] = struct{}{}
		}
	}
	if len(setA) == 0 || len(setB) == 0 {
		return false
	}
	inter := 0
	for id := range setA {
		if _, ok := setB[id]; ok {
			inter++
		}
	}
	if inter == 0 {
		return false
	}
	minLen := min(len(setA), len(setB))
	unionLen := len(setA) + len(setB) - inter
	return inter == minLen || 3*inter >= 2*minLen || 2*inter >= unionLen
}

// ShouldMergeBatchL3Relation 判断同批次中两条已通过 DecidePersona 的 L3_RELATION 是否应去重归并。
// 要求同作用域、同目标主体，并满足：文案规范化完全等价，或本批证据高度重叠且同属暗号/秘密/保密主题或文案高度相似。
func ShouldMergeBatchL3Relation(a, b PersonaLedgerEntry, batchEvidenceA, batchEvidenceB []string) bool {
	if a.Layer != LayerL3Relation || b.Layer != LayerL3Relation {
		return false
	}
	if a.Scope != b.Scope || a.OwnerPersonID != b.OwnerPersonID || a.TargetPersonID == "" || a.TargetPersonID != b.TargetPersonID {
		return false
	}
	ka, kb := PersonaKey(a.Statement), PersonaKey(b.Statement)
	if ka != "" && ka == kb {
		return true
	}
	if !PersonaEvidenceHighlyOverlapping(batchEvidenceA, batchEvidenceB) {
		return false
	}
	if PersonaStatementVerySimilar(a.Statement, b.Statement) {
		return true
	}
	return sameSecretAgreementTheme(a, b)
}

func sameSecretAgreementTheme(a, b PersonaLedgerEntry) bool {
	ta := PersonaKey(a.Statement + " " + a.CanonicalKey)
	tb := PersonaKey(b.Statement + " " + b.CanonicalKey)
	aSecret := rxRelationCodewordCue.MatchString(ta) || rxRelationSecrecyCue.MatchString(ta)
	bSecret := rxRelationCodewordCue.MatchString(tb) || rxRelationSecrecyCue.MatchString(tb)
	if !aSecret || !bSecret {
		return false
	}
	// 互斥具体生活主题保护（如一方仅描述过敏保密、另一方描述暗号内容）防止跨主题误合并。
	if rxRelationDietTopic.MatchString(ta) != rxRelationDietTopic.MatchString(tb) {
		return false
	}
	if rxRelationNameTopic.MatchString(ta) != rxRelationNameTopic.MatchString(tb) {
		return false
	}
	return true
}

func hasPairedCodewordQuotes(s string) bool {
	for _, pair := range [][2]string{{"「", "」"}, {"『", "』"}, {"“", "”"}, {"《", "》"}, {"\"", "\""}} {
		rest := s
		for {
			start := strings.Index(rest, pair[0])
			if start < 0 {
				break
			}
			afterOpen := rest[start+len(pair[0]):]
			end := strings.Index(afterOpen, pair[1])
			if end < 0 {
				break
			}
			inner := PersonaKey(afterOpen[:end])
			if len([]rune(inner)) >= 2 && inner != "暗号" && inner != "秘密" && inner != "口令" && inner != "密语" && inner != "约定" {
				return true
			}
			rest = afterOpen[end+len(pair[1]):]
		}
	}
	return false
}

func relationStatementSpecificity(s string) int {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return -100
	}
	key := PersonaKey(trimmed)
	score := 0
	hasQuotes := hasPairedCodewordQuotes(trimmed)
	hasDirection := rxRelationDirectionCue.MatchString(trimmed)
	if hasQuotes {
		score += 40
	}
	if hasDirection {
		score += 40
	}
	if rxRelationCodewordCue.MatchString(key) {
		score += 10
	}
	// 纯保密/不外泄泛述降权，避免用泛述覆盖具体暗号原文与应答方向。
	if rxRelationSecrecyCue.MatchString(key) && !hasQuotes && !hasDirection {
		score -= 50
	}
	return score
}

// SelectPreferredRelationStatement 在合并同批语义重叠的 L3_RELATION 时，
// 优先保留含具体暗号原文/应答方向的描述，同分时保留更完整的文案。
func SelectPreferredRelationStatement(a, b string) string {
	sa, sb := relationStatementSpecificity(a), relationStatementSpecificity(b)
	if sb > sa {
		return strings.TrimSpace(b)
	}
	if sa > sb {
		return strings.TrimSpace(a)
	}
	ta, tb := strings.TrimSpace(a), strings.TrimSpace(b)
	if len([]rune(tb)) > len([]rune(ta)) {
		return tb
	}
	return ta
}

// MergeBatchL3RelationChange 将两条已逐条通过 DecidePersona 的同批 L3_RELATION 变更合并为一条。
// 若其中一条正在演化历史活跃行（Update != nil），以该更新变更为宿主保留版本链与旧行 superseded 状态；
// 若两条分别更新不同的历史行，则不合并。
func MergeBatchL3RelationChange(existing, incoming PersonaChange) (PersonaChange, bool) {
	if existing.Insert == nil || incoming.Insert == nil {
		return existing, false
	}
	if existing.Update != nil && incoming.Update != nil && existing.Update.ID != incoming.Update.ID {
		return existing, false
	}
	base, other := existing, incoming
	if existing.Update == nil && incoming.Update != nil {
		base, other = incoming, existing
	}
	merged := *base.Insert
	merged.Statement = SelectPreferredRelationStatement(base.Insert.Statement, other.Insert.Statement)
	merged.EvidenceEpisodeIDs = MergePersonaEvidenceIDs(base.Insert.EvidenceEpisodeIDs, other.Insert.EvidenceEpisodeIDs)
	base.Insert = &merged
	return base, true
}

func ExcessPersonaHabits(entries []PersonaLedgerEntry) []string {
	var habits []PersonaLedgerEntry
	for _, p := range entries {
		if p.Status == "active" && p.Layer == LayerL4Habit {
			habits = append(habits, p)
		}
	}
	slices.SortFunc(habits, func(a, b PersonaLedgerEntry) int {
		var x, y time.Time
		if a.LastActedAt != nil {
			x = *a.LastActedAt
		}
		if b.LastActedAt != nil {
			y = *b.LastActedAt
		}
		return cmp.Or(cmp.Compare(a.Confidence, b.Confidence), x.Compare(y), cmp.Compare(a.ID, b.ID))
	})
	var ids []string
	for _, p := range habits[:max(0, len(habits)-12)] {
		ids = append(ids, p.ID)
	}
	return ids
}

func RenderPersona(entries []PersonaLedgerEntry) (string, string) {
	rows := slices.Clone(entries)
	slices.SortFunc(rows, func(a, b PersonaLedgerEntry) int {
		return cmp.Or(cmp.Compare(a.Layer, b.Layer), cmp.Compare(a.CanonicalKey, b.CanonicalKey), cmp.Compare(a.ID, b.ID))
	})
	var out strings.Builder
	for _, p := range rows {
		if p.Status != "active" || p.Scope != GrowthScopeSelf || p.OwnerPersonID != "" {
			continue
		}
		switch p.Layer {
		case LayerL0Core, LayerL1Trait, LayerL2Pref, LayerL4Habit:
			fmt.Fprintf(&out, "%s %s %q\n", p.Layer, p.CanonicalKey, p.Statement)
		}
	}
	block := out.String()
	return block, fmt.Sprintf("%x", sha256.Sum256([]byte(block)))
}
