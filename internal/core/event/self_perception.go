package event

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// M3.5 自身与时间感知一等公民事件类型（与既有 M3 事件类型并存，100% 向后兼容）。
const (
	// system 域
	KindSystemRestartRecovered    Kind = "system.restart_recovered"
	KindSystemChannelDisconnected Kind = "system.channel_disconnected"
	KindSystemChannelReconnected  Kind = "system.channel_reconnected"
	KindSystemRoutingDegraded     Kind = "system.routing_degraded"
	KindSystemRoutingRecovered    Kind = "system.routing_recovered"
	KindSystemCapabilityChanged   Kind = "system.capability_changed"

	// environment 域
	KindEnvTimeSegmentChanged   Kind = "environment.time_segment_changed"
	KindEnvNewDayStarted        Kind = "environment.new_day_started"
	KindEnvChannelIdleMilestone Kind = "environment.channel_idle_milestone"

	// account 域（为 V4-M3.5-2 预留的通用消费与脱敏投影契约）
	KindAccountProfileChanged       Kind = "account.profile_changed"
	KindAccountFollowerDeltaSummary Kind = "account.follower_delta_summary"
	KindAccountLiveStarted          Kind = "account.live_started"
	KindAccountLiveEnded            Kind = "account.live_ended"
	KindAccountRiskControlTriggered Kind = "account.risk_control_triggered"
	KindAccountAuthExpired          Kind = "account.auth_expired"
)

// 时间段闭集编码（用于 environment.time_segment_changed 的 Delta 字段，杜绝外部自由文本拼接）。
// 保留既有 1..4 编码兼容，新增 5(afternoon/下午) 与 6(night/晚上)。
const (
	TimeSegmentMorning   int64 = 1
	TimeSegmentNoon      int64 = 2
	TimeSegmentEvening   int64 = 3
	TimeSegmentLateNight int64 = 4
	TimeSegmentAfternoon int64 = 5
	TimeSegmentNight     int64 = 6
)

// SegmentForLocalTime 按本地时钟将一天划分为：
// morning(06:00-11:59) / noon(12:00-13:59) / afternoon(14:00-17:59) /
// evening(18:00-19:59) / night(20:00-22:59) / late_night(23:00-05:59)。
func SegmentForLocalTime(local time.Time) (key string, code int64) {
	hour := local.Hour()
	switch {
	case hour >= 6 && hour < 12:
		return "morning", TimeSegmentMorning
	case hour >= 12 && hour < 14:
		return "noon", TimeSegmentNoon
	case hour >= 14 && hour < 18:
		return "afternoon", TimeSegmentAfternoon
	case hour >= 18 && hour < 20:
		return "evening", TimeSegmentEvening
	case hour >= 20 && hour < 23:
		return "night", TimeSegmentNight
	default:
		return "late_night", TimeSegmentLateNight
	}
}

// TimeSegmentCode 将规范时间段名映射为闭集整数编码。
func TimeSegmentCode(name string) int64 {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "morning":
		return TimeSegmentMorning
	case "noon":
		return TimeSegmentNoon
	case "afternoon":
		return TimeSegmentAfternoon
	case "evening":
		return TimeSegmentEvening
	case "night":
		return TimeSegmentNight
	case "late_night":
		return TimeSegmentLateNight
	default:
		return 0
	}
}

// TimeSegmentName 返回闭集时间段编码对应的规范键名。
func TimeSegmentName(code int64) string {
	switch code {
	case TimeSegmentMorning:
		return "morning"
	case TimeSegmentNoon:
		return "noon"
	case TimeSegmentAfternoon:
		return "afternoon"
	case TimeSegmentEvening:
		return "evening"
	case TimeSegmentNight:
		return "night"
	case TimeSegmentLateNight:
		return "late_night"
	default:
		return ""
	}
}

// TimeSegmentLabel 返回闭集时间段编码对应的安全中文标签。
func TimeSegmentLabel(code int64) string {
	switch code {
	case TimeSegmentMorning:
		return "早上"
	case TimeSegmentNoon:
		return "中午"
	case TimeSegmentAfternoon:
		return "下午"
	case TimeSegmentEvening:
		return "傍晚"
	case TimeSegmentNight:
		return "晚上"
	case TimeSegmentLateNight:
		return "深夜"
	default:
		return ""
	}
}

