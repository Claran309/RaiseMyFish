package bilibili

import (
	"context"
	"strings"
	"time"

	collectordm "RaiseMyFish/internal/collector/dm"
	collectormsgfeed "RaiseMyFish/internal/collector/msgfeed"
	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

const dmBaselineTargetKey = "__baseline__"

// DMCursorStoreAdapter 将共享 ContinuityStore 适配为私信采集器的按账号、会话水位存储。
type DMCursorStoreAdapter struct {
	Store channel.ContinuityStore
}

var _ collectordm.BaselineCursorStore = (*DMCursorStoreAdapter)(nil)

// Load 加载指定账号下所有私信会话的平台序号水位。
func (a *DMCursorStoreAdapter) Load(account string) (map[string]collectordm.Cursor, error) {
	if a == nil || a.Store == nil {
		return map[string]collectordm.Cursor{}, nil
	}
	rows, err := a.Store.ListCursors(context.Background(), strings.TrimSpace(account), event.ChannelDM)
	if err != nil {
		return nil, err
	}
	out := make(map[string]collectordm.Cursor, len(rows))
	for _, r := range rows {
		if r.TargetKey == "" || r.TargetKey == dmBaselineTargetKey {
			continue
		}
		out[r.TargetKey] = collectordm.Cursor{
			Watermark:   r.CursorSeq,
			Frontier:    r.FrontierSeq,
			PendingFrom: r.PendingFromSeq,
			GapReason:   r.GapReason,
		}
	}
	return out, nil
}

// Save 保存指定账号下各私信会话的平台序号水位。
func (a *DMCursorStoreAdapter) Save(account string, cursors map[string]collectordm.Cursor) error {
	if a == nil || a.Store == nil {
		return nil
	}
	acc := strings.TrimSpace(account)
	now := time.Now().UTC()
	for peer, cur := range cursors {
		peer = strings.TrimSpace(peer)
		if peer == "" {
			continue
		}
		if err := a.Store.SaveCursor(context.Background(), channel.CursorRecord{
			AccountID:      acc,
			Channel:        event.ChannelDM,
			TargetKey:      peer,
			CursorSeq:      cur.Watermark,
			FrontierSeq:    cur.Frontier,
			PendingFromSeq: cur.PendingFrom,
			GapReason:      cur.GapReason,
			Initialized:    true,
			UpdatedAt:      now,
		}); err != nil {
			return err
		}
	}
	return nil
}

// LoadBaseline 加载账号级首次基线时间。
func (a *DMCursorStoreAdapter) LoadBaseline(account string) (time.Time, bool, error) {
	if a == nil || a.Store == nil {
		return time.Time{}, false, nil
	}
	rec, ok, err := a.Store.LoadCursor(context.Background(), strings.TrimSpace(account), event.ChannelDM, dmBaselineTargetKey)
	if err != nil || !ok || !rec.Initialized || rec.CursorTime == nil || rec.CursorTime.IsZero() {
		return time.Time{}, false, err
	}
	return rec.CursorTime.UTC(), true, nil
}

// SaveBaseline 持久化会话水位与账号级基线时间。
func (a *DMCursorStoreAdapter) SaveBaseline(account string, cursors map[string]collectordm.Cursor, baselineAt time.Time) error {
	if err := a.Save(account, cursors); err != nil {
		return err
	}
	if a == nil || a.Store == nil || baselineAt.IsZero() {
		return nil
	}
	bt := baselineAt.UTC()
	return a.Store.SaveCursor(context.Background(), channel.CursorRecord{
		AccountID:   strings.TrimSpace(account),
		Channel:     event.ChannelDM,
		TargetKey:   dmBaselineTargetKey,
		CursorTime:  &bt,
		Initialized: true,
		UpdatedAt:   time.Now().UTC(),
	})
}

// MsgfeedCursorStoreAdapter 将共享 ContinuityStore 适配为评论消息中心（msgfeed）的按账号、目标游标存储。
type MsgfeedCursorStoreAdapter struct {
	Store channel.ContinuityStore
}

var _ collectormsgfeed.CursorStore = (*MsgfeedCursorStoreAdapter)(nil)

// Load 加载指定账号的 reply/at 采集水位，并附带独立保存的平台查看水位（仅观测用）。
func (a *MsgfeedCursorStoreAdapter) Load(account string) (collectormsgfeed.Cursor, error) {
	if a == nil || a.Store == nil {
		return collectormsgfeed.Cursor{}, nil
	}
	acc := strings.TrimSpace(account)
	var out collectormsgfeed.Cursor
	if rec, ok, err := a.Store.LoadCursor(context.Background(), acc, event.ChannelComment, "reply"); err != nil {
		return collectormsgfeed.Cursor{}, err
	} else if ok && rec.Initialized {
		out.Initialized = true
		out.ReplyID = rec.CursorSeq
		out.ReplyPendingID = rec.PendingFromSeq
		out.ReplyGapReason = rec.GapReason
		if rec.CursorTime != nil {
			out.ReplyTime = rec.CursorTime.UTC().Unix()
		}
	}
	if rec, ok, err := a.Store.LoadCursor(context.Background(), acc, event.ChannelComment, "at"); err != nil {
		return collectormsgfeed.Cursor{}, err
	} else if ok && rec.Initialized {
		out.Initialized = true
		out.AtID = rec.CursorSeq
		out.AtPendingID = rec.PendingFromSeq
		out.AtGapReason = rec.GapReason
		if rec.CursorTime != nil {
			out.AtTime = rec.CursorTime.UTC().Unix()
		}
	}
	if states, err := a.Store.ListReadStates(context.Background(), acc, event.ChannelComment); err == nil {
		for _, st := range states {
			if st.TargetKey == "msgfeed" && st.LastViewAt != nil {
				out.LastViewAt = st.LastViewAt.UTC().Unix()
			}
		}
	}
	return out, nil
}

// Save 分别保存 reply/at 采集水位，并将平台查看水位独立写入 platform_read_state。
func (a *MsgfeedCursorStoreAdapter) Save(account string, cur collectormsgfeed.Cursor) error {
	if a == nil || a.Store == nil {
		return nil
	}
	acc := strings.TrimSpace(account)
	now := time.Now().UTC()
	var rt *time.Time
	if cur.ReplyTime > 0 {
		t := time.Unix(cur.ReplyTime, 0).UTC()
		rt = &t
	}
	if err := a.Store.SaveCursor(context.Background(), channel.CursorRecord{
		AccountID:      acc,
		Channel:        event.ChannelComment,
		TargetKey:      "reply",
		CursorSeq:      cur.ReplyID,
		PendingFromSeq: cur.ReplyPendingID,
		GapReason:      cur.ReplyGapReason,
		CursorTime:     rt,
		Initialized:    cur.Initialized,
		UpdatedAt:      now,
	}); err != nil {
		return err
	}
	var at *time.Time
	if cur.AtTime > 0 {
		t := time.Unix(cur.AtTime, 0).UTC()
		at = &t
	}
	if err := a.Store.SaveCursor(context.Background(), channel.CursorRecord{
		AccountID:      acc,
		Channel:        event.ChannelComment,
		TargetKey:      "at",
		CursorSeq:      cur.AtID,
		PendingFromSeq: cur.AtPendingID,
		GapReason:      cur.AtGapReason,
		CursorTime:     at,
		Initialized:    cur.Initialized,
		UpdatedAt:      now,
	}); err != nil {
		return err
	}
	if cur.LastViewAt > 0 {
		lv := time.Unix(cur.LastViewAt, 0).UTC()
		_ = a.Store.SaveReadState(context.Background(), channel.ReadStateRecord{
			AccountID:  acc,
			Channel:    event.ChannelComment,
			TargetKey:  "msgfeed",
			LastViewAt: &lv,
			UpdatedAt:  now,
		})
	}
	return nil
}
