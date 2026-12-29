package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/id"
	p "RaiseMyFish/internal/core/person"
)

// ShadowStore 共享身份、经历、派生证据及治理的数据库事务边界。
type ShadowStore struct {
	embeddingScanMu            sync.Mutex
	coreAfter, experienceAfter string
	db                         *gorm.DB
	lessonMu                   sync.RWMutex
	lessonOpts                 c.LessonGovernanceOptions
}

func NewShadowStore(db *gorm.DB) *ShadowStore { return &ShadowStore{db: db} }

// SetLessonGovernance 配置程序性经验仓储的默认 L0 宪法基线与短返回观测回调。
func (s *ShadowStore) SetLessonGovernance(opts c.LessonGovernanceOptions) {
	s.lessonMu.Lock()
	defer s.lessonMu.Unlock()
	s.lessonOpts = opts
}

func (s *ShadowStore) lessonGovernance() c.LessonGovernanceOptions {
	s.lessonMu.RLock()
	defer s.lessonMu.RUnlock()
	return s.lessonOpts
}

var _ p.Store = (*ShadowStore)(nil)
var _ c.Store = (*ShadowStore)(nil)

// 单机阶段所有影子写先取唯一的事务锁，再读任何行，连空键也串行。
// READ COMMITTED 让等待者在下一条语句看到前一写者的提交，不沿用等待前的快照。
func (s *ShadowStore) write(ctx context.Context, fn func(*gorm.DB) error) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtextextended('rmf:cognition:shadow',0)), set_config('app.system_context','shadow_write',true)").Error; err != nil {
			return err
		}
		return fn(tx)
	}, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
}

func shadowCAS(r *gorm.DB) error {
	if r.Error != nil {
		return r.Error
	}
	if r.RowsAffected != 1 {
		return fmt.Errorf("影子对象不存在或版本冲突: %w", c.ErrConflict)
	}
	return nil
}

func identity(tx *gorm.DB, a p.Account) (p.ChannelIdentity, error) {
	v := p.ChannelIdentity{Account: a}
	err := tx.Raw("SELECT person_id,version,allow_private_channel FROM person_channel_identity WHERE channel=? AND external_user_id=?", a.Channel, a.ExternalUserID).Row().Scan(&v.PersonID, &v.Version, &v.AllowPrivateChannel)
	return v, err
}