// capabilityWhitelist 是允许进入 PublicSummary 的封闭能力标签白名单。
// 严禁将内部 Go 包路径、内部 HTTP 路由、模型商名称或自由字符串放入此表。
var capabilityWhitelist = map[string]string{
	"tool:memory_search":       "长期记忆检索",
	"tool:viewer_profile":      "观众档案查看",
	"tool:presence_history":    "在线记录回顾",
	"tool:live_status":         "直播状态查看",
	"tool:recall_experiences":  "经历回忆检索",
	"tool:get_person_context":  "人物印象查看",
	"tool:get_recent_timeline": "近期时间线回顾",
	"tool:search_commitments":  "承诺与提醒查询",
	"tool:web_search":          "联网资料搜索",
	"tool:watch_live":          "看播画面感知",
	"tool:watch_now":           "即时看播感知",
	"tool:knowledge_search":    "知识库检索",
	"channel:live":             "B站直播间互动",
	"channel:comment":          "B站评论区互动",
	"channel:dm":               "B站私信互动",
	"channel:qq":               "QQ互动",
	"feature:watch":            "看播感知",
	"feature:vision":           "画面视觉理解",
	"feature:audio":            "语音听觉理解",
	"feature:knowledge":        "专属知识库",
	"feature:embedding":        "语义记忆检索",
	"feature:web_search":       "只读联网搜索",
	"feature:silence_gate":     "发言节奏控制",
	"feature:shadow_memory":    "长期认知记忆",
	"feature:live_proactive":   "直播间主动搭话",
}

var capabilityLabelSet = func() map[string]struct{} {
	set := make(map[string]struct{}, len(capabilityWhitelist))
	for _, label := range capabilityWhitelist {
		set[label] = struct{}{}
	}
	return set
}()

// CapabilityLabel 查询封闭白名单中的人类可读能力标签。
func CapabilityLabel(code string) (string, bool) {
	label, ok := capabilityWhitelist[strings.ToLower(strings.TrimSpace(code))]
	return label, ok
}

// BuildCapabilityTags 将新增/移除的能力编码过滤为带前缀的白名单标签，未命中白名单的一律丢弃。
func BuildCapabilityTags(added, removed []string) []string {
	var out []string
	seen := make(map[string]struct{})
	for _, code := range added {
		norm := strings.ToLower(strings.TrimSpace(code))
		if _, ok := capabilityWhitelist[norm]; !ok {
			continue
		}
		tag := "+" + norm
		if _, dup := seen[tag]; !dup {
			seen[tag] = struct{}{}
			out = append(out, tag)
		}
	}
	for _, code := range removed {
		norm := strings.ToLower(strings.TrimSpace(code))
		if _, ok := capabilityWhitelist[norm]; !ok {
			continue
		}
		tag := "-" + norm
		if _, dup := seen[tag]; !dup {
			seen[tag] = struct{}{}
			out = append(out, tag)
		}
	}
	sort.Strings(out)
	return out
}

var profileFieldWhitelist = map[string]string{
	"face":  "头像",
	"uname": "昵称",
	"sign":  "签名",
}

var profileFieldLabelSet = map[string]struct{}{
	"头像": {},
	"昵称": {},
	"签名": {},
}

// ProfileFieldLabel 查询账号资料变更的封闭白名单字段标签。
func ProfileFieldLabel(code string) (string, bool) {
	label, ok := profileFieldWhitelist[strings.ToLower(strings.TrimSpace(code))]
	return label, ok
}

// IsContextOnlySelfKind 判断事件类型是否属于 M3.5 默认 Context-Only 自身/时间感知事件。
// 这类事件只用于沉淀自身状态与上下文（或 Severity=3 主人运维告警），默认绝不主动向公屏或私聊发言。
func IsContextOnlySelfKind(k Kind) bool {
	switch k {
	case KindSystemRestartRecovered,
		KindSystemChannelDisconnected,
		KindSystemChannelReconnected,
		KindSystemRoutingDegraded,
		KindSystemRoutingRecovered,
		KindSystemCapabilityChanged,
		KindEnvTimeSegmentChanged,
		KindEnvNewDayStarted,
		KindEnvChannelIdleMilestone,
		KindAccountProfileChanged,
		KindAccountFollowerDeltaSummary,
		KindAccountLiveStarted,
		KindAccountLiveEnded,
		KindAccountRiskControlTriggered,
		KindAccountAuthExpired:
		return true
	default:
		return false
	}
}

// channelPublicLabel 仅从封闭枚举 Channel 映射安全的中文展示名。
func channelPublicLabel(ch Channel) string {
	switch ch {
	case ChannelLive:
		return "直播间"
	case ChannelComment:
		return "评论区"
	case ChannelDM:
		return "私信"
	case ChannelQQ:
		return "QQ"
	default:
		return "频道"
	}
}

