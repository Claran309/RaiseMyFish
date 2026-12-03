package event

import (
	"encoding/json"
	"strings"
)

const (
	// TagCommentHistoryOnly 标记该条评论只记入历史/待核对，禁止自动回复。
	TagCommentHistoryOnly = "comment_history_only"
)

// CommentProvenance 记录评论入站（msgfeed）的来源、游标、已读查看状态与远端出站核对证据。
type CommentProvenance struct {
	Source           string `json:"source,omitempty"`
	RecvActor        string `json:"recv_actor,omitempty"`
	Feed             string `json:"feed,omitempty"`
	CommentType      int    `json:"comment_type,omitempty"`
	OID              string `json:"oid,omitempty"`
	Root             string `json:"root,omitempty"`
	Parent           string `json:"parent,omitempty"`
	NotifyID         string `json:"notify_id,omitempty"`
	CollectMode      string `json:"collect_mode,omitempty"`
	PostBaseline     string `json:"post_baseline,omitempty"`
	ReadStatus       string `json:"read_status,omitempty"`
	LastViewAt       string `json:"last_view_at,omitempty"`
	HasGap           string `json:"has_gap,omitempty"`
	RemoteReplied    string `json:"remote_replied,omitempty"`
	RemoteOutboundID string `json:"remote_outbound_id,omitempty"`
	CursorSnapshot   string `json:"cursor_snapshot,omitempty"`
}

// ParseCommentProvenance 从 Event.Payload 读取评论来源证明。
func ParseCommentProvenance(e Event) (CommentProvenance, bool) {
	if len(e.Payload) == 0 {
		return CommentProvenance{}, false
	}
	var p CommentProvenance
	if err := json.Unmarshal(e.Payload, &p); err != nil {
		return CommentProvenance{}, false
	}
	p.Source = strings.TrimSpace(p.Source)
	p.RecvActor = strings.TrimSpace(p.RecvActor)
	p.Feed = strings.TrimSpace(p.Feed)
	p.OID = strings.TrimSpace(p.OID)
	p.Root = strings.TrimSpace(p.Root)
	p.Parent = strings.TrimSpace(p.Parent)
	p.NotifyID = strings.TrimSpace(p.NotifyID)
	p.CollectMode = strings.TrimSpace(p.CollectMode)
	p.PostBaseline = strings.TrimSpace(p.PostBaseline)
	p.ReadStatus = strings.TrimSpace(p.ReadStatus)
	p.LastViewAt = strings.TrimSpace(p.LastViewAt)
	p.HasGap = strings.TrimSpace(p.HasGap)
	p.RemoteReplied = strings.TrimSpace(p.RemoteReplied)
	p.RemoteOutboundID = strings.TrimSpace(p.RemoteOutboundID)
	p.CursorSnapshot = strings.TrimSpace(p.CursorSnapshot)
	return p, true
}

// CommentInboundKey 提取评论的 (接收账号, 评论区 oid, 评论 rpid)。
func CommentInboundKey(e Event, fallbackSelfID string) (recvActor, oid, rpid string, ok bool) {
	p, _ := ParseCommentProvenance(e)
	recvActor = p.RecvActor
	if recvActor == "" {
		recvActor = strings.TrimSpace(fallbackSelfID)
	}
	oid = p.OID
	rpid = p.Parent
	if strings.HasPrefix(e.ThreadID, "comment:") && oid == "" {
		oid = strings.TrimSpace(strings.TrimPrefix(e.ThreadID, "comment:"))
	}
	if strings.HasPrefix(e.ID, "comment:") {
		parts := strings.Split(strings.TrimPrefix(e.ID, "comment:"), ":")
		if len(parts) == 2 {
			if oid == "" {
				oid = strings.TrimSpace(parts[0])
			}
			if rpid == "" {
				rpid = strings.TrimSpace(parts[1])
			}
		}
	}
	if rpid == "" {
		rpid = strings.TrimSpace(e.ReplyTo)
	}
	if rpid == "" && oid != "" {
		rpid = strings.TrimSpace(e.ID)
	}
	if oid == "" || rpid == "" {
		return "", "", "", false
	}
	return recvActor, oid, rpid, true
}

// CommentReplyIdempotencyKey 生成按「接收账号 + 评论区 oid + 评论 rpid」绑定的评论回复幂等键。
func CommentReplyIdempotencyKey(e Event, fallbackSelfID string) (string, bool) {
	recv, oid, rpid, ok := CommentInboundKey(e, fallbackSelfID)
	if !ok {
		return "", false
	}
	if recv == "" {
		return "comment-reply:" + oid + ":" + rpid, true
	}
	return "comment-reply:" + recv + ":" + oid + ":" + rpid, true
}

// CheckCommentReplyEligibility 判定评论入站是否允许自动回复。
// 对于未携带任何离线接续元数据（collect_mode/post_baseline/read_status/has_gap/remote_replied 均为空）的非平台合成事件保持兼容。
// 一旦携带平台或离线接续元数据，必须具备可核对到对应 rpid 的明确未回复证据（remote_replied == "false"）才允许自动回复；
// B 站 msgfeed 仅提供消息中心查看水位（last_view_at），即使显示未查看也不能证明评论区未被手机/网页人工回复。
func CheckCommentReplyEligibility(e Event) (eligible bool, reasonCode string, reasonDetail string) {
	if e.Channel != ChannelComment {
		return true, "", ""
	}
	if e.Kind != KindMessage {
		return false, "comment_not_inbound", "非评论入站消息"
	}
	p, ok := ParseCommentProvenance(e)
	if !ok {
		return true, "", ""
	}
	// 非平台合成路径兼容边界：无离线接续元数据且非 msgfeed 源的测试事件直接放行。
	hasContinuityMeta := p.CollectMode != "" || p.PostBaseline != "" || p.ReadStatus != "" || p.HasGap != "" || p.RemoteReplied != ""
	if !hasContinuityMeta {
		return true, "", ""
	}
	if p.RemoteReplied == "true" {
		return false, "comment_manual_replied", "已核对到同账号人工回复该评论，跳过自动回复"
	}
	if p.HasGap == "true" {
		return false, "comment_pagination_gap", "评论消息中心翻页达到单轮上限，存在分页缺口，无法确认遗漏区间处理状态"
	}
	if p.CollectMode == DMCollectModeBackfill || p.CollectMode == "baseline" || p.PostBaseline == "false" {
		return false, "comment_first_sync_baseline", "首次同步建基线、换号或游标重建期间的评论，不自动补发"
	}
	if p.RemoteReplied != "false" {
		if p.Source == "bili-owned-assets" {
			return false, "comment_remote_unverified", "自有作品的评论楼层缺少完整的出站核对证据，留在面板待核对"
		}
		return false, "comment_remote_unverified", "评论 msgfeed 接口仅提供消息中心查看水位，缺少可核对到对应 rpid 的同账号出站证据；即使显示未查看也不能认定评论区未人工回复，禁止猜测自动发出，留在面板待核对"
	}
	return true, "", ""
}