func createPerson(tx *gorm.DB, key, role string) error {
	if err := tx.Exec("INSERT INTO person_entity VALUES (?) ON CONFLICT DO NOTHING", key).Error; err != nil {
		return err
	}
	data, err := json.Marshal(p.Relationship{PersonID: key, Role: role})
	if err != nil {
		return err
	}
	return tx.Exec("INSERT INTO person_relationship(person_id,version,snapshot) VALUES (?,0,?) ON CONFLICT DO NOTHING", key, string(data)).Error
}
func (s *ShadowStore) ResolveOrCreate(ctx context.Context, a p.Account) (p.ChannelIdentity, error) {
	var v p.ChannelIdentity
	if !a.Channel.Valid() || a.ExternalUserID == "" {
		return v, errors.New("账号无效")
	}
	err := s.write(ctx, func(tx *gorm.DB) error {
		old, err := identity(tx, a)
		if err == nil {
			v = old
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		v, err = createIdentity(tx, a)
		return err
	})
	if err != nil {
		return p.ChannelIdentity{}, err
	}
	return v, nil
}

// EnsureOwnerPrivateTrust 保留已有绑定及版本，使授权前同一绑定的经历仍可通过成长复核。
func (s *ShadowStore) EnsureOwnerPrivateTrust(ctx context.Context, ch event.Channel, owners []string) error {
	if ch != event.ChannelQQ && ch != event.ChannelDM {
		return errors.New("非私聊通道")
	}
	return s.write(ctx, func(tx *gorm.DB) error {
		for _, owner := range owners {
			owner = strings.TrimSpace(owner)
			if owner == "" {
				continue
			}
			account := p.Account{Channel: ch, ExternalUserID: owner}
			v, err := identity(tx, account)
			if errors.Is(err, sql.ErrNoRows) {
				v, err = createIdentity(tx, account)
			}
			if err != nil {
				return err
			}
			if !v.AllowPrivateChannel {
				if err := shadowCAS(tx.Exec("UPDATE person_channel_identity SET allow_private_channel=true WHERE channel=? AND external_user_id=? AND version=?", ch, owner, v.Version)); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func createIdentity(tx *gorm.DB, a p.Account) (p.ChannelIdentity, error) {
	v := p.ChannelIdentity{Account: a, PersonID: "person:" + id.New("p"), Version: 1}
	if err := createPerson(tx, v.PersonID, "stranger"); err != nil {
		return p.ChannelIdentity{}, err
	}
	err := tx.Exec("INSERT INTO person_channel_identity(channel,external_user_id,person_id,version) VALUES (?,?,?,1)", a.Channel, a.ExternalUserID, v.PersonID).Error
	return v, err
}

func (s *ShadowStore) Bind(ctx context.Context, x p.Change, to string, trust bool) (p.ChannelIdentity, error) {
	return s.change(ctx, x, p.Bind, to, trust)
}
func (s *ShadowStore) Unbind(ctx context.Context, x p.Change) (p.ChannelIdentity, error) {
	return s.change(ctx, x, p.Unbind, "", false)
}
func (s *ShadowStore) SplitMerged(ctx context.Context, x p.Change) (p.ChannelIdentity, error) {
	return s.change(ctx, x, p.Split, "", false)
}

func (s *ShadowStore) change(ctx context.Context, x p.Change, op p.Operation, to string, trust bool) (p.ChannelIdentity, error) {
	var next p.ChannelIdentity
	err := s.write(ctx, func(tx *gorm.DB) error {
		return changeIdentity(tx, x, op, to, trust, &next)
	})
	if err != nil {
		return p.ChannelIdentity{}, err
	}
	return next, nil
}
func changeIdentity(tx *gorm.DB, x p.Change, op p.Operation, to string, trust bool, result *p.ChannelIdentity) error {
	v, err := identity(tx, x.Account)
	if err != nil {
		return err
	}
	if v.Version != x.Version || x.Operator == "" || x.At.IsZero() || x.Reason == "" {
		return errors.New("身份变更无效或版本过期")
	}
	switch op {
	case p.Unbind:
		to = "person:" + id.New("p")
		if err := createPerson(tx, to, "stranger"); err != nil {
			return err
		}
	case p.Split:
		log, err := mergeHistory(tx, x.Account)
		if err != nil {
			return err
		}
		to = p.SplitTarget(log)
		if to == "" {
			return errors.New("无可拆分的绑定")
		}
	case p.Bind:
		if to == v.PersonID && trust == v.AllowPrivateChannel {
			return errors.New("重复绑定")
		}
	}
	for _, key := range slices.Compact([]string{v.PersonID, to}) {
		r, err := relationship(tx, key)
		if err != nil {
			return err
		}
		r.Disputed = true
		r.SharedTopics = nil
		r.LastSeenByChannel = nil
		r.InteractionStyle = ""
		r.TrustBoundary = ""
		if err := saveRelation(tx, r); err != nil {
			return err
		}
	}
	next := p.ChannelIdentity{Account: x.Account, Version: v.Version + 1, PersonID: to, AllowPrivateChannel: trust}
	if err := shadowCAS(tx.Exec(`UPDATE person_channel_identity SET person_id=?,version=version+1,allow_private_channel=?
 WHERE channel=? AND external_user_id=? AND version=?`, to, trust, x.Channel, x.ExternalUserID, x.Version)); err != nil {
		return err
	}
	data, err := json.Marshal(p.MergeLogEntry{Change: x, Operation: op, FromPersonID: v.PersonID, ToPersonID: to, AllowPrivateChannel: trust})
	if err != nil {
		return err
	}
	if err := tx.Exec("INSERT INTO person_identity_merge_log(channel,external_user_id,version,entry) VALUES (?,?,?,?)", x.Channel, x.ExternalUserID, x.Version, string(data)).Error; err != nil {
		return err
	}
	if v.PersonID != to || v.AllowPrivateChannel && !trust {
		if err := tx.Exec(`UPDATE core_memory_index SET status='superseded',valid_until=GREATEST(valid_from,rmf_now()),updated_at=rmf_now()
 WHERE original_channel=? AND external_user_id=? AND scope='user_private' AND status='active'`, x.Channel, x.ExternalUserID).Error; err != nil {
			return err
		}
	}
	*result = next
	if err := reassign(tx, next); err != nil {
		return err
	}
	return reassignTemporal(tx, next, v.PersonID != to)
}

// 只读取重归属所需元数据，不拷贝正文或改变既有撤回状态。
func reassign(tx *gorm.DB, v p.ChannelIdentity) error {
	var rows []struct{ ID, Scope, OwnerPersonID, SourceType, Veracity string }
	if err := tx.Raw(`SELECT id,scope,owner_person_id,source_type,veracity FROM cog_experience
 WHERE original_channel=? AND external_user_id=? ORDER BY id`, v.Channel, v.ExternalUserID).Scan(&rows).Error; err != nil {
		return err
	}
	for _, r := range rows {
		e := c.ExperienceEvent{Original: v.Account, SourceType: c.SourceType(r.SourceType), ClaimVeracity: c.Veracity(r.Veracity)}
		e.Scope = event.Scope(r.Scope)
		e.OwnerPersonID = r.OwnerPersonID
		e = e.Reassign(v)
		if err := shadowCAS(tx.Exec(`UPDATE cog_experience SET person_id=?,binding_version=?,owner_person_id=?,source_type=?,veracity=?,embedding=NULL WHERE id=?`,
			e.PersonID, e.BindingVersion, e.OwnerPersonID, e.SourceType, e.ClaimVeracity, r.ID)); err != nil {
			return err
		}
		if err := invalidateLinks(tx, r.ID); err != nil {
			return err
		}
	}
	return nil
}

func (s *ShadowStore) MergeLog(ctx context.Context, a p.Account) ([]p.MergeLogEntry, error) {
	return mergeHistory(s.db.WithContext(ctx), a)
}
func mergeHistory(tx *gorm.DB, a p.Account) ([]p.MergeLogEntry, error) {
	var rows []struct{ Entry string }
	if err := tx.Raw("SELECT entry::text FROM person_identity_merge_log WHERE channel=? AND external_user_id=? ORDER BY version", a.Channel, a.ExternalUserID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	log := make([]p.MergeLogEntry, len(rows))
	for i, r := range rows {
		if err := json.Unmarshal([]byte(r.Entry), &log[i]); err != nil {
			return nil, err
		}
	}
	return log, nil
}
func (s *ShadowStore) Relationship(ctx context.Context, key string) (p.Relationship, error) {
	var r p.Relationship
	err := s.withSystemTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}, func(tx *gorm.DB) error {
		var err error
		r, err = relationship(tx, key)
		return err
	})
	return r, err
}
func relationship(tx *gorm.DB, key string) (p.Relationship, error) {
	var data []byte
	var r p.Relationship
	err := tx.Raw("SELECT snapshot FROM person_relationship WHERE person_id=?", key).Row().Scan(&data)
	// 0012 只建表，预置主人在首次写入时物化。
	if errors.Is(err, sql.ErrNoRows) && key == p.OwnerID {
		return p.Relationship{PersonID: key, Role: "owner"}, nil
	}
	if err != nil {
		return r, err
	}
	err = json.Unmarshal(data, &r)
	return r, err
}
func (s *ShadowStore) SaveRelationship(ctx context.Context, r p.Relationship) error {
	return s.write(ctx, func(tx *gorm.DB) error { return saveRelation(tx, r) })
}
func saveRelation(tx *gorm.DB, r p.Relationship) error {
	if (r.Role == "owner") != (r.PersonID == p.OwnerID) {
		return errors.New("关系角色无效")
	}
	if r.PersonID == p.OwnerID {
		if err := createPerson(tx, p.OwnerID, "owner"); err != nil {
			return err
		}
	}
	old := r.Version
	r.Version++
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return shadowCAS(tx.Exec("UPDATE person_relationship SET version=version+1,snapshot=? WHERE person_id=? AND version=?", string(data), r.PersonID, old))
}

// BindOwnerIdentities 新账号直接绑定，旧账号复用有审计、版本检查和经历重归属的绑定流程。
func (s *ShadowStore) BindOwnerIdentities(ctx context.Context, ch event.Channel, owners []string) error {
	trust, valid := p.OwnerBinding(ch)
	if !valid {
		return errors.New("无效主人通道")
	}
	return s.write(ctx, func(tx *gorm.DB) error {
		if err := createPerson(tx, p.OwnerID, "owner"); err != nil {
			return err
		}
		for _, uid := range owners {
			uid = strings.TrimSpace(uid)
			if uid == "" {
				continue
			}
			a := p.Account{Channel: ch, ExternalUserID: uid}
			v, err := identity(tx, a)
			if errors.Is(err, sql.ErrNoRows) {
				if err := tx.Exec("INSERT INTO person_channel_identity(channel,external_user_id,person_id,version,allow_private_channel) VALUES (?,?,?,1,?)", ch, uid, p.OwnerID, trust).Error; err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
			if v.PersonID == p.OwnerID && v.AllowPrivateChannel == trust {
				continue
			}
			x := p.Change{Account: a, Version: v.Version, Operator: "system:config", Reason: "配置主人账号", At: time.Now().UTC()}
			if err := changeIdentity(tx, x, p.Bind, p.OwnerID, trust, &v); err != nil {
				return err
			}
		}
		return nil
	})
}
