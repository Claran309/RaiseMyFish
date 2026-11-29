package event

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	// DMCollectModePoll 表示已建立基线后的正常增量轮询。
	DMCollectModePoll = "poll"
	// DMCollectModeBackfill 表示首轮建基线、游标丢失、换号或历史缺口补拉。
	DMCollectModeBackfill = "backfill"
	// DMCollectModeSessionSummary 表示会话列表摘要降级或无 seqno 会话，仅作历史记录。
	DMCollectModeSessionSummary = "session_summary"

	// DMCollectSourceSessionMsgs 表示来自会话消息详情接口（fetch_session_msgs）的精确消息。
	DMCollectSourceSessionMsgs = "session_msgs"
	// DMCollectSourceSessionSummary 表示来自会话列表摘要（last_msg）的降级消息。
	DMCollectSourceSessionSummary = "session_summary"

	// DMTimeTrustPlatform 表示事件时间直接来自平台原始时间戳。
	DMTimeTrustPlatform = "platform"
	// DMTimeTrustMissing 表示平台未返回有效时间戳，严禁使用采集时间替代。
	DMTimeTrustMissing = "missing"

	// DMReadStatusRead 表示已明确为已读消息。
	DMReadStatusRead = "read"
	// DMReadStatusUnread 表示具备单条消息级可靠未读证据。
	DMReadStatusUnread = "unread"
	// DMReadStatusUnknown 表示已读状态未知（例如仅返回会话级计数而缺 ack_seqno 或缺来源字段）。
	DMReadStatusUnknown = "unknown"

	// TagDMReplyEligible 标记该条私信在入站阶段通过结构化回复资格校验。
	TagDMReplyEligible = "dm_reply_eligible"
	// TagDMHistoryOnly 标记该条私信只写入历史/基线，禁止触发自动回复。
	TagDMHistoryOnly = "dm_history_only"
	// TagDMOfflineResumed 标记该条私信经可信平台游标增量恢复且经同账号出站核对确认未回复。
	TagDMOfflineResumed = "dm_offline_resumed"
)

// DMProvenance 记录私信入站的采集来源、基线状态、原始时间可信度、平台已读与同账号出站核对证据。
type DMProvenance struct {
	RecvActor         string `json:"recv_actor,omitempty"`
	PeerID            string `json:"peer_id,omitempty"`
	MsgKey            string `json:"msg_key,omitempty"`
	MsgSeqno          string `json:"msg_seqno,omitempty"`
	AckSeqno          string `json:"ack_seqno,omitempty"`
	UnreadCount       string `json:"unread_count,omitempty"`
	CollectMode       string `json:"collect_mode,omitempty"`
	CollectSource     string `json:"collect_source,omitempty"`
	TimeTrust         string `json:"time_trust,omitempty"`
	PlatformAt        string `json:"platform_at,omitempty"`
	ReadStatus        string `json:"read_status,omitempty"`
	AlreadyRead       string `json:"already_read,omitempty"`
	PostBaseline      string `json:"post_baseline,omitempty"`
	RemoteReplied     string `json:"remote_replied,omitempty"`
	RemoteOutboundID  string `json:"remote_outbound_id,omitempty"`
	RemoteOutboundSeq string `json:"remote_outbound_seq,omitempty"`
	HasGap            string `json:"has_gap,omitempty"`
	CursorSnapshot    string `json:"cursor_snapshot,omitempty"`
	OfflineResumed    string `json:"offline_resumed,omitempty"`
}

// NewEligibleDMProvenance 构造合法基线后新入站私信的来源证明。
func NewEligibleDMProvenance(recvActor, peerID, msgKey string, at time.Time) DMProvenance {
	platformAt := ""
	trust := DMTimeTrustMissing
	if !at.IsZero() {
		platformAt = at.UTC().Format(time.RFC3339)
		trust = DMTimeTrustPlatform
	}
	return DMProvenance{
		RecvActor:     strings.TrimSpace(recvActor),
		PeerID:        strings.TrimSpace(peerID),
		MsgKey:        strings.TrimSpace(msgKey),
		CollectMode:   DMCollectModePoll,
		CollectSource: DMCollectSourceSessionMsgs,
		TimeTrust:     trust,
		PlatformAt:    platformAt,
		ReadStatus:    DMReadStatusUnread,
		AlreadyRead:   "false",
		PostBaseline:  "true",
	}
}