// projectSelfSummary 为 M3.5 自身/时间/账号事件生成严格白名单投影。
// 必须对重复 Normalize 幂等，且绝不允许任意外部字符串绕过白名单。
func projectSelfSummary(e Event) (Domain, string) {
	switch e.Kind {
	case KindSystemRestartRecovered:
		stamp := e.OccurredAt.Format("2006-01-02 15:04")
		if e.Delta >= 3600 {
			hours := max(int64(1), (e.Delta+1800)/3600)
			return System, fmt.Sprintf("%s 恢复在线（离线约 %d 小时）", stamp, hours)
		}
		if e.Delta >= 60 {
			mins := max(int64(1), (e.Delta+30)/60)
			return System, fmt.Sprintf("%s 恢复在线（离线约 %d 分钟）", stamp, mins)
		}
		return System, stamp + " 重启后恢复在线"

	case KindSystemChannelDisconnected:
		return System, channelPublicLabel(e.Channel) + "连接刚刚断开了，正在尝试重连"

	case KindSystemChannelReconnected:
		return System, "刚刚" + channelPublicLabel(e.Channel) + "连接晃了一下，现在已经重新连上了"

	case KindSystemRoutingDegraded:
		return System, "刚刚反应有点卡顿，正在自动调节"

	case KindSystemRoutingRecovered:
		return System, "刚刚反应有点卡顿，现在恢复正常了"

	case KindSystemCapabilityChanged:
		return System, buildCapabilitySummary(e.Tags, e.PublicSummary)

	case KindEnvTimeSegmentChanged:
		if label := TimeSegmentLabel(e.Delta); label != "" {
			return Environment, "现在到了" + label
		}
		return Environment, "当前时段切换了"

	case KindEnvNewDayStarted:
		return Environment, "新的一天开始了"

	case KindEnvChannelIdleMilestone:
		switch e.Delta {
		case 6, 24, 72:
			return Environment, fmt.Sprintf("%s已经安静了约 %d 小时", channelPublicLabel(e.Channel), e.Delta)
		default:
			return Environment, channelPublicLabel(e.Channel) + "已经安静了一段时间"
		}

	case KindAccountProfileChanged:
		return Account, buildProfileSummary(e.Tags, e.PublicSummary)

	case KindAccountFollowerDeltaSummary:
		return Account, fmt.Sprintf("关注人数阶段汇总变化 %+d", e.Delta)

	case KindAccountLiveStarted:
		return Account, "直播间开播了"

	case KindAccountLiveEnded:
		if e.Delta > 0 {
			return Account, fmt.Sprintf("直播结束了（本场约 %d 分钟）", e.Delta)
		}
		return Account, "直播结束了"

	case KindAccountRiskControlTriggered:
		return Account, "账号状态触发平台保护限制，已自动降频暂停检查"

	case KindAccountAuthExpired:
		return Account, "账号登录态已失效，需要主人重新更新凭据"
	}
	return "", ""
}

const (
	capAddedPrefix   = "今天新解锁了能力："
	capRemovedPrefix = "暂时下线了能力："
	capFallbackText  = "可用能力有变化"
)

// buildCapabilitySummary 仅从封闭白名单构造或幂等复验能力变化摘要。
// 任意非白名单标签、Go 包名、内部路由或伪造文本一律丢弃并退回安全兜底文案。
func buildCapabilitySummary(tags []string, existing string) string {
	var added, removed []string
	seenAdd := make(map[string]struct{})
	seenRem := make(map[string]struct{})

	for _, raw := range tags {
		t := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(t, "+"):
			if label, ok := CapabilityLabel(t[1:]); ok {
				if _, dup := seenAdd[label]; !dup {
					seenAdd[label] = struct{}{}
					added = append(added, label)
				}
			}
		case strings.HasPrefix(t, "-"):
			if label, ok := CapabilityLabel(t[1:]); ok {
				if _, dup := seenRem[label]; !dup {
					seenRem[label] = struct{}{}
					removed = append(removed, label)
				}
			}
		}
	}

	// 幂等复验：Outbox Claim 二次 Normalize 时 Tags 已被清空，仅当 existing 完全由白名单标签组成时保留。
	if len(added) == 0 && len(removed) == 0 && strings.TrimSpace(existing) != "" {
		added, removed = parseVerifiedCapabilitySummary(existing)
	}

	sort.Strings(added)
	sort.Strings(removed)
	if len(added) > 6 {
		added = added[:6]
	}
	if len(removed) > 6 {
		removed = removed[:6]
	}

	var parts []string
	if len(added) > 0 {
		parts = append(parts, capAddedPrefix+strings.Join(added, "、"))
	}
	if len(removed) > 0 {
		parts = append(parts, capRemovedPrefix+strings.Join(removed, "、"))
	}
	if len(parts) == 0 {
		return capFallbackText
	}
	return strings.Join(parts, "；")
}

