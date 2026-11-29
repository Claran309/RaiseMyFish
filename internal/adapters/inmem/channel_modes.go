package inmem

import (
	"context"
	"errors"
	"sort"
	"strings"

	"RaiseMyFish/internal/core/channel"
	"RaiseMyFish/internal/core/event"
)

// ChannelModeStore 是内存版通道运行模式存储，用于单测与重启恢复仿真。
type ChannelModeStore struct{ db *database }

func (s *ChannelModeStore) ListChannelModes(context.Context) ([]channel.ModeSetting, error) {
	s.db.mu.RLock()
	defer s.db.mu.RUnlock()
	out := make([]channel.ModeSetting, 0, len(s.db.channelModes))
	for _, setting := range s.db.channelModes {
		cp := setting
		if setting.AutoReplySince != nil {
			t := setting.AutoReplySince.UTC()
			cp.AutoReplySince = &t
		}
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool {
		return string(out[i].Channel) < string(out[j].Channel)
	})
	return out, nil
}

func (s *ChannelModeStore) SaveChannelMode(_ context.Context, setting channel.ModeSetting) error {
	ch := event.Channel(strings.TrimSpace(string(setting.Channel)))
	if ch == "" {
		return errors.New("通道名不能为空")
	}
	if !channel.ValidRunMode(setting.Mode) {
		return errors.New("通道运行模式无效")
	}
	s.db.mu.Lock()
	defer s.db.mu.Unlock()
	if s.db.channelModes == nil {
		s.db.channelModes = map[event.Channel]channel.ModeSetting{}
	}
	if cur, ok := s.db.channelModes[ch]; ok && setting.Revision > 0 && cur.Revision > setting.Revision {
		// 忽略早于当前已持久化版本的旧写入，防止并发切换时旧请求反向覆盖存储。
		return nil
	}
	cp := setting
	cp.Channel = ch
	cp.UpdatedBy = strings.TrimSpace(cp.UpdatedBy)
	cp.Reason = strings.TrimSpace(cp.Reason)
	if cp.UpdatedAt.IsZero() {
		cp.UpdatedAt = s.db.currentTime()
	} else {
		cp.UpdatedAt = cp.UpdatedAt.UTC()
	}
	if setting.AutoReplySince != nil && !setting.AutoReplySince.IsZero() {
		t := setting.AutoReplySince.UTC()
		cp.AutoReplySince = &t
	} else {
		cp.AutoReplySince = nil
	}
	s.db.channelModes[ch] = cp
	return nil
}

var _ channel.ModeStore = (*ChannelModeStore)(nil)
