package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/person"
)

type RuntimeStore struct{ db *gorm.DB }

func NewRuntimeStore(db *gorm.DB) *RuntimeStore { return &RuntimeStore{db: db} }

var _ c.CompactionStore = (*RuntimeStore)(nil)
var _ c.ArtifactStore = (*RuntimeStore)(nil)

// 写入只使用事务局部系统上下文，私聊在同一个事务中复核绑定。
func (s *RuntimeStore) write(ctx context.Context, a person.Audience, k c.RuntimeKey, fn func(*gorm.DB) error) error {
	if !k.Allows(a) {
		return errors.New("运行时写入范围无效")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return WithSystemTxOptions(ctx, s.db, ScopedTxOptions{}, func(tx *gorm.DB) error {
		if a.IsPrivate {
			sc, err := resolveScopedContext(tx, a)
			if err != nil {
				return err
			}
			if !sc.PrivateVerified {
				return errors.New("运行时私聊授权已失效")
			}
		}
		return fn(tx)
	})
}

func (s *RuntimeStore) SaveCompaction(ctx context.Context, a person.Audience, x c.CompactionSnapshot) error {
	if !x.Normalize() {
		return errors.New("压缩快照无效")
	}
	side, err := json.Marshal(x.SideConstraints)
	if err != nil {
		return fmt.Errorf("编码侧向约束: %w", err)
	}
	if x.CreatedAt.IsZero() {
		x.CreatedAt = effectiveNow(ctx)
	}
	return s.write(ctx, a, x.RuntimeKey, func(tx *gorm.DB) error {
		return tx.Exec(`INSERT INTO session_compactions
 (id,scope,channel,thread_id,owner_id,start_seq,end_seq,summary_text,side_constraints_json,source_token_count,compacted_token_count,tail_keep_turns,thrash_count,created_at)
 VALUES (?,?,?,?,?,?,?,?,?::jsonb,?,?,?,?,?)`, x.ID, x.Scope, x.Channel, x.ThreadID, x.OwnerID, x.StartSeq, x.EndSeq, x.SummaryText, string(side), x.SourceTokenCount, x.CompactedTokenCount, x.TailKeepTurns, x.ThrashCount, x.CreatedAt).Error
	})
}

func (s *RuntimeStore) ListCompactions(ctx context.Context, a person.Audience, k c.RuntimeKey, limit int) ([]c.CompactionSnapshot, error) {
	if !k.Allows(a) || limit <= 0 {
		return nil, errors.New("压缩读取范围无效")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var out []c.CompactionSnapshot
	err := WithScopedTx(ctx, s.db, a, func(tx *gorm.DB) error {
		rows, err := tx.Raw(`SELECT id,start_seq,end_seq,summary_text,side_constraints_json,source_token_count,compacted_token_count,tail_keep_turns,thrash_count,created_at
 FROM session_compactions WHERE scope=? AND channel=? AND thread_id=? AND owner_id=?
 ORDER BY end_seq DESC,created_at DESC,id COLLATE "C" DESC LIMIT ?`, k.Scope, k.Channel, k.ThreadID, k.OwnerID, limit).Rows()
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			x := c.CompactionSnapshot{RuntimeKey: k}
			var raw []byte
			if err := rows.Scan(&x.ID, &x.StartSeq, &x.EndSeq, &x.SummaryText, &raw, &x.SourceTokenCount, &x.CompactedTokenCount, &x.TailKeepTurns, &x.ThrashCount, &x.CreatedAt); err != nil {
				return err
			}
			if err := json.Unmarshal(raw, &x.SideConstraints); err != nil {
				return fmt.Errorf("解码侧向约束: %w", err)
			}
			out = append(out, x)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("读取压缩快照: %w", err)
	}
	return out, nil
}

func (s *RuntimeStore) LatestCompaction(ctx context.Context, a person.Audience, k c.RuntimeKey) (c.CompactionSnapshot, bool, error) {
	rows, err := s.ListCompactions(ctx, a, k, 1)
	if len(rows) == 0 {
		return c.CompactionSnapshot{}, false, err
	}
	return rows[0], true, nil
}