// AttachDMProvenance 将私信来源证明合并写入 Event.Payload（保留 images 等既有键）并同步资格标签。
func AttachDMProvenance(e Event, p DMProvenance) Event {
	merged := map[string]any{}
	if len(e.Payload) > 0 {
		_ = json.Unmarshal(e.Payload, &merged)
	}
	setIf := func(k, v string) {
		v = strings.TrimSpace(v)
		if v != "" {
			merged[k] = v
		}
	}
	setIf("recv_actor", p.RecvActor)
	setIf("peer_id", p.PeerID)
	setIf("msg_key", p.MsgKey)
	setIf("msg_seqno", p.MsgSeqno)
	setIf("ack_seqno", p.AckSeqno)
	setIf("unread_count", p.UnreadCount)
	setIf("collect_mode", p.CollectMode)
	setIf("collect_source", p.CollectSource)
	setIf("time_trust", p.TimeTrust)
	if p.PlatformAt != "" {
		merged["platform_at"] = strings.TrimSpace(p.PlatformAt)
	}
	setIf("read_status", p.ReadStatus)
	setIf("already_read", p.AlreadyRead)
	setIf("post_baseline", p.PostBaseline)
	setIf("remote_replied", p.RemoteReplied)
	setIf("remote_outbound_id", p.RemoteOutboundID)
	setIf("remote_outbound_seq", p.RemoteOutboundSeq)
	setIf("has_gap", p.HasGap)
	setIf("cursor_snapshot", p.CursorSnapshot)
	setIf("offline_resumed", p.OfflineResumed)
	if raw, err := json.Marshal(merged); err == nil {
		e.Payload = raw
	}
	if e.Channel == ChannelDM && e.Kind == KindMessage {
		eligible, reason := CheckDMReplyEligibility(e, time.Time{}, 0)
		offlineResumed := eligible && p.OfflineResumed == "true" && p.RemoteReplied == "false"
		e.Tags = replaceDMEligibilityTags(e.Tags, eligible, offlineResumed, reason)
		if eligible {
			if e.Salience <= 0 {
				e.Salience = 1
			}
		} else {
			e.Salience = 0
		}
	}
	return e
}

// MarkDMInboundEligible 为合成/测试构造的基线后新私信补齐完整来源证明与线程标识。
func MarkDMInboundEligible(e Event, recvActor, peerID, msgKey string) Event {
	if e.Channel == "" {
		e.Channel = ChannelDM
	}
	if e.Kind == "" {
		e.Kind = KindMessage
	}
	if e.Scope == "" {
		e.Scope = ScopeUserPrivate
	}
	if e.Source == "" {
		e.Source = "bilibili-dm"
	}
	p := NewEligibleDMProvenance(recvActor, peerID, msgKey, e.OccurredAt)
	return AttachDMProvenance(e, p)
}

func replaceDMEligibilityTags(tags []string, eligible, offlineResumed bool, reason string) []string {
	out := make([]string, 0, len(tags)+4)
	for _, t := range tags {
		t = strings.TrimSpace(t)
		if t == "" || t == TagDMReplyEligible || t == TagDMHistoryOnly || t == TagDMOfflineResumed || strings.HasPrefix(t, "dm_") || t == "direct" {
			continue
		}
		out = append(out, t)
	}
	out = append(out, "dm")
	if eligible {
		out = append(out, "direct", TagDMReplyEligible)
		if offlineResumed {
			out = append(out, TagDMOfflineResumed)
		}
	} else {
		out = append(out, TagDMHistoryOnly)
		if reason != "" {
			out = append(out, reason)
		}
	}
	return out
}

