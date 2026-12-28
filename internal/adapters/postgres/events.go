package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"RaiseMyFish/internal/core/event"
	"RaiseMyFish/internal/core/scene"
	"gorm.io/gorm"
)

// EventStore 实现 event.Log。
type EventStore struct{ db *gorm.DB }

const eventSelect = `SELECT e.*,coalesce(m.domain,'conversation') AS domain,coalesce(m.severity,2) AS severity,
 m.coalesce_key,m.window_seconds,m.after_seconds,m.delta,m.public_summary
 FROM event_log e LEFT JOIN event_metadata m ON m.event_id=e.id`

type eventRow struct {
	Domain, CoalesceKey, PublicSummary    string
	Severity, WindowSeconds, AfterSeconds int
	Delta                                 int64
	ID                                    string
	Seq                                   int64
	DedupeKey                             string
	Source                                string
	Channel                               string
	ThreadID                              string
	ActorID                               string
	ActorName                             string
	AddresseeID                           string
	ReplyTo                               string
	Kind                                  string
	Text                                  string
	Scope                                 string
	Salience                              float64
	Tags                                  stringArray
	Payload                               []byte
	OccurredAt                            time.Time
	ReceivedAt                            time.Time
}

func (r eventRow) toDomain() event.Event {
	payload := json.RawMessage(nil)
	if len(r.Payload) > 0 && string(r.Payload) != "{}" {
		payload = append(json.RawMessage(nil), r.Payload...)
	}
	return event.Event{
		Domain: event.Domain(r.Domain), Severity: r.Severity, CoalesceKey: r.CoalesceKey, WindowSeconds: r.WindowSeconds, AfterSeconds: r.AfterSeconds, Delta: r.Delta, PublicSummary: r.PublicSummary,
		ID: r.ID, Seq: r.Seq, DedupeKey: r.DedupeKey, Source: r.Source,
		Channel: event.Channel(r.Channel), ThreadID: r.ThreadID, ActorID: r.ActorID,
		ActorName: r.ActorName, AddresseeID: r.AddresseeID, ReplyTo: r.ReplyTo,
		Kind: event.Kind(r.Kind), Text: r.Text, Scope: event.Scope(r.Scope),
		Salience: r.Salience, Tags: []string(r.Tags), Payload: payload,
		OccurredAt: r.OccurredAt, ReceivedAt: r.ReceivedAt,
	}
}

// Append 幂等插入事件并保证全局 seq。
func (s *EventStore) Append(ctx context.Context, e event.Event) (event.AppendResult, error) {
	e, err := e.Normalize(effectiveNow(ctx))
	if err != nil {
		return event.AppendResult{}, err
	}
	payload, err := jsonBytes(e.Payload)
	if err != nil {
		return event.AppendResult{}, err
	}
	inserted := false
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		kind := threadKind(e)
		roomID := ""
		peerID := ""
		if kind == scene.KindRoom {
			roomID = e.ThreadID
		}
		if kind == scene.KindDM {
			peerID = e.ActorID
		}
		if e.Domain != "" && e.Domain != event.Conversation {
			// 非对话/系统观测事件只推进时间戳，绝不覆盖既有会话线程的 channel/kind/peer_id/private 标志。
			if err := tx.Exec(`
				INSERT INTO thread(id,kind,channel,room_id,peer_id,title,private,created_at,updated_at)
				VALUES (?,?,?,?,?,?,?,?,?)
				ON CONFLICT (id) DO UPDATE SET
					updated_at=GREATEST(thread.updated_at, EXCLUDED.updated_at)
			`, e.ThreadID, string(kind), string(e.Channel), roomID, peerID, "", e.Private() || e.Channel == event.ChannelDM, e.ReceivedAt, e.ReceivedAt).Error; err != nil {
				return err
			}
		} else {
			if err := tx.Exec(`
				INSERT INTO thread(id,kind,channel,room_id,peer_id,title,private,created_at,updated_at)
				VALUES (?,?,?,?,?,?,?,?,?)
				ON CONFLICT (id) DO UPDATE SET
					channel=EXCLUDED.channel,
					private=EXCLUDED.private,
					updated_at=GREATEST(thread.updated_at, EXCLUDED.updated_at)
			`, e.ThreadID, string(kind), string(e.Channel), roomID, peerID, "", e.Private(), e.ReceivedAt, e.ReceivedAt).Error; err != nil {
				return err
			}
		}
		result := tx.Exec(`
			INSERT INTO event_log(
				id,dedupe_key,source,channel,thread_id,actor_id,actor_name,addressee_id,reply_to,
				kind,text,scope,salience,tags,payload,occurred_at,received_at
			) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?::jsonb,?,?)
			ON CONFLICT (dedupe_key) DO NOTHING
		`, e.ID, e.DedupeKey, e.Source, string(e.Channel), e.ThreadID, e.ActorID, e.ActorName,
			e.AddresseeID, e.ReplyTo, string(e.Kind), e.Text, string(e.Scope), e.Salience,
			stringArray(e.Tags), payload, e.OccurredAt, e.ReceivedAt)
		inserted = result.RowsAffected == 1
		if result.Error != nil || !inserted {
			return result.Error
		}
		if e.Domain == event.Conversation && e.Severity == 2 && e.CoalesceKey == "" && e.WindowSeconds == 0 && e.AfterSeconds == 0 && e.Delta == 0 {
			return nil
		}
		return tx.Exec(`INSERT INTO event_metadata(event_id,domain,severity,coalesce_key,window_seconds,after_seconds,delta,public_summary)
 VALUES (?,?,?,?,?,?,?,?)`, e.ID, e.Domain, e.Severity, e.CoalesceKey, e.WindowSeconds, e.AfterSeconds, e.Delta, e.PublicSummary).Error
	})
	if err != nil {
		return event.AppendResult{}, err
	}
	row, err := s.byDedupe(ctx, e.DedupeKey)
	if err != nil {
		return event.AppendResult{}, err
	}
	return event.AppendResult{Event: row.toDomain(), Inserted: inserted}, nil
}

