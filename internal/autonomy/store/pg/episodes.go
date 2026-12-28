package pg

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"

	"gorm.io/gorm"
)

const episodeSelectCols = `
	id, owner_person_id, scope, session_id, world_id, topic_key,
	evidence_step_ids, evidence_digest, source_domain, fidelity_level,
	trust_tier, memory_gist, personal_angle, share_urge, surfaced_count,
	last_surfaced_at, growth_ingested_at, embedding_model_id, created_at, updated_at`

func scanEpisode(row interface{ Scan(...any) error }) (Episode, error) {
	var (
		ep             Episode
		stepIDs        textArray
		lastSurfaced   sql.NullTime
		growthIngested sql.NullTime
	)
	err := row.Scan(
		&ep.ID, &ep.OwnerPersonID, &ep.Scope, &ep.SessionID, &ep.WorldID, &ep.TopicKey,
		&stepIDs, &ep.EvidenceDigest, &ep.SourceDomain, &ep.FidelityLevel,
		&ep.TrustTier, &ep.MemoryGist, &ep.PersonalAngle, &ep.ShareUrge, &ep.SurfacedCount,
		&lastSurfaced, &growthIngested, &ep.EmbeddingModelID, &ep.CreatedAt, &ep.UpdatedAt,
	)
	if err != nil {
		return Episode{}, err
	}
	ep.EvidenceStepIDs = []string(stepIDs)
	ep.LastSurfacedAt = scanNullableTime(lastSurfaced)
	ep.GrowthIngestedAt = scanNullableTime(growthIngested)
	ep.CreatedAt = ep.CreatedAt.UTC()
	ep.UpdatedAt = ep.UpdatedAt.UTC()
	return ep, nil
}

// CreateEpisode 写入经检疫的自主经历，同事务验证会话围栏、租约有效、证据步骤真实性及向量模型绑定。
func (s *Store) CreateEpisode(ctx context.Context, params CreateEpisodeParams) (Episode, error) {
	owner, err := validateOwnerPersonID(params.OwnerPersonID)
	if err != nil {
		return Episode{}, err
	}
	sid := strings.TrimSpace(params.SessionID)
	worldID := strings.TrimSpace(params.WorldID)
	digest := strings.TrimSpace(params.EvidenceDigest)
	gist := strings.TrimSpace(params.MemoryGist)
	if sid == "" || worldID == "" || digest == "" || gist == "" || params.FencingToken <= 0 {
		return Episode{}, fmt.Errorf("%w: session_id、world_id、fencing_token、evidence_digest 与 memory_gist 必填", ErrInvalidArgument)
	}
	uniqueSteps := deduplicateNonEmpty(params.EvidenceStepIDs)
	if len(uniqueSteps) == 0 {
		return Episode{}, fmt.Errorf("%w: 至少需要 1 个真实证据步骤 ID", ErrInvalidEvidence)
	}
	fidelity := strings.TrimSpace(params.FidelityLevel)
	switch fidelity {
	case FidelityFullText, FidelityMetadataOnly, FidelityStateDelta:
	default:
		return Episode{}, fmt.Errorf("%w: 非法 fidelity_level %q", ErrInvalidArgument, fidelity)
	}
	trustTier := strings.TrimSpace(params.TrustTier)
	if trustTier == "" {
		trustTier = TrustTierSelfObserved
	}
	switch trustTier {
	case TrustTierSelfObserved, TrustTierQuarantined, TrustTierUserCorroborated:
	default:
		return Episode{}, fmt.Errorf("%w: 非法 trust_tier %q", ErrInvalidArgument, trustTier)
	}
	if params.ShareUrge < 0 || params.ShareUrge > 1 || math.IsNaN(float64(params.ShareUrge)) {
		return Episode{}, fmt.Errorf("%w: share_urge 必须在 [0, 1]", ErrInvalidArgument)
	}

	modelID := strings.TrimSpace(params.EmbeddingModelID)
	var vecLit any
	if len(params.Embedding) > 0 {
		if modelID == "" {
			return Episode{}, fmt.Errorf("%w: 写入向量时 embedding_model_id 必填", ErrInvalidEmbedding)
		}
		lit, err := formatHalfVec(params.Embedding)
		if err != nil {
			return Episode{}, err
		}
		vecLit = lit
	}

	epID := strings.TrimSpace(params.ID)
	if epID == "" {
		epID, err = generateID("aep")
		if err != nil {
			return Episode{}, err
		}
	}

	var out Episode
	err = s.withTenantWriteTx(ctx, owner, func(tx *gorm.DB) error {
		sess, err := lockSessionForUpdate(tx, owner, sid)
		if err != nil {
			return err
		}
		now, err := dbNow(tx)
		if err != nil {
			return err
		}
		if err := checkSessionLeaseGuard(sess, now, params.FencingToken, params.LeaseOwner, true); err != nil {
			return err
		}

		if sess.WorldID != worldID {
			return ErrInvalidEvidence
		}
		// 经历只能引用本会话已完成的有效观察，禁止提升证据保真度。
		var matched int
		if err := tx.Raw(`
			SELECT count(DISTINCT id)
			FROM autonomous_step_attempts
			WHERE owner_person_id = ? AND session_id = ? AND id = ANY(?::text[]) AND status IN ('ok','partial_degraded')
 AND (? = 'metadata_only' OR fidelity_level = ?)`,
			owner, sid, textArray(uniqueSteps), fidelity, fidelity,
		).Row().Scan(&matched); err != nil {
			return fmt.Errorf("核验经历证据步骤失败: %w", err)
		}
		if matched != len(uniqueSteps) {
			return fmt.Errorf("%w: 期望 %d 条证据步骤，实际匹配 %d 条", ErrInvalidEvidence, len(uniqueSteps), matched)
		}

		row := tx.Raw(`
			INSERT INTO autonomous_episodes (
				id, owner_person_id, scope, session_id, world_id, topic_key,
				evidence_step_ids, evidence_digest, source_domain, fidelity_level,
				trust_tier, memory_gist, personal_angle, share_urge,
				embedding_model_id, embedding, created_at, updated_at
			) VALUES (
				?, ?, 'self', ?, ?, ?,
				?::text[], ?, ?, ?,
				?, ?, ?, ?,
				?, ?::halfvec, ?, ?
			)
			RETURNING `+episodeSelectCols,
			epID, owner, sid, worldID, strings.TrimSpace(params.TopicKey),
			textArray(uniqueSteps), digest, strings.TrimSpace(params.SourceDomain), fidelity,
			trustTier, gist, strings.TrimSpace(params.PersonalAngle), params.ShareUrge,
			modelID, vecLit, now, now,
		).Row()
		inserted, err := scanEpisode(row)
		if err != nil {
			return fmt.Errorf("写入自主经历失败: %w", err)
		}
		out = inserted
		return nil
	})
	if err != nil {
		return Episode{}, err
	}
	return out, nil
}

