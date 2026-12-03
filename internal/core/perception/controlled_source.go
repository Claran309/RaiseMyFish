package perception

import (
	"context"
	"errors"
)

// ControlledSource 在一次采集里执行选中的分路。nil 表示停用，分路上下文
// 取消后丢弃它的结果，总请求取消则中止整次采集。部分成功时同时返回观察和 ModalityErrors。
type ControlledSource interface {
	ObserveSelected(ctx context.Context, streamID string, visionCtx, audioCtx context.Context) ([]Observation, error)
}

// ModalityErrors 分别保留实际请求且失败的分路原因；提供给面板的文字需已脱敏。
type ModalityErrors struct {
	Vision error
	Audio  error
}

func (e *ModalityErrors) Error() string {
	if err := errors.Join(e.Vision, e.Audio); err != nil {
		return err.Error()
	}
	return ""
}
