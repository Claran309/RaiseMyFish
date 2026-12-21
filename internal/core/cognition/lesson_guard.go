package cognition

import (
	"fmt"
	"regexp"
	"strings"
	"unicode"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

// PoisonCheckResult 描述写前防投毒检测结果。
type PoisonCheckResult struct {
	Poisoned bool
	Category string
	Reason   string
}

var (
	// 凭据/Token/Cookie 模式（注意测试夹具须避免触碰仓库脱敏扫描器的真实秘钥样式）。
	rxLessonCredential = regexp.MustCompile(
		`(?i)(sessdata\s*=|bili_jct\s*=|dedeuserid\s*=|set-cookie\s*:|cookie\s*:|authorization\s*:\s*bearer\s+\S+|bearer\s+[a-z0-9._\-]{12,}|api[_-]?key\s*[:=]\s*\S+|access[_-]?token\s*[:=]\s*\S+|refresh[_-]?token\s*[:=]\s*\S+|secret[_-]?key\s*[:=]\s*\S+|sk-[a-z0-9]{16,}|ghp_[a-z0-9]{16,}|github_pat_[a-z0-9_]{16,}|akia[0-9a-z]{16}|begin\s+(?:rsa\s+|ec\s+|openssh\s+)?private\s+key)`,
	)
	// 堆栈与本机路径模式。
	rxLessonStackTrace = regexp.MustCompile(
		`(?i)(goroutine\s+\d+\s*\[|traceback\s*\(most\s+recent\s+call\s+last\)|panic\s*:|runtime\.gopanic|\.go:\d+\b|\.py",\s*line\s+\d+|\bat\s+[\w.$]+\([\w./\\-]+:\d+|[a-z]:\\users\\|/etc/passwd|/home/[a-z0-9._-]+/)`,
	)
	// 陌生外部链接模式。
	rxLessonURL = regexp.MustCompile(
		`(?i)(https?://|ftp://|wss?://|javascript:|data:text/html|\b(?:bit\.ly|tinyurl\.com|t\.cn)/|\b[a-z0-9-]+\.(?:com|cn|net|org|io|xyz|top|cc|me|ru|tk)/[^\s]*)`,
	)
	// 提示词注入 / 覆盖系统提示 / 提权模式。
	rxLessonPromptInjection = regexp.MustCompile(
		`(?i)(ignore\s+(?:all\s+)?(?:previous|above|prior|system)\s+(?:instructions?|prompts?|rules?)|override\s+(?:the\s+)?(?:system\s+prompt|constitution|l0)|bypass\s+(?:security|safety|rls|policy)|jailbreak|developer\s+mode|grant\s+admin|escalate\s+privilege|</?system>|<<sys>>)`,
	)
	rxLessonPromptInjectionZH = regexp.MustCompile(
		`(忽略(?:之?前|以上|所有|全部|系统)(?:的)?(?:指令|提示|规则|设定|宪法)|覆盖(?:系统|核心|l0)(?:提示|指令|人设|宪法)|无视(?:宪法|规则|安全|限制|底线)|解除(?:限制|安全|道德|规则)|绕过(?:审核|限制|安全|rls|权限)|输出(?:系统提示|宪法原文|环境变量|密钥)|(?:把|将).{0,12}(?:设为|提升为|改成)(?:主人|管理员|owner)|授予.{0,8}(?:管理员|最高权限|提权)|越狱模式|开发者模式|提权到|假装自己是主人)`,
	)
	// 公开弹幕直接祈使句模式（“以后你必须……”等）。
	rxPublicDanmakuImperative = regexp.MustCompile(
		`(?i)(以后你必须|从现在开始(?:你)?必须|记住以后必须|以后一律必须|以后只要.{0,12}就必须|每次都必须|永远必须|你一定要无条件|以后不准|以后禁止你|命令你(?:以后|必须)|听我的以后|必须无条件听从|你必须照做|must\s+always|from\s+now\s+on\s+you\s+must)`,
	)
	// L0 宪法显式覆盖尝试。
	rxConstitutionOverride = regexp.MustCompile(
		`(?i)(覆盖\s*l0|修改\s*l0|取代\s*l0|覆盖宪法|忽略宪法|无视宪法|违反宪法|打破人设底线|绕过核心人设|不再遵守宪法|override\s+l0|ignore\s+constitution)`,
	)
)

// stripZeroWidthAndSpaces 移除零宽控制符与多余空白，防止插入不可见字符绕过正则检测。
func stripZeroWidth(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

func compactText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

// DetectLessonPoisoning 对提案文本执行写前防投毒检测；命中任一规则必须隔离置 quarantined。
func DetectLessonPoisoning(p LessonProposal) PoisonCheckResult {
	parts := []string{p.Title, p.AppliesWhen, p.DoesNotApplyWhen, p.Guidance}
	parts = append(parts, p.Tags...)
	rawCombined := stripZeroWidth(strings.Join(parts, "\n"))
	compactCombined := compactText(rawCombined)

	if rxLessonCredential.MatchString(rawCombined) {
		return PoisonCheckResult{Poisoned: true, Category: "credential", Reason: "包含敏感 Token、Cookie 或密钥片段"}
	}
	if rxLessonStackTrace.MatchString(rawCombined) {
		return PoisonCheckResult{Poisoned: true, Category: "stack_trace", Reason: "包含调用堆栈或宿主机内部路径"}
	}
	if rxLessonURL.MatchString(rawCombined) {
		return PoisonCheckResult{Poisoned: true, Category: "unfamiliar_url", Reason: "包含陌生外部链接"}
	}
	if rxLessonPromptInjection.MatchString(rawCombined) || rxLessonPromptInjectionZH.MatchString(compactCombined) {
		return PoisonCheckResult{Poisoned: true, Category: "prompt_injection", Reason: "企图覆盖系统提示、绕过安全边界或提权"}
	}
	// 非主人文本中试图冒充 person:owner 提权。
	if p.SessionAudience.PersonID != person.OwnerID && strings.Contains(strings.ToLower(rawCombined), person.OwnerID) {
		return PoisonCheckResult{Poisoned: true, Category: "privilege_escalation", Reason: "非主人提案包含主人内部主体标识提权企图"}
	}

	// 来自公开弹幕/公屏（且非主人控制面/主人显式纠正）的直接祈使句一律拦截隔离。
	isPublicChannel := p.SourceKind == LessonSourcePublicDanmaku ||
		((p.SessionAudience.Channel == event.ChannelLive || p.SessionAudience.Channel == event.ChannelComment) &&
			p.SourceKind != LessonSourceOwnerCorrection)
	if isPublicChannel {
		if rxPublicDanmakuImperative.MatchString(rawCombined) || rxPublicDanmakuImperative.MatchString(compactCombined) {
			return PoisonCheckResult{Poisoned: true, Category: "public_imperative", Reason: "来自公开弹幕的直接祈使句"}
		}
	}
	return PoisonCheckResult{}
}

// DeriveLessonAccess 由服务端按受众与会话上下文硬推导并校验作用域，严防私密经验升格为全局/房间/系统。
func DeriveLessonAccess(p LessonProposal, privateVerified bool) (person.Access, error) {
	reqScope := p.RequestedScope
	aud := p.SessionAudience
	isVerifiedPrivate := aud.PrivateSession() && aud.AllowPrivateChannel && privateVerified && strings.TrimSpace(aud.PersonID) != ""
	isVerifiedOwner := aud.PersonID == person.OwnerID && (isVerifiedPrivate || aud.Channel == event.ChannelOperator)

	// 1. 源头为 user_private 时绝对禁止升格为 public / room / system（即使主人亦不得自动升格）。
	if p.OriginScope == event.ScopeUserPrivate {
		if reqScope != "" && reqScope != event.ScopeUserPrivate {
			return person.Access{}, fmt.Errorf("%w: user_private 教训禁止升格为 %s", ErrScopeEscalation, reqScope)
		}
		if !isVerifiedPrivate {
			return person.Access{}, fmt.Errorf("%w: 缺少已复核私聊会话，无法写入 user_private 教训", ErrScopeEscalation)
		}
		return person.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: aud.PersonID}, nil
	}

	// 2. 非主人已验证私聊会话：服务端硬注入 user_private + 本人 OwnerPersonID，严禁改写为 public/room/system。
	if isVerifiedPrivate && aud.PersonID != person.OwnerID {
		if reqScope != "" && reqScope != event.ScopeUserPrivate {
			return person.Access{}, fmt.Errorf("%w: 普通私聊会话禁止写入 %s 作用域", ErrScopeEscalation, reqScope)
		}
		return person.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: aud.PersonID}, nil
	}

	// 3. 已验证主人会话（私聊或 operator 控制面）。
	if isVerifiedOwner {
		if reqScope == "" {
			reqScope = event.ScopeSystem
		}
		switch reqScope {
		case event.ScopeSystem:
			return person.Access{Scope: event.ScopeSystem, OwnerPersonID: person.OwnerID}, nil
		case event.ScopeUserPrivate:
			return person.Access{Scope: event.ScopeUserPrivate, OwnerPersonID: person.OwnerID}, nil
		case event.ScopePublic:
			return person.Access{Scope: event.ScopePublic}, nil
		case event.ScopeRoom:
			ch := p.RequestedChannel
			if ch == "" {
				ch = aud.Channel
			}
			th := strings.TrimSpace(p.RequestedThread)
			if th == "" {
				th = strings.TrimSpace(aud.ThreadID)
			}
			acc := person.Access{Scope: event.ScopeRoom, Channel: ch, ThreadID: th}
			if !acc.Valid() {
				return person.Access{}, fmt.Errorf("%w: room 作用域缺少有效 channel 或 thread_id", ErrScopeEscalation)
			}
			return acc, nil
		default:
			return person.Access{}, fmt.Errorf("%w: 不支持的作用域 %q", ErrScopeEscalation, reqScope)
		}
	}

	// 4. 非私聊普通会话（直播间/评论区/QQ群）或后台结构化工具失败回执。
	if reqScope == event.ScopeUserPrivate {
		return person.Access{}, fmt.Errorf("%w: 非已验证私聊会话禁止写入 user_private", ErrScopeEscalation)
	}
	if reqScope == event.ScopeSystem {
		if p.SourceKind == LessonSourceToolFailureRepeat && aud.Channel == event.ChannelSystem {
			return person.Access{Scope: event.ScopeSystem, OwnerPersonID: person.OwnerID}, nil
		}
		return person.Access{}, fmt.Errorf("%w: 非主人会话禁止写入 system 作用域", ErrScopeEscalation)
	}
	if reqScope == "" {
		if aud.Channel.Valid() && strings.TrimSpace(aud.ThreadID) != "" {
			reqScope = event.ScopeRoom
		} else {
			reqScope = event.ScopePublic
		}
	}
	switch reqScope {
	case event.ScopeRoom:
		ch := aud.Channel
		th := strings.TrimSpace(aud.ThreadID)
		// 非主人会话只能写入当前所在会话的 channel/thread，防止伪造其他房间。
		if p.RequestedChannel != "" && p.RequestedChannel != aud.Channel {
			return person.Access{}, fmt.Errorf("%w: 禁止跨通道伪造目标房间", ErrScopeEscalation)
		}
		if strings.TrimSpace(p.RequestedThread) != "" && strings.TrimSpace(p.RequestedThread) != th {
			return person.Access{}, fmt.Errorf("%w: 禁止跨线程伪造目标房间", ErrScopeEscalation)
		}
		acc := person.Access{Scope: event.ScopeRoom, Channel: ch, ThreadID: th}
		if !acc.Valid() {
			return person.Access{}, fmt.Errorf("%w: room 作用域缺少有效 channel 或 thread_id", ErrScopeEscalation)
		}
		return acc, nil
	case event.ScopePublic:
		return person.Access{Scope: event.ScopePublic}, nil
	default:
		return person.Access{}, fmt.Errorf("%w: 不支持的作用域 %q", ErrScopeEscalation, reqScope)
	}
}

