package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"

	c "RaiseMyFish/internal/core/cognition"
	"RaiseMyFish/internal/core/memory"
	p "RaiseMyFish/internal/core/person"
)

const sharedMemoryGate = `(current_setting('app.cross_channel_mode',true)='shared_all' AND (
 (d.scope='user_private' AND current_setting('app.scope',true)='room'
  AND current_setting('app.channel',true) IN ('live','comment')
  AND NULLIF(current_setting('app.thread_id',true),'') IS NOT NULL)
 OR (d.scope='user_private' AND current_setting('app.scope',true)='room'
  AND current_setting('app.channel',true)='qq' AND lower(current_setting('app.thread_id',true)) LIKE '%:group:%')
 OR (d.scope='user_private' AND current_setting('app.scope',true)='room'
  AND current_setting('app.channel',true)='qq' AND current_setting('app.is_private',true)='true'
  AND lower(current_setting('app.thread_id',true)) NOT LIKE '%:group:%'
  AND d.owner_person_id=NULLIF(current_setting('app.shared_dm_person_id',true),'')
  AND d.owner_person_id<>'person:owner')
 OR (d.scope='room' AND d.channel IN ('qq','live','comment')
  AND ((current_setting('app.private_verified',true)='true'
  AND current_setting('app.scope',true) IN ('user_private','system'))
  OR (current_setting('app.scope',true)='room' AND current_setting('app.channel',true)='qq'
  AND current_setting('app.is_private',true)='true')))
))`

// 正文和向量查询共用数据库强制受众门。账号、主体、信任在同一语句快照复核。
const visibleShadow = ` AND d.status='active' AND (` + sharedMemoryGate + ` OR
 d.scope='public' OR (d.scope='room' AND d.channel=? AND d.thread_id=?)
 OR ((d.scope='user_private' OR (d.scope='system' AND d.owner_person_id='person:owner'))
 AND d.owner_person_id=? AND ? AND ? AND EXISTS (
 SELECT 1 FROM person_channel_identity a WHERE a.channel=? AND a.external_user_id=?
 AND a.person_id=d.owner_person_id AND a.allow_private_channel)))`

// 仅经历与核心索引有可验证的参与主体；不可用于整屋摘要、工具产物等。
const visibleMemory = ` AND d.status='active' AND d.valid_from<=rmf_now() AND (d.valid_until IS NULL OR d.valid_until>rmf_now()) AND (` + sharedMemoryGate + ` OR
 d.scope='public'
 OR (d.scope='room' AND (
    (current_setting('app.scope',true)='room' AND d.channel=? AND d.thread_id=? AND d.thread_id<>'' AND d.origin<>'owner_shared')
    OR (d.person_id='person:owner' AND (d.shared_cross_channel OR (
      d.origin='owner_shared' AND d.owner_person_id='person:owner'
      AND current_setting('app.scope',true)='room' AND current_setting('app.trusted_owner_room',true)='true'
      AND EXISTS(SELECT 1 FROM trusted_owner_rooms t WHERE t.enabled
       AND t.channel=current_setting('app.channel',true) AND t.thread_id=current_setting('app.thread_id',true)))))))
 OR (?<>'' AND ? AND ? AND current_setting('app.private_verified',true)='true'
    AND EXISTS(SELECT 1 FROM person_channel_identity a WHERE a.channel=? AND a.external_user_id=?
      AND a.person_id=current_setting('app.person_id',true) AND a.allow_private_channel
      AND ((d.scope='room' AND d.channel IN ('qq','live','comment') AND d.person_id=a.person_id)
        OR (d.scope='user_private' AND d.owner_person_id=a.person_id)
        OR (d.scope='system' AND a.person_id='person:owner' AND d.owner_person_id=a.person_id))))
 )`

const currentUnit = ` AND d.valid_from<=statement_timestamp() AND (d.valid_until IS NULL OR d.valid_until>statement_timestamp())`

func audienceArgs(u p.Audience) []any {
	return []any{u.Channel, u.ThreadID, u.PersonID, u.PrivateSession(), u.AllowPrivateChannel, u.Channel, u.ExternalUserID}
}

const experienceFields = `id,source_event_id,source_seq,original_channel,external_user_id,person_id,binding_version,
 scope,owner_person_id,thread_id,channel,authenticity,veracity,source_type,status,receipt_id,supersedes_id,body,occurred_at`

const experienceByID = "SELECT " + experienceFields + " FROM cog_experience d WHERE id=?"

