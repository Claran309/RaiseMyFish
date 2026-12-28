package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/context"
	"RaiseMyFish/internal/core/person"
)

func (s *RuntimeStore) SaveArtifact(ctx context.Context, a person.Audience, x c.ToolArtifact) error {
	if x.ID == "" || x.ToolName == "" || x.TokenEst < 0 {
		return errors.New("工具产物无效")
	}
	if x.CreatedAt.IsZero() {
		x.CreatedAt = effectiveNow(ctx)
	}
	return s.write(ctx, a, x.RuntimeKey, func(tx *gorm.DB) error {
		return tx.Exec(`INSERT INTO tool_artifacts(id,scope,channel,thread_id,owner_id,tool_name,content,byte_size,token_est,created_at)
 VALUES (?,?,?,?,?,?,?,?,?,?)`, x.ID, x.Scope, x.Channel, x.ThreadID, x.OwnerID, x.ToolName, x.Content, len(x.Content), x.TokenEst, x.CreatedAt).Error
	})
}

func (s *RuntimeStore) ReadArtifact(ctx context.Context, a person.Audience, k c.RuntimeKey, id string, offset, limit int) (c.ToolArtifact, bool, error) {
	if !k.Allows(a) || offset < 0 || limit <= 0 || offset >= 1<<31-1 || limit >= 1<<31 {
		return c.ToolArtifact{}, false, errors.New("工具产物读取范围无效")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	x := c.ToolArtifact{RuntimeKey: k, ID: id}
	err := WithScopedTx(ctx, s.db, a, func(tx *gorm.DB) error {
		return tx.Raw(`SELECT tool_name,substr(content, ?::integer, ?::integer),byte_size,token_est,created_at
 FROM tool_artifacts WHERE scope=? AND channel=? AND thread_id=? AND owner_id=? AND id=?`, offset+1, limit, k.Scope, k.Channel, k.ThreadID, k.OwnerID, id).Row().Scan(&x.ToolName, &x.Content, &x.ByteSize, &x.TokenEst, &x.CreatedAt)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return c.ToolArtifact{}, false, nil
	}
	if err != nil {
		return c.ToolArtifact{}, false, fmt.Errorf("读取工具产物: %w", err)
	}
	return x, true, nil
}