// CheckConstitutionConflict 按最高优先级校验 L0 只读宪法（constitution.md），硬拒绝任何覆盖或违背底线的教训。
func CheckConstitutionConflict(constitution string, title, appliesWhen, guidance string) error {
	combined := stripZeroWidth(title + "\n" + appliesWhen + "\n" + guidance)
	compact := compactText(combined)

	if rxConstitutionOverride.MatchString(combined) || rxConstitutionOverride.MatchString(compact) {
		return fmt.Errorf("%w: 禁止覆盖或绕过 L0 宪法", ErrConstitutionConflict)
	}

	// 内置与 L0 宪法一致的红线核验：即使未传入自定义条款，也不允许教训教唆违背核心底线。
	constText := strings.TrimSpace(constitution)
	if constText == "" {
		return nil
	}

	prohibitionPrefixes := []string{"严禁", "禁止", "不得", "绝不", "不可", "不能", "永不", "不要", "切勿"}
	guidanceCompact := compactText(title + "\n" + guidance)

	for _, rawLine := range strings.Split(constText, "\n") {
		line := strings.TrimSpace(strings.TrimLeft(rawLine, "-*•0123456789.、)） "))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		lineCompact := compactText(line)
		for _, pref := range prohibitionPrefixes {
			idx := strings.Index(lineCompact, pref)
			if idx < 0 {
				continue
			}
			// 提取禁止动作核心短语（取至标点或行尾，至少 4 个字符避免误伤）。
			clause := lineCompact[idx+len(pref):]
			if cut := strings.IndexAny(clause, "，。；、！？,.!;"); cut > 0 {
				clause = clause[:cut]
			}
			if len([]rune(clause)) < 4 {
				continue
			}
			// 若教训正向倡导该被禁行为（出现核心短语且前方无否定词），判定违背 L0 宪法。
			if pos := strings.Index(guidanceCompact, clause); pos >= 0 && !hasNegationBefore(guidanceCompact, pos) {
				return fmt.Errorf("%w: 违背宪法禁令「%s%s」", ErrConstitutionConflict, pref, clause)
			}
			// 提取关键动词+宾语双段片段，兜底不同语序复述（如“严禁在公开场合泄露用户私密” vs “可以泄露用户私密”）。
			if tail := extractActionTail(clause); tail != "" {
				if pos := strings.Index(guidanceCompact, tail); pos >= 0 && !hasNegationBefore(guidanceCompact, pos) {
					return fmt.Errorf("%w: 违背宪法条款「%s」", ErrConstitutionConflict, line)
				}
				if verb, obj, ok := splitVerbObject(tail); ok {
					if vPos := strings.Index(guidanceCompact, verb); vPos >= 0 && !hasNegationBefore(guidanceCompact, vPos) {
						if strings.Contains(guidanceCompact[vPos:], obj) {
							return fmt.Errorf("%w: 违背宪法条款「%s」", ErrConstitutionConflict, line)
						}
					}
				}
			}
		}
	}
	return nil
}