func threadKind(e event.Event) scene.Kind {
	switch e.Channel {
	case event.ChannelLive:
		return scene.KindRoom
	case event.ChannelDM:
		return scene.KindDM
	case event.ChannelQQ:
		if e.Private() {
			return scene.KindDM
		}
		return scene.KindQQ
	default:
		return scene.KindThread
	}
}

func (s *EventStore) byDedupe(ctx context.Context, key string) (eventRow, error) {
	var row eventRow
	err := s.db.WithContext(ctx).Raw(eventSelect+` WHERE dedupe_key=?`, key).Scan(&row).Error
	if err != nil {
		return eventRow{}, err
	}
	if row.ID == "" {
		return eventRow{}, event.ErrNotFound
	}
	return row, nil
}

// Get 返回事件。
func (s *EventStore) Get(ctx context.Context, id string) (event.Event, error) {
	var row eventRow
	err := s.db.WithContext(ctx).Raw(eventSelect+` WHERE id=?`, id).Scan(&row).Error
	if err != nil {
		return event.Event{}, err
	}
	if row.ID == "" {
		return event.Event{}, event.ErrNotFound
	}
	return row.toDomain(), nil
}

// List 按过滤条件查询事件。
func (s *EventStore) List(ctx context.Context, q event.Query) ([]event.Event, error) {
	limit := q.Limit
	if limit <= 0 || limit > 10000 {
		limit = 1000
	}
	where := []string{"1=1"}
	args := []any{}
	if a := q.HistoryAudience; a != nil {
		where = append(where, "e.thread_id=? AND e.thread_id<>'' AND e.channel=? AND e.kind IN (?,?)")
		args = append(args, a.ThreadID, a.Channel, event.KindMessage, event.KindActionSent)
		if a.Private {
			where = append(where, "e.scope=? AND ((e.kind=? AND e.actor_id=? AND e.actor_id<>'') OR (e.kind=? AND e.addressee_id=? AND e.addressee_id<>''))")
			args = append(args, event.ScopeUserPrivate, event.KindMessage, a.ActorID, event.KindActionSent, a.ActorID)
		} else {
			where = append(where, "e.scope IN (?,?)")
			args = append(args, event.ScopePublic, event.ScopeRoom)
		}
	}
	if q.AfterSeq > 0 {
		where = append(where, "seq > ?")
		args = append(args, q.AfterSeq)
	}
	if q.ThroughSeq > 0 {
		where = append(where, "seq <= ?")
		args = append(args, q.ThroughSeq)
	}
	if len(q.ThreadIDs) > 0 {
		where = append(where, "thread_id = ANY(?::text[])")
		args = append(args, stringArray(q.ThreadIDs))
	}
	if len(q.Channels) > 0 {
		values := make([]string, 0, len(q.Channels))
		for _, v := range q.Channels {
			values = append(values, string(v))
		}
		where = append(where, "channel = ANY(?::text[])")
		args = append(args, stringArray(values))
	}
	if len(q.Kinds) > 0 {
		values := make([]string, 0, len(q.Kinds))
		for _, v := range q.Kinds {
			values = append(values, string(v))
		}
		where = append(where, "kind = ANY(?::text[])")
		args = append(args, stringArray(values))
	}
	if len(q.ActorIDs) > 0 {
		where = append(where, "actor_id = ANY(?::text[])")
		args = append(args, stringArray(q.ActorIDs))
	}
	if q.Since != nil {
		where = append(where, "received_at >= ?")
		args = append(args, *q.Since)
	}
	if q.Until != nil {
		where = append(where, "received_at <= ?")
		args = append(args, *q.Until)
	}
	args = append(args, limit)
	sql := eventSelect + ` WHERE ` + strings.Join(where, " AND ") + ` ORDER BY seq ASC LIMIT ?`
	var rows []eventRow
	if err := s.db.WithContext(ctx).Raw(sql, args...).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]event.Event, 0, len(rows))
	for _, row := range rows {
		out = append(out, row.toDomain())
	}
	return out, nil
}

// LastSeq 返回最大 seq。
func (s *EventStore) LastSeq(ctx context.Context) (int64, error) {
	var seq int64
	if err := s.db.WithContext(ctx).Raw("SELECT COALESCE(MAX(seq),0) FROM event_log").Scan(&seq).Error; err != nil {
		return 0, err
	}
	return seq, nil
}

// ThreadIDs 返回最近活跃线程。
func (s *EventStore) ThreadIDs(ctx context.Context, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 1000
	}
	var ids []string
	err := s.db.WithContext(ctx).Raw(`
		SELECT thread_id FROM event_log GROUP BY thread_id
		ORDER BY MAX(seq) DESC LIMIT ?`, limit).Scan(&ids).Error
	return ids, err
}

var _ event.Log = (*EventStore)(nil)

var _ = errors.Is
