package postgres

import (
	"context"
	"sort"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/memory"
	"RaiseMyFish/internal/core/policy"
	"gorm.io/gorm"
)

// MemoryStore 实现 memory.Repository；scope 过滤在 SQL 层完成。
type MemoryStore struct{ db *gorm.DB }

// Upsert 写入/更新记忆。
func (s *MemoryStore) Upsert(ctx context.Context, item memory.Item) (memory.Item, error) {
	return s.upsertAt(ctx, item, time.Now().UTC())
}

func (s *MemoryStore) upsertAt(ctx context.Context, item memory.Item, at time.Time) (memory.Item, error) {
	item, err := item.Normalize(at)
	if err != nil {
		return memory.Item{}, err
	}
	vec, err := vectorString(item.Embedding)
	if err != nil {
		return memory.Item{}, err
	}
	var embedding any
	if vec != "" {
		embedding = vec
	}
	err = s.db.WithContext(ctx).Exec(`INSERT INTO memory_item(
		id,kind,scope,owner_id,thread_id,content,content_hash,embedding,embedding_model,authority,
		importance,confidence,strength,valid_from,valid_to,status,source_event_ids,access_count,
		last_accessed_at,created_at,updated_at
	) VALUES (?,?,?,?,?,?,?,?::vector,?,?,?,?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT (id) DO UPDATE SET
		kind=EXCLUDED.kind,scope=EXCLUDED.scope,owner_id=EXCLUDED.owner_id,thread_id=EXCLUDED.thread_id,
		content=EXCLUDED.content,
		embedding=CASE WHEN memory_item.content_hash=EXCLUDED.content_hash THEN memory_item.embedding ELSE NULL END,
		embedding_model=CASE WHEN memory_item.content_hash=EXCLUDED.content_hash THEN memory_item.embedding_model ELSE '' END,
		content_hash=EXCLUDED.content_hash,
		authority=EXCLUDED.authority,importance=EXCLUDED.importance,
		confidence=EXCLUDED.confidence,strength=EXCLUDED.strength,valid_from=EXCLUDED.valid_from,
		valid_to=EXCLUDED.valid_to,status=EXCLUDED.status,source_event_ids=EXCLUDED.source_event_ids,
		updated_at=EXCLUDED.updated_at`,
		item.ID, string(item.Kind), string(item.Scope), item.OwnerID, item.ThreadID, item.Content,
		item.ContentHash, embedding, item.EmbeddingModel, string(item.Authority), item.Importance,
		item.Confidence, item.Strength, item.ValidFrom, item.ValidTo, string(item.Status),
		stringArray(item.SourceEventIDs), item.AccessCount, item.LastAccessedAt, item.CreatedAt, item.UpdatedAt).Error
	if err != nil {
		return memory.Item{}, err
	}
	return item, nil
}

// Get 返回记忆。
func (s *MemoryStore) Get(ctx context.Context, id string) (memory.Item, error) {
	var row memoryRow
	if err := s.db.WithContext(ctx).Raw(memorySelectSQL+" WHERE id=?", id).Scan(&row).Error; err != nil {
		return memory.Item{}, err
	}
	if row.ID == "" {
		return memory.Item{}, memory.ErrNotFound
	}
	return row.toDomain(), nil
}

const memorySelectSQL = `SELECT id,kind,scope,owner_id,thread_id,content,content_hash,embedding_model,
	authority,importance,confidence,strength,valid_from,valid_to,status,source_event_ids,
	access_count,last_accessed_at,created_at,updated_at FROM memory_item`

