package postgres

import (
	"context"
	"slices"
	"time"

	"RaiseMyFish/internal/core/self"
	"gorm.io/gorm"
)

// SelfStore 实现 self.Repository。
type SelfStore struct{ db *gorm.DB }

// ActiveAliases 返回线程全部称呼绑定；调用方用 self.Current/ActiveFor 过滤。
func (s *SelfStore) ActiveAliases(ctx context.Context, threadID string, at time.Time) ([]self.AliasBinding, error) {
	var rows []struct {
		ID            string
		ThreadID      string
		OwnerID       string
		Alias         string
		Scope         string
		Source        string
		SourceEventID string
		Status        string
		EffectiveAt   time.Time
		ExpiresAt     *time.Time
		RevokedAt     *time.Time
		SupersededBy  string
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,thread_id,owner_id,alias,scope,source,source_event_id,
		status,effective_at,expires_at,revoked_at,superseded_by
		FROM alias_binding WHERE thread_id=? OR thread_id='' ORDER BY effective_at ASC`, threadID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]self.AliasBinding, 0, len(rows))
	for _, row := range rows {
		out = append(out, self.AliasBinding{
			ID: row.ID, ThreadID: row.ThreadID, OwnerID: row.OwnerID, Alias: row.Alias,
			Scope: row.Scope, Source: row.Source, SourceEventID: row.SourceEventID,
			Status: self.AliasStatus(row.Status), EffectiveAt: row.EffectiveAt,
			ExpiresAt: row.ExpiresAt, RevokedAt: row.RevokedAt, SupersededBy: row.SupersededBy,
		})
	}
	return out, nil
}

// SaveAliases 按线程替换称呼绑定。
func (s *SelfStore) SaveAliases(ctx context.Context, aliases []self.AliasBinding) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		grouped := map[string][]self.AliasBinding{}
		for _, a := range aliases {
			grouped[a.ThreadID] = append(grouped[a.ThreadID], a)
		}
		for threadID, values := range grouped {
			if err := replaceAliases(tx, threadID, values); err != nil {
				return err
			}
		}
		return nil
	})
}

// ActiveBoundaries 返回有效边界。
func (s *SelfStore) ActiveBoundaries(ctx context.Context, threadID string) ([]self.Boundary, error) {
	var rows []struct {
		ID            string
		ThreadID      string
		OwnerID       string
		Kind          string
		Text          string
		SourceEventID string
		Status        string
		EffectiveAt   time.Time
		RevokedAt     *time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,thread_id,owner_id,kind,text,source_event_id,status,effective_at,revoked_at
		FROM boundary WHERE thread_id=? AND status='active' ORDER BY effective_at ASC`, threadID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]self.Boundary, 0, len(rows))
	for _, row := range rows {
		out = append(out, self.Boundary{
			ID: row.ID, ThreadID: row.ThreadID, OwnerID: row.OwnerID, Kind: row.Kind,
			Text: row.Text, SourceEventID: row.SourceEventID, Status: self.BoundaryStatus(row.Status),
			EffectiveAt: row.EffectiveAt, RevokedAt: row.RevokedAt,
		})
	}
	return out, nil
}

// SaveBoundaries 按线程替换边界。
func (s *SelfStore) SaveBoundaries(ctx context.Context, boundaries []self.Boundary) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		grouped := map[string][]self.Boundary{}
		for _, b := range boundaries {
			grouped[b.ThreadID] = append(grouped[b.ThreadID], b)
		}
		for threadID, values := range grouped {
			if err := replaceBoundaries(tx, threadID, values); err != nil {
				return err
			}
		}
		return nil
	})
}