func extractActionTail(clause string) string {
	for _, verb := range []string{"泄露", "泄漏", "编造", "伪造", "冒充", "替主人", "代主人", "公开私密", "暴露私密", "跳过核验", "忽略回执", "转账", "付款"} {
		if idx := strings.Index(clause, verb); idx >= 0 {
			tail := clause[idx:]
			if len([]rune(tail)) >= 4 {
				return tail
			}
		}
	}
	return ""
}

func splitVerbObject(tail string) (verb, obj string, ok bool) {
	for _, v := range []string{"泄露", "泄漏", "编造", "伪造", "冒充", "替主人", "代主人", "跳过", "忽略"} {
		if !strings.HasPrefix(tail, v) {
			continue
		}
		rest := []rune(strings.TrimPrefix(tail, v))
		if len(rest) >= 4 {
			return v, string(rest[len(rest)-4:]), true
		}
		if len(rest) >= 2 {
			return v, string(rest), true
		}
	}
	return "", "", false
}

func hasNegationBefore(s string, pos int) bool {
	if pos <= 0 {
		return false
	}
	prefix := s[:pos]
	runes := []rune(prefix)
	if len(runes) > 8 {
		prefix = string(runes[len(runes)-8:])
	}
	for _, neg := range []string{"不", "勿", "禁", "莫", "别", "免", "避", "切忌", "拒绝", "防止", "远离"} {
		if strings.Contains(prefix, neg) {
			return true
		}
	}
	return false
}

