package postgres

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
	"gorm.io/gorm"
)

// ChannelModeStore 持久化各通道的独立运行开关与重新开启后的防补发水位。
type ChannelModeStore struct{ db *gorm.DB }

func (s *ChannelModeStore) ListChannelModes(ctx context.Context) ([]channel.ModeSetting, error) {
	type row struct {
		Channel        string     `gorm:"column:channel"`
		Mode           string     `gorm:"column:mode"`
		AutoReplySince *time.Time `gorm:"column:auto_reply_since"`
		Revision       int64      `gorm:"column:revision"`
		UpdatedBy      string     `gorm:"column:updated_by"`
		Reason         string     `gorm:"column:reason"`
		UpdatedAt      time.Time  `gorm:"column:updated_at"`
	}
	var rows []row
	if err := s.db.WithContext(ctx).Raw(`
		SELECT channel, mode, auto_reply_since, revision, updated_by, reason, updated_at
		FROM channel_runtime_mode
		ORDER BY channel ASC
	`).Scan(&rows).Error; err != nil {
		return nil, fmt.Errorf("查询通道运行模式失败：%w", err)
	}
	out := make([]channel.ModeSetting, 0, len(rows))
	for _, r := range rows {
		var since *time.Time
		if r.AutoReplySince != nil {
			t := r.AutoReplySince.UTC()
			since = &t
		}
		out = append(out, channel.ModeSetting{
			Channel:        event.Channel(strings.TrimSpace(r.Channel)),
			Mode:           channel.RunMode(strings.TrimSpace(r.Mode)),
			AutoReplySince: since,
			Revision:       r.Revision,
			UpdatedBy:      r.UpdatedBy,
			Reason:         r.Reason,
			UpdatedAt:      r.UpdatedAt.UTC(),
		})
	}
	return out, nil
}

func (s *ChannelModeStore) SaveChannelMode(ctx context.Context, setting channel.ModeSetting) error {
	ch := event.Channel(strings.TrimSpace(string(setting.Channel)))
	if ch == "" {
		return errors.New("通道名不能为空")
	}
	if !channel.ValidRunMode(setting.Mode) {
		return errors.New("通道运行模式无效")
	}
	updatedAt := setting.UpdatedAt.UTC()
	if updatedAt.IsZero() {
		updatedAt = time.Now().UTC()
	}
	var since any
	if setting.AutoReplySince != nil && !setting.AutoReplySince.IsZero() {
		since = setting.AutoReplySince.UTC()
	}
	if err := s.db.WithContext(ctx).Exec(`
		INSERT INTO channel_runtime_mode (channel, mode, auto_reply_since, revision, updated_by, reason, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (channel) DO UPDATE SET
			mode = EXCLUDED.mode,
			auto_reply_since = EXCLUDED.auto_reply_since,
			revision = EXCLUDED.revision,
			updated_by = EXCLUDED.updated_by,
			reason = EXCLUDED.reason,
			updated_at = EXCLUDED.updated_at
		WHERE channel_runtime_mode.revision <= EXCLUDED.revision
	`, string(ch), string(setting.Mode), since, setting.Revision, strings.TrimSpace(setting.UpdatedBy), strings.TrimSpace(setting.Reason), updatedAt).Error; err != nil {
		return fmt.Errorf("保存通道运行模式失败：%w", err)
	}
	return nil
}

var _ channel.ModeStore = (*ChannelModeStore)(nil)
