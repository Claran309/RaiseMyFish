package perceptionadapter

import (
	"context"
	"errors"
	"strings"
	"testing"

	"RaiseMyFish/internal/core/perception"
)

// 单路成功可以入库；失败原因应对应请求的分路，且原始错误里的鉴权信息不可见。
func TestControlledSourcePartialFailure(t *testing.T) {
	source, err := NewPipelineSource(newFakePipeline(t, "看到了猫", nil))
	if err != nil {
		t.Fatal(err)
	}
	var selected perception.ControlledSource = source
	observations, err := selected.ObserveSelected(t.Context(), "200", t.Context(), t.Context())
	var partial *perception.ModalityErrors
	if !errors.As(err, &partial) || partial.Vision != nil || partial.Audio == nil ||
		partial.Audio.Error() != "本次录制没有音轨" || len(observations) != 1 ||
		observations[0].ThreadID != "live:200" || observations[0].Modality != perception.ModalityVideo {
		t.Fatalf("应保留视觉并返回音轨原因：%+v %v", observations, err)
	}

	source, err = NewPipelineSource(newFakePipeline(t, "", errors.New("model URL?token=example-secret")))
	if err != nil {
		t.Fatal(err)
	}
	observations, err = source.ObserveSelected(t.Context(), "200", t.Context(), nil)
	if !errors.As(err, &partial) || partial.Vision == nil || partial.Audio != nil ||
		strings.Contains(err.Error(), "example-secret") || partial.Vision.Error() != "视觉模型调用失败" ||
		len(observations) != 0 {
		t.Fatalf("仅视觉失败应返回脱敏的视觉原因：%+v %v", observations, err)
	}
}

func TestControlledSourceAllDisabled(t *testing.T) {
	source, err := NewPipelineSource(newFakePipeline(t, "不应读到", nil))
	if err != nil {
		t.Fatal(err)
	}
	closed, cancel := context.WithCancel(t.Context())
	cancel()
	out, err := source.ObserveSelected(t.Context(), "200", closed, nil)
	if len(out) != 0 || err != nil {
		t.Fatalf("关闭后返回了观察或错误：%+v %v", out, err)
	}
}