func scanExperience(row interface{ Scan(...any) error }) (c.ExperienceEvent, error) {
	var e c.ExperienceEvent
	err := row.Scan(
		&e.ID, &e.SourceEventID, &e.SourceSeq, &e.Original.Channel, &e.Original.ExternalUserID, &e.PersonID, &e.BindingVersion,
		&e.Scope, &e.OwnerPersonID, &e.ThreadID, &e.Channel, &e.EventAuthenticity, &e.ClaimVeracity, &e.SourceType, &e.Status, &e.ReceiptID, &e.SupersedesID, &e.Body, &e.OccurredAt)
	if err != nil {
		return c.ExperienceEvent{}, err
	}
	e.OccurredAt = e.OccurredAt.UTC()
	return e, nil
}

func (s *ShadowStore) Experience(ctx context.Context, id string, u p.Audience) (c.ExperienceEvent, error) {
	const query = experienceByID + visibleMemory
	var out c.ExperienceEvent
	err := s.withScopedMemoryTx(ctx, u, nil, func(tx *gorm.DB, _ ScopedContext) error {
		var err error
		out, err = scanExperience(tx.Raw(query, append([]any{id}, audienceArgs(u)...)...).Row())
		return err
	})
	return out, err
}

func (s *ShadowStore) RecordExperience(ctx context.Context, e c.ExperienceEvent) error {
	if !e.Valid() {
		return errors.New("经历无效")
	}
	return s.write(ctx, recordExperienceTx(e))
}