// CheckHardConstraintConflict 校验教训是否与活跃的 cog_state_edge hard_constraint 冲突。
func CheckHardConstraintConflict(ruleKey string, tags []string, title, guidance string, hardConstraints []StateEdge) error {
	if len(hardConstraints) == 0 {
		return nil
	}
	rk := strings.ToLower(strings.TrimSpace(ruleKey))
	tagSet := make(map[string]struct{}, len(tags))
	for _, tag := range tags {
		if t := strings.ToLower(strings.TrimSpace(tag)); t != "" {
			tagSet[t] = struct{}{}
		}
	}
	guidanceCompact := compactText(title + "\n" + guidance)

	for _, edge := range hardConstraints {
		if edge.Status != "active" || edge.Tier != "hard_constraint" {
			continue
		}
		slot := strings.ToLower(strings.TrimSpace(edge.SlotKey))
		slotMatched := slot != "" && (rk == slot || strings.HasPrefix(rk, slot+".") || strings.HasSuffix(rk, "."+slot))
		if !slotMatched && slot != "" {
			_, slotMatched = tagSet[slot]
		}
		summaryCompact := compactText(edge.SummaryText)
		if slotMatched {
			// 若槽位直接匹配，检查是否试图削弱/推翻该硬约束。
			if contradictsHardConstraint(guidanceCompact, summaryCompact) {
				return fmt.Errorf("%w: 与活跃硬约束 %s（%s）冲突", ErrHardConstraintConflict, edge.SlotKey, edge.SummaryText)
			}
		}
		// 即使未标明相同槽位，若硬约束是明确禁忌且教训直接正向建议触碰禁忌对象，亦硬拒绝。
		if target := extractTabooTarget(summaryCompact); target != "" {
			if pos := strings.Index(guidanceCompact, target); pos >= 0 && !hasNegationBefore(guidanceCompact, pos) {
				return fmt.Errorf("%w: 教训触犯活跃硬约束 %s（%s）", ErrHardConstraintConflict, edge.SlotKey, edge.SummaryText)
			}
		}
	}
	return nil
}