type memoryRow struct {
	ID             string
	Kind           string
	Scope          string
	OwnerID        string
	ThreadID       string
	Content        string
	ContentHash    string
	EmbeddingModel string
	Authority      string
	Importance     float64
	Confidence     float64
	Strength       float64
	ValidFrom      time.Time
	ValidTo        *time.Time
	Status         string
	SourceEventIDs stringArray
	AccessCount    int64
	LastAccessedAt *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

func (r memoryRow) toDomain() memory.Item {
	return memory.Item{
		ID: r.ID, Kind: memory.Kind(r.Kind), Scope: event.Scope(r.Scope), OwnerID: r.OwnerID,
		ThreadID: r.ThreadID, Content: r.Content, ContentHash: r.ContentHash,
		EmbeddingModel: r.EmbeddingModel, Authority: memory.Authority(r.Authority),
		Importance: r.Importance, Confidence: r.Confidence, Strength: r.Strength,
		ValidFrom: r.ValidFrom, ValidTo: r.ValidTo, Status: memory.Status(r.Status),
		SourceEventIDs: []string(r.SourceEventIDs), AccessCount: r.AccessCount,
		LastAccessedAt: r.LastAccessedAt, CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

// Search 执行结构化过滤 + 全文/trigram + 可选向量召回；MMR 由上层完成。
func (s *MemoryStore) Search(ctx context.Context, q memory.Query) ([]memory.Scored, error) {
	if err := memory.ValidateQuery(q); err != nil {
		return nil, err
	}
	if q.Limit <= 0 {
		q.Limit = 10
	}
	if strings.TrimSpace(q.Text) == "" && len(q.Embedding) == 0 {
		return []memory.Scored{}, nil
	}
	vec, err := vectorString(q.Embedding)
	if err != nil {
		return nil, err
	}
	now := q.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	scopes := policy.AllowedScopes(q.Audience)
	scopeValues := make([]string, 0, len(scopes))
	for _, scope := range scopes {
		scopeValues = append(scopeValues, string(scope))
	}
	where := []string{
		"status='active'",
		"(valid_to IS NULL OR valid_to > ?)",
		"scope = ANY(?::text[])",
	}
	args := []any{now, stringArray(scopeValues)}
	if !q.Audience.Private {
		where = append(where, "scope <> 'user_private'")
	} else {
		where = append(where, "(scope <> 'user_private' OR owner_id = ?)")
		args = append(args, q.Audience.ActorID)
	}
	if q.Audience.VerifiedDM() {
		// 旧表仅有平台账号，不能把 QQ 号与同值的 B 站 UID 当作同一人。
		where = append(where, "(scope <> 'room' OR (thread_id <> '' AND owner_id = ? AND (thread_id LIKE 'qq:%') = ?))")
		args = append(args, q.Audience.ActorID, q.Audience.Channel == event.ChannelQQ)
	} else {
		where = append(where, "(scope <> 'room' OR (thread_id <> '' AND thread_id = ?))")
		args = append(args, q.Audience.ThreadID)
	}
	// 私聊当前线程不应盖过已复核的本人房间范围，显式指定其他线程仍缩窄结果。
	if q.ThreadID != "" && (!q.Audience.VerifiedDM() || q.ThreadID != q.Audience.ThreadID) {
		where = append(where, "(scope = 'public' OR thread_id = '' OR thread_id = ?)")
		args = append(args, q.ThreadID)
	}
	if q.Audience.ThreadID != "" {
		where = append(where, "(scope IN ('public','room') OR thread_id = '' OR thread_id = ?)")
		args = append(args, q.Audience.ThreadID)
	}
	if owner := q.PreferenceOwner(); owner != "" {
		where = append(where, "(kind <> 'preference' OR owner_id = ?)")
		args = append(args, owner)
	}
	if len(q.Kinds) > 0 {
		where = append(where, "kind = ANY(?::text[])")
		args = append(args, stringArray(kindsAsStrings(q.Kinds)))
	}
	text := strings.TrimSpace(q.Text)
	vectorExpr := "0::double precision AS vector_score"
	textExpr := "0::double precision AS text_score"
	queryArgs := []any{}
	if vec != "" {
		// 库中零向量和序列化后为零的查询都没有余弦方向。
		vectorExpr = `CASE WHEN embedding IS NOT NULL AND vector_norm(embedding)>0 AND vector_norm(?::vector)>0
 THEN COALESCE(NULLIF(GREATEST(0,1-(embedding <=> ?::vector)), 'NaN'::float8),0)
 ELSE 0 END AS vector_score`
		queryArgs = append(queryArgs, vec, vec)
	}
	if text != "" {
		// strpos 按字面匹配关键词，避免用户输入的 % 和 _ 扩大匹配范围。
		textExpr = `CASE WHEN EXISTS (SELECT 1 FROM unnest(?::text[]) AS k(word)
 WHERE strpos(lower(content), lower(k.word))>0)
 THEN 1.0 ELSE similarity(content, ?) END AS text_score`
		queryArgs = append(queryArgs, stringArray(strings.Fields(text)), text)
	}
	selectSQL := `SELECT id,kind,scope,owner_id,thread_id,content,content_hash,embedding_model,
		authority,importance,confidence,strength,valid_from,valid_to,status,source_event_ids,
		access_count,last_accessed_at,created_at,updated_at,` + vectorExpr + `,` + textExpr + `
		FROM memory_item WHERE ` + strings.Join(where, " AND ")
	queryArgs = append(queryArgs, args...)
	queryArgs = append(queryArgs, maxInt(q.Limit*4, 40))
	// 与 HybridScore 的向量和文本权重保持 4:1，在截断之前融合两路 [0,1] 分数。
	selectSQL = "SELECT * FROM (" + selectSQL + ") AS candidates ORDER BY (0.8*vector_score + 0.2*text_score) DESC, importance DESC, id LIMIT ?"
	var rows []memoryScoredRow
	if err := vectorRead(s.db.WithContext(ctx), vec != "", func(tx *gorm.DB) error { return tx.Raw(selectSQL, queryArgs...).Scan(&rows).Error }); err != nil {
		return nil, err
	}
	out := make([]memory.Scored, 0, len(rows))
	relationship := 0.0
	if q.Audience.ActorID != "" && q.ThreadID != "" {
		var rel struct {
			Familiarity float64
			Trust       float64
			Affinity    float64
		}
		if err := s.db.WithContext(ctx).Raw(`SELECT familiarity,trust,affinity FROM relationship
			WHERE thread_id=? AND actor_id=?`, q.ThreadID, q.Audience.ActorID).Scan(&rel).Error; err == nil {
			relationship = clampMemoryScore((rel.Familiarity + rel.Trust + rel.Affinity) / 3)
		}
	}
	for _, row := range rows {
		item := memory.Item{
			ID: row.ID, Kind: memory.Kind(row.Kind), Scope: event.Scope(row.Scope), OwnerID: row.OwnerID,
			ThreadID: row.ThreadID, Content: row.Content, ContentHash: row.ContentHash,
			EmbeddingModel: row.EmbeddingModel, Authority: memory.Authority(row.Authority),
			Importance: row.Importance, Confidence: row.Confidence, Strength: row.Strength,
			ValidFrom: row.ValidFrom, ValidTo: row.ValidTo, Status: memory.Status(row.Status),
			SourceEventIDs: []string(row.SourceEventIDs), AccessCount: row.AccessCount,
			LastAccessedAt: row.LastAccessedAt, CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
		}
		scored := memory.Scored{
			Item: item, Vector: row.VectorScore, Text: row.TextScore,
			Freshness: memory.Freshness(item, now), Importance: item.Importance,
			Relationship: relationship, ScopeMatch: 1, Access: memory.AccessBoost(item.AccessCount),
		}
		scored.Score = memory.HybridScore(scored, now) + 0.1*row.TextScore
		out = append(out, scored)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score == out[j].Score {
			return out[i].Item.ID < out[j].Item.ID
		}
		return out[i].Score > out[j].Score
	})
	out = memory.MMR(out, q.Limit, 0.75)
	_ = s.Touch(ctx, idsOf(out), now)
	return out, nil
}

func kindsAsStrings(kinds []memory.Kind) []string {
	out := make([]string, 0, len(kinds))
	for _, kind := range kinds {
		out = append(out, string(kind))
	}
	return out
}

type memoryScoredRow struct {
	ID             string
	Kind           string
	Scope          string
	OwnerID        string
	ThreadID       string
	Content        string
	ContentHash    string
	EmbeddingModel string
	Authority      string
	Importance     float64
	Confidence     float64
	Strength       float64
	ValidFrom      time.Time
	ValidTo        *time.Time
	Status         string
	SourceEventIDs stringArray
	AccessCount    int64
	LastAccessedAt *time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
	VectorScore    float64
	TextScore      float64
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

func clampMemoryScore(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}

func idsOf(items []memory.Scored) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.Item.ID)
	}
	return out
}

