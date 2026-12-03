package perception

import (
	"context"
	"fmt"
)

// ModalityPreferences 保存操作员为看播设置的分路开关。缺少某一路的记录时沿用启动配置。
type ModalityPreferences interface {
	LoadWatchPreferences(ctx context.Context) (map[Modality]bool, error)
	SaveWatchPreference(ctx context.Context, modality Modality, enabled bool) error
}

// ValidateWatchModality 校验后台看播可独立启停的感知路。
func ValidateWatchModality(modality Modality) error {
	if modality != ModalityVideo && modality != ModalityAudio {
		return fmt.Errorf("无效的看播模态 %q", modality)
	}
	return nil
}
