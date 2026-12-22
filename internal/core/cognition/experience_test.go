package cognition

import (
	"errors"
	"math"
	"testing"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/person"
)

func validInboundInput() ExperienceIngestInput {
	return ExperienceIngestInput{
		ID:            "exp-1",
		SourceEventID: "evt-001",
		SourceSeq:     1,
		OccurredAt:    time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC),
		Original:      person.Account{Channel: event.ChannelQQ, ExternalUserID: "user-1"},
		Access:        person.Access{Scope: event.ScopePublic},
		IngestSource:  IngestInboundEvent,
		Body:          "合成入站消息",
	}
}

func TestExperienceIngestInputValidate(t *testing.T) {
	t.Run("合法入站事件填充安全默认值", func(t *testing.T) {
		in := validInboundInput()
		got, err := in.Validate()
		if err != nil {
			t.Fatalf("期望通过，实际失败: %v", err)
		}
		if got.EventAuthenticity != RecordedInbound || got.SourceType != UserClaim || got.ClaimVeracity != UnverifiedClaim {
			t.Fatalf("默认值不符: %+v", got)
		}
	})

	t.Run("合法已确认出站动作", func(t *testing.T) {
		in := validInboundInput()
		in.IngestSource = IngestConfirmedAction
		in.ReceiptID = "rcpt-001"
		got, err := in.Validate()
		if err != nil {
			t.Fatalf("期望通过，实际失败: %v", err)
		}
		if got.EventAuthenticity != ActionVerified || got.SourceType != VerifiedReceipt || got.ClaimVeracity != VerifiedFact {
			t.Fatalf("confirmed_action 默认值不符: %+v", got)
		}
	})

	t.Run("合法系统观测自身经历与越权拦截", func(t *testing.T) {
		in := validInboundInput()
		in.Original = person.Account{Channel: event.ChannelSystem, ExternalUserID: "system:self"}
		in.IngestSource = IngestSystemObserved
		got, err := in.Validate()
		if err != nil {
			t.Fatalf("合法 system_observed 期望通过，实际失败: %v", err)
		}
		if got.EventAuthenticity != SystemObserved || got.SourceType != SystemObs || got.ClaimVeracity != VerifiedFact {
			t.Fatalf("system_observed 默认值不符: %+v", got)
		}
		badChannel := in
		badChannel.Original.Channel = event.ChannelLive
		if _, err := badChannel.Validate(); !errors.Is(err, ErrRejectedIngestSource) {
			t.Fatalf("非 system 通道伪造 system_observed 应拒绝，实际: %v", err)
		}
		badReceipt := in
		badReceipt.ReceiptID = "rcpt-1"
		if _, err := badReceipt.Validate(); !errors.Is(err, ErrRejectedIngestSource) {
			t.Fatalf("system_observed 携带 ReceiptID 应拒绝，实际: %v", err)
		}
	})

	t.Run("反回声室拒写非法来源", func(t *testing.T) {
		rejectedSources := []ExperienceIngestSource{
			"",
			"draft",
			"self_narrative",
			"reflection",
			"summary",
			"l2_v3",
			"llm_thought",
		}
		for _, src := range rejectedSources {
			in := validInboundInput()
			in.IngestSource = src
			_, err := in.Validate()
			if !errors.Is(err, ErrRejectedIngestSource) {
				t.Errorf("来源 %q 期望返回 ErrRejectedIngestSource，实际: %v", src, err)
			}
		}
	})

	t.Run("confirmed_action 缺少回执被拒绝", func(t *testing.T) {
		for _, rcpt := range []string{"", "   "} {
			in := validInboundInput()
			in.IngestSource = IngestConfirmedAction
			in.ReceiptID = rcpt
			_, err := in.Validate()
			if !errors.Is(err, ErrMissingReceipt) {
				t.Errorf("ReceiptID=%q 期望返回 ErrMissingReceipt，实际: %v", rcpt, err)
			}
		}
	})

	t.Run("inbound_event 禁止携带回执或伪造真实性", func(t *testing.T) {
		in := validInboundInput()
		in.ReceiptID = "rcpt-unexpected"
		if _, err := in.Validate(); !errors.Is(err, ErrRejectedIngestSource) {
			t.Fatalf("inbound_event 携带回执应被拒绝: %v", err)
		}

		in = validInboundInput()
		in.EventAuthenticity = ActionUnverified
		if _, err := in.Validate(); !errors.Is(err, ErrRejectedIngestSource) {
			t.Fatalf("inbound_event 伪造真实性应被拒绝: %v", err)
		}

		in = validInboundInput()
		in.SourceType = VerifiedReceipt
		if _, err := in.Validate(); !errors.Is(err, ErrRejectedIngestSource) {
			t.Fatalf("inbound_event 使用 verified_receipt 应被拒绝: %v", err)
		}
	})

	t.Run("向量边界校验", func(t *testing.T) {
		in := validInboundInput()
		in.Embedding = nil
		if _, err := in.Validate(); err != nil {
			t.Fatalf("nil 向量应允许: %v", err)
		}
		in.Embedding = []float32{}
		if _, err := in.Validate(); err != nil {
			t.Fatalf("空切片向量应允许: %v", err)
		}

		validVec := make([]float32, ExperienceEmbeddingDim)
		validVec[0] = 0.5
		in.Embedding = validVec
		if _, err := in.Validate(); err != nil {
			t.Fatalf("有效 1024 维向量应允许: %v", err)
		}

		zeroVec := make([]float32, ExperienceEmbeddingDim)
		in.Embedding = zeroVec
		if _, err := in.Validate(); !errors.Is(err, ErrInvalidEmbedding) {
			t.Fatalf("全零向量应被拒绝: %v", err)
		}

		for _, dim := range []int{1, 1023, 1025} {
			in.Embedding = make([]float32, dim)
			in.Embedding[0] = 1
			if _, err := in.Validate(); !errors.Is(err, ErrInvalidEmbedding) {
				t.Fatalf("维度 %d 应被拒绝: %v", dim, err)
			}
		}

		for _, badVal := range []float32{float32(math.NaN()), float32(math.Inf(1)), float32(math.Inf(-1))} {
			v := make([]float32, ExperienceEmbeddingDim)
			v[0] = badVal
			in.Embedding = v
			if _, err := in.Validate(); !errors.Is(err, ErrInvalidEmbedding) {
				t.Fatalf("非有限分量 %v 应被拒绝: %v", badVal, err)
			}
		}
	})
}