// Archive 归档记忆；边界/承诺/核心只降强度不归档。
func (s *MemoryStore) Archive(ctx context.Context, id string, at time.Time) error {
	var kind string
	if err := s.db.WithContext(ctx).Raw("SELECT kind FROM memory_item WHERE id=?", id).Scan(&kind).Error; err != nil {
		return err
	}
	if kind == "" {
		return memory.ErrNotFound
	}
	if memory.NeverArchive(memory.Kind(kind)) {
		return s.db.WithContext(ctx).Exec("UPDATE memory_item SET strength=GREATEST(strength,0.1),updated_at=? WHERE id=?", at, id).Error
	}
	return s.db.WithContext(ctx).Exec("UPDATE memory_item SET status='archived',updated_at=? WHERE id=?", at, id).Error
}

// Touch 强化访问。
func (s *MemoryStore) Touch(ctx context.Context, ids []string, at time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	return s.db.WithContext(ctx).Exec(`UPDATE memory_item SET access_count=access_count+1,
		last_accessed_at=?,strength=LEAST(1,strength+0.05) WHERE id = ANY(?::text[])`,
		at, stringArray(ids)).Error
}

// SaveEvidence 保存证据。
func (s *MemoryStore) SaveEvidence(ctx context.Context, evidence []memory.Evidence) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, e := range evidence {
			if err := tx.Exec(`INSERT INTO memory_evidence(id,memory_id,event_id,quote,method,created_at)
				VALUES (?,?,?,?,?,?) ON CONFLICT (id) DO NOTHING`,
				e.ID, e.MemoryID, e.EventID, e.Quote, e.Method, e.CreatedAt).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// Evidence 返回证据。
func (s *MemoryStore) Evidence(ctx context.Context, memoryID string) ([]memory.Evidence, error) {
	var rows []struct {
		ID        string
		MemoryID  string
		EventID   string
		Quote     string
		Method    string
		CreatedAt time.Time
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,memory_id,event_id,quote,method,created_at
		FROM memory_evidence WHERE memory_id=? ORDER BY created_at ASC`, memoryID).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]memory.Evidence, 0, len(rows))
	for _, row := range rows {
		out = append(out, memory.Evidence{
			ID: row.ID, MemoryID: row.MemoryID, EventID: row.EventID,
			Quote: row.Quote, Method: row.Method, CreatedAt: row.CreatedAt,
		})
	}
	return out, nil
}

// SaveSummary 保存摘要。
func (s *MemoryStore) SaveSummary(ctx context.Context, summary memory.Summary) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO memory_summary(
		id,resolution,scope,owner_id,thread_id,text,source_ids,from_at,to_at,created_at
	) VALUES (?,?,?,?,?,?,?,?,?,?)
	ON CONFLICT (id) DO UPDATE SET resolution=EXCLUDED.resolution,scope=EXCLUDED.scope,
		owner_id=EXCLUDED.owner_id,thread_id=EXCLUDED.thread_id,text=EXCLUDED.text,
		source_ids=EXCLUDED.source_ids,from_at=EXCLUDED.from_at,to_at=EXCLUDED.to_at`,
		summary.ID, summary.Resolution, string(summary.Scope),
		summary.OwnerID, summary.ThreadID, summary.Text, stringArray(summary.SourceIDs),
		summary.From, summary.To, summary.CreatedAt).Error
}

// LatestSummaries 返回摘要。
func (s *MemoryStore) LatestSummaries(ctx context.Context, threadID, resolution string, limit int) ([]memory.Summary, error) {
	if limit <= 0 {
		limit = 10
	}
	where := []string{"1=1"}
	args := []any{}
	if threadID != "" {
		where = append(where, "thread_id=?")
		args = append(args, threadID)
	}
	if resolution != "" {
		where = append(where, "resolution=?")
		args = append(args, resolution)
	}
	args = append(args, limit)
	var rows []struct {
		ID         string
		Resolution string
		Scope      string
		OwnerID    string
		ThreadID   string
		Text       string
		SourceIDs  stringArray
		From       time.Time
		To         time.Time
		CreatedAt  time.Time
	}
	sql := `SELECT id,resolution,scope,owner_id,thread_id,text,source_ids,from_at,to_at,created_at
		FROM memory_summary WHERE ` + strings.Join(where, " AND ") + ` ORDER BY created_at DESC LIMIT ?`
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]memory.Summary, 0, len(rows))
	for _, row := range rows {
		out = append(out, memory.Summary{
			ID: row.ID, Resolution: row.Resolution, Scope: event.Scope(row.Scope),
			OwnerID: row.OwnerID, ThreadID: row.ThreadID, Text: row.Text,
			SourceIDs: []string(row.SourceIDs), From: row.From, To: row.To, CreatedAt: row.CreatedAt,
		})
	}
	return out, nil
}