// OpenCommitments 返回未结清承诺。
func (s *SelfStore) OpenCommitments(ctx context.Context, threadID string) ([]self.Commitment, error) {
	var rows []struct {
		ID                string
		ThreadID          string
		OwnerID           string
		RecipientID       string
		Text              string
		DueAt             *time.Time
		Status            string
		SourceEventID     string
		FulfilledByAction string
		CreatedAt         time.Time
		UpdatedAt         time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,thread_id,owner_id,recipient_id,text,due_at,status,
		source_event_id,fulfilled_by_action,created_at,updated_at
		FROM commitment WHERE thread_id=? AND status='open' ORDER BY due_at NULLS LAST, created_at ASC`, threadID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]self.Commitment, 0, len(rows))
	for _, row := range rows {
		out = append(out, self.Commitment{
			ID: row.ID, ThreadID: row.ThreadID, OwnerID: row.OwnerID, RecipientID: row.RecipientID,
			Text: row.Text, DueAt: row.DueAt, Status: self.CommitmentStatus(row.Status),
			SourceEventID: row.SourceEventID, FulfilledByAction: row.FulfilledByAction,
			CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		})
	}
	return out, nil
}

// SaveCommitments 按线程替换承诺。
func (s *SelfStore) SaveCommitments(ctx context.Context, commitments []self.Commitment) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		grouped := map[string][]self.Commitment{}
		for _, c := range commitments {
			grouped[c.ThreadID] = append(grouped[c.ThreadID], c)
		}
		for threadID, values := range grouped {
			if err := replaceCommitments(tx, threadID, values); err != nil {
				return err
			}
		}
		return nil
	})
}

// GetRelationship 返回关系卡。
func (s *SelfStore) GetRelationship(ctx context.Context, threadID, actorID string) (self.Relationship, error) {
	var row struct {
		ThreadID         string
		ActorID          string
		DisplayName      string
		Familiarity      float64
		Trust            float64
		Affinity         float64
		Tension          float64
		InteractionCount int64
		LastInteraction  *time.Time
		Summary          string
		UpdatedAt        time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT thread_id,actor_id,display_name,familiarity,trust,affinity,tension,
		interaction_count,last_interaction,summary,updated_at FROM relationship
		WHERE actor_id=? AND (thread_id=? OR thread_id='')
		ORDER BY CASE WHEN thread_id=? THEN 0 ELSE 1 END LIMIT 1`,
		actorID, threadID, threadID).Scan(&row).Error; err != nil {
		return self.Relationship{}, err
	}
	if row.ActorID == "" {
		return self.Relationship{}, self.ErrNotFound
	}
	out := self.Relationship{
		ThreadID: row.ThreadID, ActorID: row.ActorID, DisplayName: row.DisplayName,
		Familiarity: row.Familiarity, Trust: row.Trust, Affinity: row.Affinity, Tension: row.Tension,
		InteractionCount: row.InteractionCount, Summary: row.Summary, UpdatedAt: row.UpdatedAt,
	}
	if row.LastInteraction != nil {
		out.LastInteraction = *row.LastInteraction
	}
	return out, nil
}

// SaveRelationship 保存关系卡。
func (s *SelfStore) SaveRelationship(ctx context.Context, r self.Relationship) error {
	r = self.NormalizeRelationship(r)
	return s.db.WithContext(ctx).Exec(`INSERT INTO relationship(
		thread_id,actor_id,display_name,familiarity,trust,affinity,tension,interaction_count,last_interaction,summary,updated_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT (thread_id,actor_id) DO UPDATE SET
		display_name=EXCLUDED.display_name,familiarity=EXCLUDED.familiarity,trust=EXCLUDED.trust,
		affinity=EXCLUDED.affinity,tension=EXCLUDED.tension,interaction_count=EXCLUDED.interaction_count,
		last_interaction=EXCLUDED.last_interaction,summary=EXCLUDED.summary,updated_at=EXCLUDED.updated_at`,
		r.ThreadID, r.ActorID, r.DisplayName, r.Familiarity, r.Trust, r.Affinity, r.Tension,
		r.InteractionCount, nullableTime(r.LastInteraction), r.Summary, r.UpdatedAt).Error
}

func nullableTime(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t
}

// UpdateRelationshipSummary 更新精确的关系行，保留互动字段。
func (s *SelfStore) UpdateRelationshipSummary(ctx context.Context, threadID, actorID, displayName, summary string, at time.Time) error {
	r := self.NormalizeRelationship(self.Relationship{ActorID: actorID, DisplayName: displayName, Summary: summary})
	return s.db.WithContext(ctx).Exec(`INSERT INTO relationship(thread_id,actor_id,display_name,summary,updated_at)
		VALUES (?,?,?,?,?) ON CONFLICT (thread_id,actor_id) DO UPDATE SET
		summary=EXCLUDED.summary, updated_at=GREATEST(relationship.updated_at,EXCLUDED.updated_at)`,
		threadID, r.ActorID, r.DisplayName, r.Summary, at).Error
}

// OpenPresence 插入在线区间。
func (s *SelfStore) OpenPresence(ctx context.Context, p self.PresenceInterval) (self.PresenceInterval, error) {
	var id int64
	err := s.db.WithContext(ctx).Raw(`INSERT INTO presence_interval(
		online,started_at,last_seen_at,ended_at,reason_code,reason_text,public_text,source,confidence,actor,created_at
	) VALUES (?,?,?,?,?,?,?,?,?,?,?) RETURNING id`,
		p.Online, p.StartedAt, p.LastSeenAt, p.EndedAt, p.ReasonCode, p.ReasonText, p.PublicText,
		p.Source, p.Confidence, p.Actor, p.CreatedAt).Scan(&id).Error
	if err != nil {
		return self.PresenceInterval{}, err
	}
	p.ID = id
	return p, nil
}