// ParseDMProvenance 从 Event.Payload 读取私信来源证明。
func ParseDMProvenance(e Event) (DMProvenance, bool) {
	if len(e.Payload) == 0 {
		return DMProvenance{}, false
	}
	var p DMProvenance
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return DMProvenance{}, false
	}
	p.RecvActor = strings.TrimSpace(p.RecvActor)
	p.PeerID = strings.TrimSpace(p.PeerID)
	p.MsgKey = strings.TrimSpace(p.MsgKey)
	p.MsgSeqno = strings.TrimSpace(p.MsgSeqno)
	p.AckSeqno = strings.TrimSpace(p.AckSeqno)
	p.UnreadCount = strings.TrimSpace(p.UnreadCount)
	p.CollectMode = strings.TrimSpace(p.CollectMode)
	p.CollectSource = strings.TrimSpace(p.CollectSource)
	p.TimeTrust = strings.TrimSpace(p.TimeTrust)
	p.PlatformAt = strings.TrimSpace(p.PlatformAt)
	p.ReadStatus = strings.TrimSpace(p.ReadStatus)
	p.AlreadyRead = strings.TrimSpace(p.AlreadyRead)
	p.PostBaseline = strings.TrimSpace(p.PostBaseline)
	p.RemoteReplied = strings.TrimSpace(p.RemoteReplied)
	p.RemoteOutboundID = strings.TrimSpace(p.RemoteOutboundID)
	p.RemoteOutboundSeq = strings.TrimSpace(p.RemoteOutboundSeq)
	p.HasGap = strings.TrimSpace(p.HasGap)
	p.CursorSnapshot = strings.TrimSpace(p.CursorSnapshot)
	p.OfflineResumed = strings.TrimSpace(p.OfflineResumed)
	return p, true
}

// DMInboundKey 提取并交叉核对私信的 (接收账号, 对端, 平台消息ID)。
func DMInboundKey(e Event) (recvActor, peerID, msgKey string, ok bool) {
	p, hasProv := ParseDMProvenance(e)
	if hasProv {
		recvActor = p.RecvActor
		peerID = p.PeerID
		msgKey = p.MsgKey
	}
	// 从 ThreadID = "dm:{recv}:{peer}" 交叉核对，防止归属篡改或混用。
	if strings.HasPrefix(e.ThreadID, "dm:") {
		parts := strings.Split(strings.TrimPrefix(e.ThreadID, "dm:"), ":")
		if len(parts) == 2 {
			tRecv, tPeer := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
			if tRecv != "" && tPeer != "" {
				if recvActor != "" && recvActor != tRecv {
					return "", "", "", false
				}
				if peerID != "" && peerID != tPeer {
					return "", "", "", false
				}
				if recvActor == "" {
					recvActor = tRecv
				}
				if peerID == "" {
					peerID = tPeer
				}
			}
		}
	}
	// 从 Event.ID = "dm:{recv}:{peer}:{msg}" 交叉核对。
	if strings.HasPrefix(e.ID, "dm:") {
		parts := strings.Split(strings.TrimPrefix(e.ID, "dm:"), ":")
		if len(parts) == 3 {
			iRecv, iPeer, iMsg := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])
			if iRecv != "" && iPeer != "" && iMsg != "" {
				if recvActor != "" && recvActor != iRecv {
					return "", "", "", false
				}
				if peerID != "" && peerID != iPeer {
					return "", "", "", false
				}
				if msgKey != "" && msgKey != iMsg {
					return "", "", "", false
				}
				if recvActor == "" {
					recvActor = iRecv
				}
				if peerID == "" {
					peerID = iPeer
				}
				if msgKey == "" {
					msgKey = iMsg
				}
			}
		}
	}
	if peerID == "" {
		peerID = strings.TrimSpace(e.ActorID)
	}
	if recvActor == "" || peerID == "" || msgKey == "" {
		return "", "", "", false
	}
	return recvActor, peerID, msgKey, true
}

// DMReplyIdempotencyKey 生成按「接收账号 + 对端 + 平台消息标识」唯一绑定的回复幂等键。
func DMReplyIdempotencyKey(e Event) (string, bool) {
	recv, peer, msgKey, ok := DMInboundKey(e)
	if !ok {
		return "", false
	}
	return "dm-reply:" + recv + ":" + peer + ":" + msgKey, true
}