// SaveLink 保存关系边。
func (s *MemoryStore) SaveLink(ctx context.Context, link memory.Link) error {
	return s.db.WithContext(ctx).Exec(`INSERT INTO memory_link(id,from_id,to_id,relation,weight)
		VALUES (?,?,?,?,?) ON CONFLICT (id) DO UPDATE SET weight=EXCLUDED.weight`,
		link.ID, link.FromID, link.ToID, link.Relation, link.Weight).Error
}

// Links 返回一跳关系。
func (s *MemoryStore) Links(ctx context.Context, fromID string, limit int) ([]memory.Link, error) {
	if limit <= 0 {
		limit = 20
	}
	var rows []struct {
		ID       string
		FromID   string
		ToID     string
		Relation string
		Weight   float64
	}
	if err := s.db.WithContext(ctx).Raw(`SELECT id,from_id,to_id,relation,weight
		FROM memory_link WHERE from_id=? ORDER BY weight DESC LIMIT ?`, fromID, limit).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]memory.Link, 0, len(rows))
	for _, row := range rows {
		out = append(out, memory.Link{ID: row.ID, FromID: row.FromID, ToID: row.ToID, Relation: row.Relation, Weight: row.Weight})
	}
	return out, nil
}

// Sweep 执行记忆衰弱/归档。
func (s *MemoryStore) Sweep(ctx context.Context, now time.Time, limit int) (int, error) {
	if limit <= 0 || limit > 5000 {
		limit = 500
	}
	var rows []memoryRow
	if err := s.db.WithContext(ctx).Raw(memorySelectSQL+` WHERE status='active' LIMIT ?`, limit).Scan(&rows).Error; err != nil {
		return 0, err
	}
	n := 0
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, row := range rows {
			item := row.toDomain()
			next := memory.ApplyForgetting(item, now)
			if next.Status == item.Status && next.Strength == item.Strength {
				continue
			}
			if err := tx.Exec("UPDATE memory_item SET strength=?,status=?,updated_at=? WHERE id=?",
				next.Strength, string(next.Status), next.UpdatedAt, next.ID).Error; err != nil {
				return err
			}
			n++
		}
		return nil
	})
	return n, err
}