// SearchEpisodes 执行严格模型隔离的向量检索：
// 单角色经历数 < exactScanThreshold（默认 500）走 B-Tree + 精确余弦扫描；
// >= 500 强制启用 SET LOCAL hnsw.iterative_scan = 'relaxed_order' 防 FORCE RLS 过滤漏召回。
func (s *Store) SearchEpisodes(ctx context.Context, params SearchEpisodesParams) ([]EpisodeMatch, error) {
	owner, err := validateOwnerPersonID(params.OwnerPersonID)
	if err != nil {
		return nil, err
	}
	modelID := strings.TrimSpace(params.EmbeddingModelID)
	if modelID == "" {
		return nil, fmt.Errorf("%w: 检索必须指定 embedding_model_id 以隔离向量空间", ErrInvalidEmbedding)
	}
	vecLit, err := formatHalfVec(params.Embedding)
	if err != nil {
		return nil, err
	}
	limit := params.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 200 {
		limit = 200
	}
	threshold := s.exactScanThreshold
	if threshold <= 0 {
		threshold = DefaultExactScanThreshold
	}

	var out []EpisodeMatch
	err = s.withTenantReadTx(ctx, owner, func(tx *gorm.DB) error {
		var ownerCount int
		if err := tx.Raw(`
			SELECT count(*) FROM (
				SELECT 1 FROM autonomous_episodes
				WHERE owner_person_id = ?
				  AND embedding IS NOT NULL
				  AND trust_tier <> 'quarantined'
				LIMIT ?
			) sub`, owner, threshold,
		).Row().Scan(&ownerCount); err != nil {
			return fmt.Errorf("统计自主经历向量基数失败: %w", err)
		}

		var (
			filterClause strings.Builder
			filterArgs   []any
		)
		filterClause.WriteString("owner_person_id = ? AND embedding IS NOT NULL AND embedding_model_id = ? AND trust_tier <> 'quarantined'")
		filterArgs = append(filterArgs, owner, modelID)
		if params.MaxSurfacedCount != nil {
			filterClause.WriteString(" AND surfaced_count <= ?")
			filterArgs = append(filterArgs, *params.MaxSurfacedCount)
		}
		if dom := strings.ToLower(strings.TrimSpace(params.SourceDomain)); dom != "" {
			// 使用生成列 source_domain_lower = ?，满足 §6.3 红线 2。
			filterClause.WriteString(" AND source_domain_lower = ?")
			filterArgs = append(filterArgs, dom)
		}
		if params.Since != nil && !params.Since.IsZero() {
			filterClause.WriteString(" AND created_at >= ?")
			filterArgs = append(filterArgs, params.Since.UTC())
		}

		useExact := ownerCount < threshold
		usedIterative := false

		var (
			query string
			args  []any
		)
		if useExact {
			query = `
				WITH candidates AS MATERIALIZED (
					SELECT ` + episodeSelectCols + `, embedding
					FROM autonomous_episodes
					WHERE ` + filterClause.String() + `
					ORDER BY created_at DESC, id DESC
					LIMIT ?
				)
				SELECT ` + episodeSelectCols + `,
				       (embedding <=> ?::halfvec)::double precision AS distance
				FROM candidates
				ORDER BY distance ASC, created_at DESC, id ASC
				LIMIT ?`
			args = append(args, filterArgs...)
			args = append(args, threshold, vecLit, limit)
		} else {
			var supported bool
			if err := tx.Raw("SELECT string_to_array(extversion, '.')::int[] >= ARRAY[0,8,0] FROM pg_extension WHERE extname = 'vector'").Row().Scan(&supported); err != nil {
				return fmt.Errorf("检测 pgvector 版本失败: %w", err)
			}
			if supported {
				if err := tx.Exec("SET LOCAL hnsw.iterative_scan = 'relaxed_order'").Error; err != nil {
					return fmt.Errorf("设置 hnsw.iterative_scan 失败: %w", err)
				}
				usedIterative = true
			}
			query = `
				SELECT ` + episodeSelectCols + `,
				       (embedding <=> ?::halfvec)::double precision AS distance
				FROM autonomous_episodes
				WHERE ` + filterClause.String() + `
				ORDER BY embedding <=> ?::halfvec ASC
				LIMIT ?`
			args = append(args, vecLit)
			args = append(args, filterArgs...)
			args = append(args, vecLit, limit)
		}

		fetch := func() error {
			rows, err := tx.Raw(query, args...).Rows()
			if err != nil {
				return fmt.Errorf("检索自主经历失败: %w", err)
			}
			defer func() { _ = rows.Close() }()

			for rows.Next() {
				var (
					ep             Episode
					stepIDs        textArray
					lastSurfaced   sql.NullTime
					growthIngested sql.NullTime
					distance       float64
				)
				if err := rows.Scan(
					&ep.ID, &ep.OwnerPersonID, &ep.Scope, &ep.SessionID, &ep.WorldID, &ep.TopicKey,
					&stepIDs, &ep.EvidenceDigest, &ep.SourceDomain, &ep.FidelityLevel,
					&ep.TrustTier, &ep.MemoryGist, &ep.PersonalAngle, &ep.ShareUrge, &ep.SurfacedCount,
					&lastSurfaced, &growthIngested, &ep.EmbeddingModelID, &ep.CreatedAt, &ep.UpdatedAt,
					&distance,
				); err != nil {
					return fmt.Errorf("扫描自主经历检索结果失败: %w", err)
				}
				ep.EvidenceStepIDs = []string(stepIDs)
				ep.LastSurfacedAt = scanNullableTime(lastSurfaced)
				ep.GrowthIngestedAt = scanNullableTime(growthIngested)
				ep.CreatedAt = ep.CreatedAt.UTC()
				ep.UpdatedAt = ep.UpdatedAt.UTC()
				if math.IsNaN(distance) || math.IsInf(distance, 0) {
					distance = 2
				}
				sim := math.Max(-1, math.Min(1, 1-distance))
				out = append(out, EpisodeMatch{
					Episode:           ep,
					Distance:          distance,
					Similarity:        sim,
					UsedExactScan:     useExact,
					UsedIterativeScan: usedIterative,
				})
			}
			return rows.Err()
		}
		if err := fetch(); err != nil {
			return err
		}
		// 近邻图可能在强过滤下耗尽候选。加零阻止规划器再次采用 ANN 排序，复用全部隔离条件。
		if !useExact && len(out) < limit {
			query = strings.Replace(query, "ORDER BY embedding <=> ?::halfvec ASC", "ORDER BY (embedding <=> ?::halfvec) + 0, id", 1)
			out = nil
			useExact = true
			return fetch()
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func deduplicateNonEmpty(items []string) []string {
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, raw := range items {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
