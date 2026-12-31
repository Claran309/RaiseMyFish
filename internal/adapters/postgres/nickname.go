package postgres

import (
	"context"
	"database/sql"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
	"gorm.io/gorm"
)

func (s *EventStore) nicknameTx(ctx context.Context, a person.Account, readOnly bool, fn func(*gorm.DB) error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT set_config('app.nickname_channel',?,true),set_config('app.nickname_actor',?,true)", a.Channel, a.ExternalUserID).Error; err != nil {
			return err
		}
		return fn(tx)
	}, &sql.TxOptions{ReadOnly: readOnly})
}

func (s *EventStore) DenyNamesake(ctx context.Context, a person.Account, name string) error {
	return s.nicknameTx(ctx, a, false, func(tx *gorm.DB) error {
		return tx.Exec(`INSERT INTO cross_platform_nickname_denials(channel,actor_id,nickname) VALUES(?,?,?) ON CONFLICT DO NOTHING`, a.Channel, a.ExternalUserID, name).Error
	})
}

// 只对公开消息做存在性查询，不读取正文、私聊、群内记录或认知表。
func (s *EventStore) PublicNamesake(ctx context.Context, a person.Account, name string) (bool, error) {
	if a.ExternalUserID == "" || name == "" || len(name) > 256 {
		return false, nil
	}
	var channels []string
	switch a.Channel {
	case event.ChannelQQ:
		channels = []string{"live", "comment"}
	case event.ChannelLive, event.ChannelComment:
		channels = []string{"qq"}
	default:
		return false, nil
	}
	var ok bool
	err := s.nicknameTx(ctx, a, true, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT NOT EXISTS (
 SELECT 1 FROM cross_platform_nickname_denials WHERE channel=? AND actor_id=? AND nickname=?
) AND EXISTS (
 SELECT 1 FROM event_log WHERE scope='public' AND kind='message' AND actor_id<>'' AND octet_length(actor_name) BETWEEN 1 AND 256 AND actor_name=? AND channel IN ?
)`, a.Channel, a.ExternalUserID, name, name, channels).Row().Scan(&ok)
	})
	return ok, err
}