func parseVerifiedCapabilitySummary(s string) (added, removed []string) {
	segments := strings.Split(strings.TrimSpace(s), "；")
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		switch {
		case strings.HasPrefix(seg, capAddedPrefix):
			rest := strings.TrimPrefix(seg, capAddedPrefix)
			for _, item := range strings.Split(rest, "、") {
				item = strings.TrimSpace(item)
				if _, ok := capabilityLabelSet[item]; !ok {
					return nil, nil
				}
				added = append(added, item)
			}
		case strings.HasPrefix(seg, capRemovedPrefix):
			rest := strings.TrimPrefix(seg, capRemovedPrefix)
			for _, item := range strings.Split(rest, "、") {
				item = strings.TrimSpace(item)
				if _, ok := capabilityLabelSet[item]; !ok {
					return nil, nil
				}
				removed = append(removed, item)
			}
		default:
			return nil, nil
		}
	}
	return added, removed
}

const (
	profilePrefix   = "账号资料有更新："
	profileFallback = "账号资料有更新"
)

func buildProfileSummary(tags []string, existing string) string {
	var fields []string
	seen := make(map[string]struct{})
	for _, raw := range tags {
		if label, ok := ProfileFieldLabel(raw); ok {
			if _, dup := seen[label]; !dup {
				seen[label] = struct{}{}
				fields = append(fields, label)
			}
		}
	}
	if len(fields) == 0 && strings.HasPrefix(strings.TrimSpace(existing), profilePrefix) {
		rest := strings.TrimPrefix(strings.TrimSpace(existing), profilePrefix)
		valid := true
		for _, item := range strings.Split(rest, "、") {
			item = strings.TrimSpace(item)
			if _, ok := profileFieldLabelSet[item]; !ok {
				valid = false
				break
			}
			if _, dup := seen[item]; !dup {
				seen[item] = struct{}{}
				fields = append(fields, item)
			}
		}
		if !valid {
			fields = nil
		}
	}
	if len(fields) == 0 {
		return profileFallback
	}
	sort.Strings(fields)
	return profilePrefix + strings.Join(fields, "、")
}

// ErrUnsafePublicSummary 表示待投影/沉淀的公开摘要命中敏感泄露拦截规则。
var ErrUnsafePublicSummary = errors.New("公开摘要包含禁止外泄的敏感信息")

var forbiddenSummaryMarkers = []string{
	"sessdata",
	"bili_jct",
	"dedeuserid",
	"cookie:",
	"cookie=",
	"authorization:",
	"bearer ",
	"api_key",
	"access_token",
	"token=",
	"http://",
	"https://",
	"ws://",
	"wss://",
	"postgres://",
	"postgresql://",
	"raisemyfish/internal/",
	"internal/adapters/",
	"internal/runtime/",
	"goroutine ",
	"panic:",
	".go:",
	"/srv/",
	"/var/",
	"c:\\",
	"d:\\",
	"select ",
	"insert into ",
	"update ",
	"delete from ",
	"drop table",
	"cost_usd",
	"usd",
	"strong→fast",
	"strong->fast",
	"openai",
	"deepseek",
	"anthropic",
	"http 4",
	"http 5",
	"status=429",
	"status=500",
	"status=502",
	"status=503",
}

// ValidatePublicSummary 对已投影摘要执行纵深防御扫描，阻断凭据、URL、内部路径、SQL、USD 成本、供应商名与堆栈外泄。
func ValidatePublicSummary(s string) error {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return fmt.Errorf("%w: 摘要为空", ErrUnsafePublicSummary)
	}
	lower := strings.ToLower(trimmed)
	for _, marker := range forbiddenSummaryMarkers {
		if strings.Contains(lower, marker) {
			return fmt.Errorf("%w: 命中拦截词 %q", ErrUnsafePublicSummary, marker)
		}
	}
	if strings.ContainsRune(trimmed, '$') {
		return fmt.Errorf("%w: 包含金额符号", ErrUnsafePublicSummary)
	}
	return nil
}