// CheckDMReplyEligibility 是私信自动回复资格的唯一权威判定（fail-closed）。
//
// 仅当该条私信同时满足：
//   - 为入站消息（KindMessage）；
//   - 具备可核验的接收账号、对端与平台消息标识；
//   - 采集来源为精确会话详情（session_msgs）且模式为基线后增量轮询（poll）；
//   - post_baseline == "true"（排除首次同步、游标丢失、换号、历史补拉与会话摘要降级）；
//   - 具备单条消息级可靠未读证据（read_status == "unread"，且非已读/未知状态；拒绝缺省或 unknown）；
//   - time_trust == "platform" 且具有非零平台原始时间（排除缺时间/采集时间伪造）；
//   - 在自动回复时效窗口内（当 window > 0 且 now 非零时）；
//
// 才返回 (true, "")。任何缺省、降级或未知字段一律拒绝。
func CheckDMReplyEligibility(e Event, now time.Time, window time.Duration) (bool, string) {
	if e.Channel != ChannelDM {
		return true, ""
	}
	if e.Kind != KindMessage {
		return false, "dm_not_inbound_message"
	}
	if strings.TrimSpace(e.Source) == "" {
		return false, "dm_source_unknown"
	}
	p, ok := ParseDMProvenance(e)
	if !ok {
		return false, "dm_provenance_missing"
	}
	if _, _, _, ok := DMInboundKey(e); !ok {
		return false, "dm_identity_invalid"
	}
	if p.CollectSource != DMCollectSourceSessionMsgs {
		if p.CollectSource == DMCollectSourceSessionSummary {
			return false, "dm_session_summary"
		}
		return false, "dm_source_untrusted"
	}
	if p.CollectMode != DMCollectModePoll {
		switch p.CollectMode {
		case DMCollectModeBackfill, "baseline":
			return false, "dm_history_backfill"
		case DMCollectModeSessionSummary:
			return false, "dm_session_summary"
		default:
			return false, "dm_collect_mode_untrusted"
		}
	}
	if p.RemoteReplied == "true" {
		return false, "dm_manual_replied"
	}
	if p.HasGap == "true" {
		return false, "dm_pagination_gap"
	}
	if p.PostBaseline != "true" {
		return false, "dm_not_post_baseline"
	}
	if p.ReadStatus == DMReadStatusRead || p.AlreadyRead == "true" {
		// 平台已读与回复处理分离：仅当完整追平会话流并核对同账号之后无出站（手机只读未回）时才允许接续回复；
		// 缺少同账号出站核对证据时仍按 fail-closed 拦截。
		if p.RemoteReplied != "false" {
			return false, "dm_already_read"
		}
	} else if p.ReadStatus != "" {
		if p.ReadStatus != DMReadStatusUnread || p.AlreadyRead == "unknown" {
			// 未能确认未读时，若具备完整会话流核对证据证明之后无同账号出站（且属于可信游标接续），
			// 也不能仅因已读状态未知而猜测，仍要求明确未读或明确已读+无出站证据。
			return false, "dm_read_status_unknown"
		}
	} else if p.AlreadyRead != "false" {
		return false, "dm_read_status_unknown"
	}
	if p.TimeTrust != DMTimeTrustPlatform || e.OccurredAt.IsZero() {
		return false, "dm_time_untrusted"
	}
	if p.PlatformAt != "" {
		parsed, err := time.Parse(time.RFC3339, p.PlatformAt)
		if err != nil {
			return false, "dm_time_untrusted"
		}
		diff := e.OccurredAt.UTC().Sub(parsed.UTC())
		if diff < -2*time.Second || diff > 2*time.Second {
			return false, "dm_time_mismatch"
		}
	}
	// 通过可信平台游标增量恢复且经同账号出站核对确认未回复的私信，不因停机/断网时长被 5 分钟窗口截断。
	if !(p.OfflineResumed == "true" && p.RemoteReplied == "false") {
		if window > 0 && !now.IsZero() && !e.OccurredAt.Add(window).After(now) {
			return false, "stale_dm"
		}
	}
	return true, ""
}

// HasTag 判断标签集合是否包含目标标签。
func HasTag(tags []string, target string) bool {
	for _, t := range tags {
		if t == target {
			return true
		}
	}
	return false
}
