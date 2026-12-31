package postgres

import (
	p "RaiseMyFish/internal/core/plugin"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"gorm.io/gorm"
	"time"
)

type PluginStore struct{ db *gorm.DB }

func NewPluginStore(db *gorm.DB) *PluginStore { return &PluginStore{db} }
func (s *PluginStore) Get(ctx context.Context, id, key string) (json.RawMessage, bool, error) {
	if err := p.ValidateKey(id, key); err != nil {
		return nil, false, err
	}
	var raw []byte
	err := s.db.WithContext(ctx).Raw("SELECT value_json FROM plugin_kv WHERE plugin_id=? AND scope_key=? AND (expires_at IS NULL OR expires_at>clock_timestamp())", id, key).Row().Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return raw, err == nil, err
}
func (s *PluginStore) Put(ctx context.Context, id, key string, v json.RawMessage, at *time.Time) error {
	if err := p.ValidateKey(id, key); err != nil {
		return err
	}
	if !json.Valid(v) {
		return errors.New("JSON 无效")
	}
	return s.db.WithContext(ctx).Exec(`INSERT INTO plugin_kv(plugin_id,scope_key,value_json,expires_at) VALUES(?,?,?::jsonb,?)
 ON CONFLICT(plugin_id,scope_key) DO UPDATE SET value_json=excluded.value_json,expires_at=excluded.expires_at,updated_at=now()`, id, key, string(v), at).Error
}
func (s *PluginStore) Delete(ctx context.Context, id, key string) error {
	if err := p.ValidateKey(id, key); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Exec("DELETE FROM plugin_kv WHERE plugin_id=? AND scope_key=?", id, key).Error
}
func (s *PluginStore) CleanupExpired(ctx context.Context, id string) (int64, error) {
	if err := p.ValidateKey(id, "*"); err != nil {
		return 0, err
	}
	r := s.db.WithContext(ctx).Exec("DELETE FROM plugin_kv WHERE plugin_id=? AND expires_at<=clock_timestamp()", id)
	return r.RowsAffected, r.Error
}
func (s *PluginStore) Replace(ctx context.Context, id string, v []p.Prototype) error {
	if err := p.ValidatePrototypes(id, v); err != nil {
		return err
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended(?,32))", id).Error; err != nil {
			return err
		}
		if err := tx.Exec("DELETE FROM plugin_prototypes WHERE plugin_id=?", id).Error; err != nil {
			return err
		}
		for _, item := range v {
			var vector any
			if len(item.Embedding) > 0 {
				raw, err := json.Marshal(item.Embedding)
				if err != nil {
					return err
				}
				vector = string(raw)
			}
			if err := tx.Exec("INSERT INTO plugin_prototypes(plugin_id,kind,phrase,embedding_half) VALUES(?,?,?,?::halfvec)", id, item.Kind, item.Phrase, vector).Error; err != nil {
				return err
			}
		}
		return nil
	})
}
func (s *PluginStore) List(ctx context.Context, id string) ([]p.Prototype, error) {
	if err := p.ValidateKey(id, "*"); err != nil {
		return nil, err
	}
	var rows []struct{ Kind, Phrase, Vector string }
	err := s.db.WithContext(ctx).Raw("SELECT kind,phrase,coalesce(embedding_half::text,'null') AS vector FROM plugin_prototypes WHERE plugin_id=? ORDER BY id", id).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	var out []p.Prototype
	for _, r := range rows {
		v := p.Prototype{Kind: r.Kind, Phrase: r.Phrase}
		if err := json.Unmarshal([]byte(r.Vector), &v.Embedding); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