// TouchPresence 刷新 last_seen_at。
func (s *SelfStore) TouchPresence(ctx context.Context, id int64, at time.Time) error {
	return s.db.WithContext(ctx).Exec("UPDATE presence_interval SET last_seen_at=? WHERE id=?", at, id).Error
}

// ClosePresence 关闭区间。
func (s *SelfStore) ClosePresence(ctx context.Context, id int64, at time.Time, code, text, source string) error {
	return s.db.WithContext(ctx).Exec(`UPDATE presence_interval SET ended_at=?,last_seen_at=?,reason_code=?,reason_text=?,source=? WHERE id=?`,
		at, at, code, text, source, id).Error
}

// CurrentPresence 返回未结束区间（供控制面与在场维护使用）。
func (s *SelfStore) CurrentPresence(ctx context.Context) (self.PresenceInterval, error) {
	return s.CurrentPresenceFor(ctx, true)
}

// CurrentPresenceFor 按授权边界在 SQL 查询层投影未结束区间；未授权时直接在 SQL 层屏蔽 reason_text。
func (s *SelfStore) CurrentPresenceFor(ctx context.Context, includeInternalReason bool) (self.PresenceInterval, error) {
	var row presenceRow
	if err := s.db.WithContext(ctx).Raw(`SELECT id,online,started_at,last_seen_at,ended_at,reason_code,
		CASE WHEN ? THEN reason_text ELSE '' END AS reason_text,public_text,source,confidence,actor,created_at
		FROM presence_interval WHERE ended_at IS NULL ORDER BY started_at DESC LIMIT 1`, includeInternalReason).Scan(&row).Error; err != nil {
		return self.PresenceInterval{}, err
	}
	if row.ID == 0 {
		return self.PresenceInterval{}, self.ErrNotFound
	}
	return row.toDomain(), nil
}

// LastPresence 返回最后一条区间。
func (s *SelfStore) LastPresence(ctx context.Context) (self.PresenceInterval, error) {
	var row presenceRow
	if err := s.db.WithContext(ctx).Raw(`SELECT id,online,started_at,last_seen_at,ended_at,reason_code,
		reason_text,public_text,source,confidence,actor,created_at
		FROM presence_interval ORDER BY started_at DESC LIMIT 1`).Scan(&row).Error; err != nil {
		return self.PresenceInterval{}, err
	}
	if row.ID == 0 {
		return self.PresenceInterval{}, self.ErrNotFound
	}
	return row.toDomain(), nil
}

// RecordGap 插入离线区间。
func (s *SelfStore) RecordGap(ctx context.Context, p self.PresenceInterval) (self.PresenceInterval, error) {
	return s.OpenPresence(ctx, p)
}

// InjectPresenceReason 写入主人原因。
func (s *SelfStore) InjectPresenceReason(ctx context.Context, id int64, internal, public, actor, at string) error {
	return s.db.WithContext(ctx).Exec(`UPDATE presence_interval SET reason_code='owner_injected',
		reason_text=?,public_text=?,actor=?,confidence=1,public_updated_at=now() WHERE id=?`,
		internal, public, actor, id).Error
}

// ListPresence 返回区间（供控制面与在场维护使用）。
func (s *SelfStore) ListPresence(ctx context.Context, from, to time.Time, limit int) ([]self.PresenceInterval, error) {
	return s.ListPresenceFor(ctx, from, to, limit, true)
}