func TestExperienceQueryNormalizedLimit(t *testing.T) {
	if got := (ExperienceQuery{}).NormalizedLimit(); got != DefaultExperienceQueryLimit {
		t.Fatalf("默认上限期望 %d，实际 %d", DefaultExperienceQueryLimit, got)
	}
	if got := (ExperienceQuery{Limit: -5}).NormalizedLimit(); got != DefaultExperienceQueryLimit {
		t.Fatalf("负上限期望 %d，实际 %d", DefaultExperienceQueryLimit, got)
	}
	if got := (ExperienceQuery{Limit: 15}).NormalizedLimit(); got != 15 {
		t.Fatalf("有效上限期望 15，实际 %d", got)
	}
	if got := (ExperienceQuery{Limit: 999}).NormalizedLimit(); got != MaxExperienceQueryLimit {
		t.Fatalf("超限期望 %d，实际 %d", MaxExperienceQueryLimit, got)
	}
}

func TestExperienceEventSameContent(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 10, 0, 0, 123456000, time.UTC)
	a := ExperienceEvent{ID: "e1", SourceEventID: "s1", SourceSeq: 1, OccurredAt: t0, Body: "hello"}
	b := a
	b.OccurredAt = time.Time{}
	if !a.SameContent(b) {
		t.Fatal("零值 OccurredAt 应兼容等价")
	}
	b.OccurredAt = t0.In(time.FixedZone("UTC+8", 8*3600))
	if !a.SameContent(b) {
		t.Fatal("不同时区同一时刻应等价")
	}
	b.OccurredAt = t0.Add(time.Second)
	if a.SameContent(b) {
		t.Fatal("不同时间不应等价")
	}
}