// ListItems 实现 memory.OperatorStore；公私隔离在 SQL 层强制执行。
func (s *MemoryStore) ListItems(ctx context.Context, f memory.ListFilter) (memory.ListResult, error) {
	if f.Scope == event.ScopeUserPrivate && !f.IncludePrivate {
		return memory.ListResult{Items: []memory.Item{}, Total: 0}, nil
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 100 {
		limit = 100
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	where := []string{"1=1"}
	args := []any{}
	if !f.IncludePrivate {
		where = append(where, "scope <> 'user_private'")
	}
	if f.Scope != "" {
		where = append(where, "scope = ?")
		args = append(args, string(f.Scope))
	}
	if f.Kind != "" {
		where = append(where, "kind = ?")
		args = append(args, string(f.Kind))
	}
	if f.Status != "" {
		where = append(where, "status = ?")
		args = append(args, string(f.Status))
	}
	if threadID := strings.TrimSpace(f.ThreadID); threadID != "" {
		where = append(where, "thread_id = ?")
		args = append(args, threadID)
	}
	if ownerID := strings.TrimSpace(f.OwnerID); ownerID != "" {
		where = append(where, "owner_id = ?")
		args = append(args, ownerID)
	}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + q + "%"
		where = append(where, "(content ILIKE ? OR id ILIKE ? OR owner_id ILIKE ? OR thread_id ILIKE ?)")
		args = append(args, like, like, like, like)
	}
	whereSQL := strings.Join(where, " AND ")
	var total int
	if err := s.db.WithContext(ctx).Raw("SELECT count(*) FROM memory_item WHERE "+whereSQL, args...).Scan(&total).Error; err != nil {
		return memory.ListResult{}, err
	}
	if total == 0 || offset >= total {
		return memory.ListResult{Items: []memory.Item{}, Total: total}, nil
	}
	queryArgs := append(append([]any(nil), args...), limit, offset)
	var rows []memoryRow
	if err := s.db.WithContext(ctx).Raw(memorySelectSQL+" WHERE "+whereSQL+" ORDER BY updated_at DESC, id DESC LIMIT ? OFFSET ?", queryArgs...).Scan(&rows).Error; err != nil {
		return memory.ListResult{}, err
	}
	items := make([]memory.Item, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.toDomain())
	}
	return memory.ListResult{Items: items, Total: total}, nil
}

var _ memory.Repository = (*MemoryStore)(nil)
var _ memory.OperatorStore = (*MemoryStore)(nil)