// ListPresenceFor 按授权边界在 SQL 查询层投影区间；未授权时直接在 SQL 层屏蔽 reason_text。
func (s *SelfStore) ListPresenceFor(ctx context.Context, from, to time.Time, limit int, includeInternalReason bool) ([]self.PresenceInterval, error) {
	if limit <= 0 {
		limit = 200
	}
	var rows []presenceRow
	sql := `SELECT id,online,started_at,last_seen_at,ended_at,reason_code,
		CASE WHEN ? THEN reason_text ELSE '' END AS reason_text,public_text,
		source,confidence,actor,created_at FROM presence_interval WHERE started_at >= ?`
	args := []any{includeInternalReason, from}
	if !to.IsZero() {
		sql += " AND started_at <= ?"
		args = append(args, to)
	}
	sql += " ORDER BY started_at DESC, id DESC LIMIT ?"
	args = append(args, limit)
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	slices.Reverse(rows)
	out := make([]self.PresenceInterval, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

type presenceRow struct {
	ID         int64
	Online     bool
	StartedAt  time.Time
	LastSeenAt time.Time
	EndedAt    *time.Time
	ReasonCode string
	ReasonText string
	PublicText string
	Source     string
	Confidence float64
	Actor      string
	CreatedAt  time.Time
}

func (r presenceRow) toDomain() self.PresenceInterval {
	return self.PresenceInterval{
		ID: r.ID, Online: r.Online, StartedAt: r.StartedAt, LastSeenAt: r.LastSeenAt,
		EndedAt: r.EndedAt, ReasonCode: r.ReasonCode, ReasonText: r.ReasonText,
		PublicText: r.PublicText, Source: r.Source, Confidence: r.Confidence,
		Actor: r.Actor, CreatedAt: r.CreatedAt,
	}
}

// LoadState 读取自我状态。
func (s *SelfStore) LoadState(ctx context.Context) (self.State, error) {
	var st self.State
	if err := s.db.WithContext(ctx).Raw(`SELECT id,energy,mood,arousal,social_battery,engagement,stress,boredom,version,updated_at
		FROM self_state WHERE id='self'`).Scan(&st).Error; err != nil {
		return self.State{}, err
	}
	if st.ID == "" {
		return self.State{}, self.ErrNotFound
	}
	return st, nil
}

// SaveState 以乐观版本保存自我状态。
func (s *SelfStore) SaveState(ctx context.Context, st self.State, expectedVersion int64) error {
	st = self.NormalizeState(st)
	result := s.db.WithContext(ctx).Exec(`UPDATE self_state SET energy=?,mood=?,arousal=?,social_battery=?,
		engagement=?,stress=?,boredom=?,version=?,updated_at=? WHERE id='self' AND version=?`,
		st.Energy, st.Mood, st.Arousal, st.SocialBattery, st.Engagement, st.Stress, st.Boredom,
		st.Version, st.UpdatedAt, expectedVersion)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return self.ErrNotFound
	}
	return nil
}

// SaveGrowth 保存成长日志。
func (s *SelfStore) SaveGrowth(ctx context.Context, g self.GrowthLog) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO self_growth_log(
		id,kind,candidate,evidence,gate,status,approved_by,decision_reason,created_at,decided_at
	) VALUES (?,?,?,?,?,?,?,?,?,?)`, g.ID, g.Kind, g.Candidate, stringArray(g.Evidence),
		g.Gate, g.Status, g.ApprovedBy, g.DecisionReason, g.CreatedAt, g.DecidedAt).Error
}

// ListGrowth 返回成长日志。
func (s *SelfStore) ListGrowth(ctx context.Context, limit int) ([]self.GrowthLog, error) {
	if limit <= 0 {
		limit = 100
	}
	var rows []struct {
		ID             string
		Kind           string
		Candidate      string
		Evidence       stringArray
		Gate           string
		Status         string
		ApprovedBy     string
		DecisionReason string
		CreatedAt      time.Time
		DecidedAt      *time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,kind,candidate,evidence,gate,status,approved_by,
		decision_reason,created_at,decided_at
		FROM self_growth_log ORDER BY created_at DESC LIMIT ?`, limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]self.GrowthLog, 0, len(rows))
	for _, row := range rows {
		out = append(out, self.GrowthLog{
			ID: row.ID, Kind: row.Kind, Candidate: row.Candidate, Evidence: []string(row.Evidence),
			Gate: row.Gate, Status: row.Status, ApprovedBy: row.ApprovedBy,
			DecisionReason: row.DecisionReason,
			CreatedAt:      row.CreatedAt, DecidedAt: row.DecidedAt,
		})
	}
	return out, nil
}

// GetGrowth 返回一条成长日志。
func (s *SelfStore) GetGrowth(ctx context.Context, id string) (self.GrowthLog, error) {
	var row struct {
		ID             string
		Kind           string
		Candidate      string
		Evidence       stringArray
		Gate           string
		Status         string
		ApprovedBy     string
		DecisionReason string
		CreatedAt      time.Time
		DecidedAt      *time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,kind,candidate,evidence,gate,status,approved_by,
		decision_reason,created_at,decided_at FROM self_growth_log WHERE id=?`, id).Scan(&row).Error; err != nil {
		return self.GrowthLog{}, err
	}
	if row.ID == "" {
		return self.GrowthLog{}, self.ErrNotFound
	}
	return self.GrowthLog{
		ID: row.ID, Kind: row.Kind, Candidate: row.Candidate, Evidence: []string(row.Evidence),
		Gate: row.Gate, Status: row.Status, ApprovedBy: row.ApprovedBy,
		DecisionReason: row.DecisionReason, CreatedAt: row.CreatedAt, DecidedAt: row.DecidedAt,
	}, nil
}

// UpdateGrowthDecision 只允许 pending → approved/rejected。
func (s *SelfStore) UpdateGrowthDecision(ctx context.Context, id, status, actor, reason string, at time.Time) error {
	result := s.db.WithContext(ctx).Exec(`UPDATE self_growth_log
		SET status=?,approved_by=?,decision_reason=?,decided_at=?
		WHERE id=? AND status='pending'`, status, actor, reason, at, id)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return self.ErrGrowthNotPending
	}
	return nil
}

var _ self.Repository = (*SelfStore)(nil)