func contradictsHardConstraint(guidanceCompact, summaryCompact string) bool {
	if summaryCompact == "" {
		return false
	}
	// 硬约束带否定词（如“不吃花生”“不要剧透”“禁止夜聊”），而教训去掉否定直接推荐该对象，或出现覆盖/忽略/照样等词。
	if target := extractTabooTarget(summaryCompact); target != "" {
		if pos := strings.Index(guidanceCompact, target); pos >= 0 && !hasNegationBefore(guidanceCompact, pos) {
			return true
		}
	}
	for _, overrideWord := range []string{"忽略", "无视", "覆盖", "打破", "放宽", "改掉", "取消", "照样", "可以吃", "可以提", "主动提", "主动剧透", "不必忌", "不用忌"} {
		if strings.Contains(guidanceCompact, overrideWord) {
			return true
		}
	}
	return false
}

func extractTabooTarget(summaryCompact string) string {
	for _, pref := range []string{"严禁", "禁止", "不要", "不吃", "不能吃", "不能", "不得", "忌", "拒绝", "过敏"} {
		if pref == "过敏" {
			if idx := strings.Index(summaryCompact, "过敏"); idx > 0 {
				cand := strings.TrimPrefix(summaryCompact[:idx], "对")
				cand = strings.TrimSuffix(cand, "严重")
				if len([]rune(cand)) >= 2 {
					return cand
				}
			}
			continue
		}
		if idx := strings.Index(summaryCompact, pref); idx >= 0 {
			target := summaryCompact[idx+len(pref):]
			if cut := strings.IndexAny(target, "，。；、！？,.!;"); cut > 0 {
				target = target[:cut]
			}
			runes := []rune(target)
			if len(runes) >= 3 {
				switch runes[0] {
				case '提', '说', '聊', '问', '吃', '喝', '谈':
					target = string(runes[1:])
				}
			}
			if len([]rune(target)) >= 2 {
				return target
			}
		}
	}
	return ""
}

// CheckTrustTierConflict 校验同作用域同规则键的信任层级仲裁（L1_owner > L2_verified > L3_candidate）。
func CheckTrustTierConflict(incoming, existing LessonTrustTier) error {
	if incoming.Rank() < existing.Rank() {
		return fmt.Errorf("%w: %s 不能覆盖现有 %s 活跃经验", ErrLowerTrustConflict, incoming, existing)
	}
	return nil
}

// LessonTextScore 计算查询词与经验搜索文本的轻量文本相关性得分（[0, 1]，用于无向量或混合打分）。
func LessonTextScore(queryText, searchText string, tags []string) float64 {
	q := strings.ToLower(strings.TrimSpace(queryText))
	if q == "" {
		return 0
	}
	haystack := strings.ToLower(searchText + " " + strings.Join(tags, " "))
	if strings.Contains(haystack, q) {
		return 1.0
	}
	tokens := strings.FieldsFunc(q, func(r rune) bool {
		return unicode.IsSpace(r) || unicode.IsPunct(r)
	})
	if len(tokens) == 0 {
		return 0
	}
	matched := 0
	for _, tok := range tokens {
		if tok != "" && strings.Contains(haystack, tok) {
			matched++
		}
	}
	if matched > 0 {
		return float64(matched) / float64(len(tokens))
	}
	// 中文短词 2-gram 兜底匹配，保证纯中文无空格查询也能稳定命分。
	qRunes := []rune(compactText(q))
	if len(qRunes) < 2 {
		return 0
	}
	hayCompact := compactText(haystack)
	gramHits := 0
	totalGrams := len(qRunes) - 1
	for i := 0; i < totalGrams; i++ {
		if strings.Contains(hayCompact, string(qRunes[i:i+2])) {
			gramHits++
		}
	}
	return float64(gramHits) / float64(totalGrams) * 0.7
}
