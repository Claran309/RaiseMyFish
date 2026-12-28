package pg

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

func TestFormatHalfVecValidationAndNormalization(t *testing.T) {
	if _, err := formatHalfVec(make([]float32, 10)); !errors.Is(err, ErrInvalidEmbedding) {
		t.Fatalf("维度错误应返回 ErrInvalidEmbedding，实际: %v", err)
	}
	if _, err := formatHalfVec(make([]float32, EmbeddingDimensions)); !errors.Is(err, ErrInvalidEmbedding) {
		t.Fatalf("零向量应返回 ErrInvalidEmbedding，实际: %v", err)
	}
	nanVec := make([]float32, EmbeddingDimensions)
	nanVec[0] = float32(math.NaN())
	if _, err := formatHalfVec(nanVec); !errors.Is(err, ErrInvalidEmbedding) {
		t.Fatalf("NaN 向量应返回 ErrInvalidEmbedding，实际: %v", err)
	}

	valid := make([]float32, EmbeddingDimensions)
	valid[0] = 3
	valid[1] = 4
	lit, err := formatHalfVec(valid)
	if err != nil {
		t.Fatalf("合法向量格式化失败: %v", err)
	}
	if !strings.HasPrefix(lit, "[0.6,0.8,0,") || !strings.HasSuffix(lit, ",0]") {
		t.Fatalf("归一化向量字面量不符合预期: %s...", lit[:min(32, len(lit))])
	}
}

func TestTextArrayRoundTrip(t *testing.T) {
	in := textArray{"step-1", `step,"quoted"`, `step\slash`}
	val, err := in.Value()
	if err != nil {
		t.Fatalf("序列化 text[] 失败: %v", err)
	}
	var out textArray
	if err := out.Scan(val); err != nil {
		t.Fatalf("反序列化 text[] 失败: %v", err)
	}
	if len(out) != len(in) {
		t.Fatalf("text[] 长度不一致: want=%d got=%d", len(in), len(out))
	}
	for i := range in {
		if out[i] != in[i] {
			t.Fatalf("text[%d] 不一致: want=%q got=%q", i, in[i], out[i])
		}
	}
}

func TestCheckSessionLeaseGuard(t *testing.T) {
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	future := now.Add(30 * time.Second)
	past := now.Add(-1 * time.Second)

	base := Session{
		Status:       SessionStatusLeasedRunning,
		FencingToken: 7,
		LeaseOwner:   "worker-a",
		LeaseUntil:   &future,
	}
	if err := checkSessionLeaseGuard(base, now, 7, "worker-a", false); err != nil {
		t.Fatalf("有效租约应通过校验，实际: %v", err)
	}
	if err := checkSessionLeaseGuard(base, now, 6, "worker-a", false); !errors.Is(err, ErrStaleFencingToken) {
		t.Fatalf("旧 fencing_token 应返回 ErrStaleFencingToken，实际: %v", err)
	}
	if err := checkSessionLeaseGuard(base, now, 7, "worker-b", false); !errors.Is(err, ErrStaleFencingToken) {
		t.Fatalf("不同 lease_owner 应返回 ErrStaleFencingToken，实际: %v", err)
	}
	expired := base
	expired.LeaseUntil = &past
	if err := checkSessionLeaseGuard(expired, now, 7, "worker-a", false); !errors.Is(err, ErrLeaseExpired) {
		t.Fatalf("过期租约应返回 ErrLeaseExpired，实际: %v", err)
	}
	preempting := base
	preempting.Status = SessionStatusPreempting
	if err := checkSessionLeaseGuard(preempting, now, 7, "worker-a", false); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("不允许 preempting 时应返回 ErrInvalidTransition，实际: %v", err)
	}
	if err := checkSessionLeaseGuard(preempting, now, 7, "worker-a", true); err != nil {
		t.Fatalf("允许 preempting 时应放行，实际: %v", err)
	}
}

func TestStoreArgumentValidationWithoutDB(t *testing.T) {
	s := New(nil)
	ctx := context.Background()

	if _, err := s.CreateSession(ctx, CreateSessionParams{OwnerPersonID: "*", WorldID: "media_watch"}); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("通配符 owner_person_id 应被拒绝，实际: %v", err)
	}
	if _, _, err := s.ClaimNextTicket(ctx, "", 0); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("空 lease_owner 应被拒绝，实际: %v", err)
	}
	if _, err := s.SearchEpisodes(ctx, SearchEpisodesParams{OwnerPersonID: "person:a", Embedding: make([]float32, EmbeddingDimensions)}); !errors.Is(err, ErrInvalidEmbedding) {
		t.Fatalf("缺失 embedding_model_id 应被拒绝，实际: %v", err)
	}
	if _, _, err := s.ClaimNextTicket(ctx, "worker-1", 91*time.Second); !errors.Is(err, ErrInvalidArgument) {
		t.Fatalf("超过 90s 的 lease_ttl 应被拒绝，实际: %v", err)
	}
}