// recordExperienceTx 由持有影子写锁且已校验输入的采集端复用。
func recordExperienceTx(e c.ExperienceEvent) func(*gorm.DB) error {
	return func(tx *gorm.DB) error {
		v, err := identity(tx, e.Original)
		if err != nil {
			return err
		}
		if v.Version != e.BindingVersion || v.PersonID != e.PersonID {
			return errors.New("经历归属已变更")
		}
		var blocked bool
		if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM cog_redaction_tombstone WHERE source_event_id=?)", e.SourceEventID).Row().Scan(&blocked); err != nil {
			return err
		}
		if blocked {
			return errors.New("来源已被墓碑屏蔽")
		}
		old, err := scanExperience(tx.Raw(experienceByID, e.ID).Row())
		if err == nil {
			if old.SameContent(e) {
				return nil
			}
			return errors.New("经历 ID 冲突")
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if e.SupersedesID != "" {
			var ok bool
			if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM cog_experience WHERE id=? AND source_seq<? AND scope=? AND owner_person_id=? AND thread_id=? AND channel=?)`,
				e.SupersedesID, e.SourceSeq, e.Scope, e.OwnerPersonID, e.ThreadID, e.Channel).Row().Scan(&ok); err != nil {
				return err
			}
			if !ok {
				return errors.New("更正链无效")
			}
		}
		var occurredAt any
		if !e.OccurredAt.IsZero() {
			occurredAt = e.OccurredAt.UTC().Truncate(time.Microsecond)
		}
		return tx.Exec("INSERT INTO cog_experience ("+experienceFields+",lex_tsv) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,COALESCE(?,now()),to_tsvector('simple',?))",
			e.ID, e.SourceEventID, e.SourceSeq, e.Original.Channel, e.Original.ExternalUserID, e.PersonID, e.BindingVersion, e.Scope, e.OwnerPersonID, e.ThreadID, e.Channel,
			e.EventAuthenticity, e.ClaimVeracity, e.SourceType, e.Status, e.ReceiptID, e.SupersedesID, e.Body, occurredAt, memory.LexicalText(e.Body)).Error
	}
}

func (s *ShadowStore) Tombstone(ctx context.Context, source string) (c.RedactionTombstone, error) {
	var t c.RedactionTombstone
	err := s.db.WithContext(ctx).Raw("SELECT source_event_id,operator_id,operation,reason,applied_at FROM cog_redaction_tombstone WHERE source_event_id=?", source).Row().Scan(
		&t.SourceEventID, &t.OperatorID, &t.Operation, &t.Reason, &t.At)
	t.At = t.At.UTC()
	return t, err
}
func (s *ShadowStore) ApplyTombstone(ctx context.Context, t c.RedactionTombstone) error {
	if !t.Valid() {
		return errors.New("墓碑无效")
	}
	return s.write(ctx, func(tx *gorm.DB) error {
		r := tx.Exec(`INSERT INTO cog_redaction_tombstone(source_event_id,operator_id,operation,reason,applied_at) VALUES (?,?,?,?,?)
 ON CONFLICT(source_event_id) DO UPDATE SET operator_id=excluded.operator_id,operation=excluded.operation,
 reason=excluded.reason,applied_at=excluded.applied_at
 WHERE cog_redaction_tombstone.operation='retract' AND excluded.operation='privacy_delete'`,
			t.SourceEventID, t.OperatorID, t.Operation, t.Reason, t.At)
		if r.Error != nil || r.RowsAffected == 0 {
			return r.Error
		}
		// 微提取可独立于经历写入。先擦除该来源全部版本，再处理可选的经历。
		if err := tx.Exec(`UPDATE core_memory_index SET status='redacted',summary='',embedding_half=NULL,lex_tsv=NULL,
 valid_until=GREATEST(valid_from,rmf_now()),updated_at=rmf_now() WHERE source_event_id=?`, t.SourceEventID).Error; err != nil {
			return err
		}
		status := c.Retracted
		if t.Operation == c.PrivacyDelete {
			status = c.Redacted
		}
		var id string
		err := tx.Raw("UPDATE cog_experience SET body='',lex_tsv=NULL,embedding=NULL,status=?,veracity='retracted' WHERE source_event_id=? RETURNING id", status, t.SourceEventID).Row().Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		// 墓碑同步擦除衍生内容，多版本区间也不能残留正文。
		if err := tx.Exec(`UPDATE cog_state_edge SET summary_text='',value_json='null'::jsonb,
			status=CASE WHEN status='superseded' THEN status ELSE 'retracted' END,disputed_with=NULL
			WHERE source_experience_id=?`, id).Error; err != nil {
			return err
		}
		if err := tx.Exec(`UPDATE cog_commitment SET action_summary='',
			status=CASE WHEN status IN ('active','proposed') THEN 'cancelled' ELSE status END
			WHERE source_experience_id=?`, id).Error; err != nil {
			return err
		}
		return invalidateLinks(tx, id)
	})
}

// 从反向索引删除失效边，剩余边按原顺序保留。不可把已被取代的条目重新置为可重建。
func invalidateLinks(tx *gorm.DB, id string) error {
	var targets []struct {
		IsUnit   bool
		TargetID string
	}
	if err := tx.Raw(`WITH direct AS (DELETE FROM cog_evidence_link WHERE experience_id=? RETURNING is_unit,target_id), indirect AS (DELETE FROM cog_privacy_dependency WHERE experience_id=? RETURNING is_unit,target_id) SELECT * FROM direct UNION SELECT * FROM indirect`, id, id).Scan(&targets).Error; err != nil {
		return err
	}
	const invalidate = `body='',summary=NULL,version=version+1,governed=true,
 status=CASE WHEN NOT EXISTS(SELECT 1 FROM cog_evidence_link WHERE is_unit=? AND target_id=?) THEN 'retracted'
 WHEN status='active' THEN 'needs_rebuild' ELSE status END WHERE id=?`
	const episode = "UPDATE cog_episode SET " + invalidate
	const unit = "UPDATE cog_unit SET embedding=NULL, " + invalidate
	for _, k := range targets {
		update := episode
		if k.IsUnit {
			update = unit
		}
		if err := shadowCAS(tx.Exec(update, k.IsUnit, k.TargetID, k.TargetID)); err != nil {
			return err
		}
	}
	return nil
}

type shadowSummary struct {
	People  []string
	Sources []c.SourceType
}
type shadowView struct {
	c.CognitionUnit
	shadowSummary
	governed bool
}

// 同一快照取正文与有序引用。治理读取只选空串，避免拉取正文。
func loadView(tx *gorm.DB, key c.Target, audience *p.Audience, metadata bool) (shadowView, error) {
	var v shadowView
	var summary, refs []byte
	var until sql.NullTime
	const fields = "SELECT d.id,d.scope,d.owner_person_id,d.thread_id,d.channel,d.version,d.status,d.governed,d.summary,"
	const links = `,(SELECT jsonb_agg(jsonb_build_object('ID',experience_id,'BindingVersion',binding_version) ORDER BY ordinal)
 FROM cog_evidence_link WHERE is_unit=? AND target_id=d.id) FROM `
	const episode = links + "cog_episode d WHERE d.id=?"
	const unit = ",d.kind,d.supersedes_id,d.valid_from,d.valid_until" + links + "cog_unit d WHERE d.id=?"
	const fullEpisode = fields + "d.body" + episode
	const fullUnit = fields + "d.body" + unit
	dest := []any{&v.ID, &v.Scope, &v.OwnerPersonID, &v.ThreadID, &v.Channel, &v.Version, &v.Status, &v.governed, &summary, &v.Body}
	if key.IsUnit {
		dest = append(dest, &v.Kind, &v.SupersedesID, &v.ValidFrom, &until)
	}
	query := fullEpisode
	args := []any{key.IsUnit, key.ID}
	switch {
	case audience != nil:
		query = fullEpisode + visibleShadow
		args = append(args, audienceArgs(*audience)...)
		if key.IsUnit {
			query = fullUnit + visibleShadow + currentUnit
		}
	case metadata && key.IsUnit:
		query = fields + "''" + unit
	case metadata:
		query = fields + "''" + episode
	case key.IsUnit:
		query = fullUnit
	}
	if err := tx.Raw(query, args...).Row().Scan(append(dest, &refs)...); err != nil {
		return shadowView{}, err
	}
	v.ValidFrom = v.ValidFrom.UTC()
	v.ValidUntil = until.Time.UTC()
	if summary != nil {
		if err := json.Unmarshal(summary, &v.shadowSummary); err != nil {
			return shadowView{}, err
		}
	}
	if refs != nil {
		if err := json.Unmarshal(refs, &v.EvidenceIDs); err != nil {
			return shadowView{}, err
		}
	}
	v.SourceTypes = v.Sources
	v.IndependentSourceCount = len(v.People)
	return v, nil
}

func (s *ShadowStore) Episode(ctx context.Context, id string, u p.Audience) (c.ParentEpisode, error) {
	v, err := loadView(s.db.WithContext(ctx), c.Target{ID: id}, &u, false)
	return c.ParentEpisode{Projection: v.Projection, Participants: v.People}, err
}
func (s *ShadowStore) Unit(ctx context.Context, id string, u p.Audience) (c.CognitionUnit, error) {
	var v shadowView
	err := s.withSystemTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}, func(tx *gorm.DB) error {
		var err error
		v, err = loadView(tx, c.Target{ID: id, IsUnit: true}, &u, false)
		return err
	})
	return v.CognitionUnit, err
}
func (s *ShadowStore) ProjectionState(ctx context.Context, key c.Target) (c.Projection, error) {
	var v shadowView
	err := s.withSystemTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted, ReadOnly: true}, func(tx *gorm.DB) error {
		var err error
		v, err = loadView(tx, key, nil, true)
		return err
	})
	return v.Projection, err
}

func (s *ShadowStore) UpsertEpisode(ctx context.Context, ep c.ParentEpisode) error {
	return s.upsert(ctx, c.CognitionUnit{Projection: ep.Projection})
}
func (s *ShadowStore) UpsertUnit(ctx context.Context, u c.CognitionUnit) error {
	if !u.Valid() {
		return errors.New("认知类型或有效期无效")
	}
	return s.upsert(ctx, u)
}
func (s *ShadowStore) upsert(ctx context.Context, u c.CognitionUnit) error {
	return s.write(ctx, func(tx *gorm.DB) error { return upsertShadow(tx, u) })
}
func upsertShadow(tx *gorm.DB, u c.CognitionUnit) error {
	if u.ID == "" || u.Body == "" || u.Status != c.Active || !u.Access.Valid() {
		return errors.New("派生条目无效")
	}
	key := c.Target{ID: u.ID, IsUnit: u.Kind != ""}
	old, err := loadView(tx, key, nil, false)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if u.Version != old.Version {
		return fmt.Errorf("条目版本冲突: %w", c.ErrConflict)
	}
	if err == nil {
		if old.Status != c.Active || old.Access != u.Access || old.Kind != u.Kind || old.SupersedesID != u.SupersedesID || old.governed && old.Body != u.Body {
			return fmt.Errorf("非法覆盖派生条目: %w", c.ErrConflict)
		}
		for _, ref := range old.EvidenceIDs {
			if !slices.Contains(u.EvidenceIDs, ref) {
				return fmt.Errorf("禁止移除证据: %w", c.ErrConflict)
			}
		}
	} else if u.SupersedesID != "" {
		if err := shadowCAS(tx.Exec(`UPDATE cog_unit SET version=version+1,status='superseded',body='',embedding=NULL
 WHERE id=? AND version=? AND governed=false AND status='active' AND scope=? AND owner_person_id=? AND thread_id=? AND channel=?`, u.SupersedesID, u.SupersedesVersion, u.Scope, u.OwnerPersonID, u.ThreadID, u.Channel)); err != nil {
			return err
		}
	}
	events, err := shadowEvidence(tx, u.Projection)
	if err != nil {
		return err
	}
	if len(u.Kind.SupportingEvents(events)) == 0 {
		return errors.New("缺少核验支撑")
	}
	return publishView(tx, u, events)
}

func shadowEvidence(tx *gorm.DB, v c.Projection) ([]c.ExperienceEvent, error) {
	if len(v.EvidenceIDs) == 0 {
		return nil, errors.New("缺少证据")
	}
	seen := make(map[string]bool)
	var events []c.ExperienceEvent
	for _, ref := range v.EvidenceIDs {
		if seen[ref.ID] {
			return nil, errors.New("重复证据")
		}
		seen[ref.ID] = true
		const query = experienceByID + ` AND status='active' AND binding_version=? AND scope=? AND owner_person_id=? AND thread_id=? AND channel=?
 AND NOT EXISTS(SELECT 1 FROM cog_redaction_tombstone t WHERE t.source_event_id=d.source_event_id)`
		e, err := scanExperience(tx.Raw(query, ref.ID, ref.BindingVersion, v.Scope, v.OwnerPersonID, v.ThreadID, v.Channel).Row())
		if err != nil {
			return nil, err
		}
		if !e.Supports(ref, v.Access) {
			return nil, errors.New("证据失效")
		}
		events = append(events, e)
	}
	return events, nil
}

func publishView(tx *gorm.DB, u c.CognitionUnit, events []c.ExperienceEvent) error {
	var summary shadowSummary
	summary.People, summary.Sources = c.Summarize(events)
	data, err := json.Marshal(summary)
	if err != nil {
		return err
	}
	unit := u.Kind != ""
	var until any
	if !u.ValidUntil.IsZero() {
		until = u.ValidUntil
	}
	var r *gorm.DB
	switch {
	case unit && u.Version == 0:
		r = tx.Exec(`INSERT INTO cog_unit(id,scope,owner_person_id,thread_id,channel,version,status,body,summary,kind,supersedes_id,valid_from,valid_until)
 VALUES (?,?,?,?,?,1,'active',?,?,?,?,?,?)`, u.ID, u.Scope, u.OwnerPersonID, u.ThreadID, u.Channel, u.Body, string(data), u.Kind, u.SupersedesID, u.ValidFrom, until)
	case unit:
		r = tx.Exec(`UPDATE cog_unit SET version=version+1,status='active',body=?,summary=?,valid_from=?,valid_until=?,embedding=NULL
 WHERE id=? AND version=?`, u.Body, string(data), u.ValidFrom, until, u.ID, u.Version)
	case u.Version == 0:
		r = tx.Exec(`INSERT INTO cog_episode(id,scope,owner_person_id,thread_id,channel,version,status,body,summary)
 VALUES (?,?,?,?,?,1,'active',?,?)`, u.ID, u.Scope, u.OwnerPersonID, u.ThreadID, u.Channel, u.Body, string(data))
	default:
		r = tx.Exec("UPDATE cog_episode SET version=version+1,status='active',body=?,summary=? WHERE id=? AND version=?", u.Body, string(data), u.ID, u.Version)
	}
	if err := shadowCAS(r); err != nil {
		return err
	}
	if err := tx.Exec("DELETE FROM cog_evidence_link WHERE is_unit=? AND target_id=?", unit, u.ID).Error; err != nil {
		return err
	}
	for i, ref := range u.EvidenceIDs {
		if err := tx.Exec("INSERT INTO cog_evidence_link(is_unit,target_id,ordinal,experience_id,binding_version) VALUES (?,?,?,?,?)", unit, u.ID, i, ref.ID, ref.BindingVersion).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *ShadowStore) Rebuild(ctx context.Context, key c.Target, version uint64) error {
	var disputed error
	err := s.write(ctx, func(tx *gorm.DB) error {
		v, err := loadView(tx, key, nil, true)
		if err != nil {
			return err
		}
		if v.Status != c.NeedsRebuild || v.Version != version {
			return errors.New("不可重建或版本冲突")
		}
		events, err := shadowEvidence(tx, v.Projection)
		if err != nil {
			return err
		}
		support := v.Kind.SupportingEvents(events)
		if len(support) == 0 {
			// 必须先提交争议状态，再对调用者返回业务错误。
			disputed = errors.New("明确事实失去核验支撑，已标记为争议")
			return shadowCAS(tx.Exec("UPDATE cog_unit SET status='disputed',version=version+1 WHERE id=? AND version=?", key.ID, version))
		}
		v.Body = c.RebuildBody(support)
		return publishView(tx, v.CognitionUnit, events)
	})
	if err != nil {
		return err
	}
	return disputed
}
