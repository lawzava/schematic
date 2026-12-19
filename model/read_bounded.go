package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

const latestTimelineSQL = `SELECT id, project_id, change_id, actor_type, COALESCE(actor_id,''), COALESCE(session_id,''),
	type, payload, base_revision, result_revision, COALESCE(idempotency_key,''), created_at
	FROM op WHERE project_id = ? ORDER BY id DESC LIMIT ?`

// LatestTimeline returns at most limit of a project's latest operations, ordered
// oldest first. A nonpositive limit is invalid so callers cannot request an
// unbounded read accidentally.
func (s *Store) LatestTimeline(ctx context.Context, projectID string, limit int) ([]OpRecord, error) {
	return s.TimelineBefore(ctx, projectID, 0, limit)
}

const timelineBeforeSQL = `SELECT id, project_id, change_id, actor_type, COALESCE(actor_id,''), COALESCE(session_id,''),
	type, payload, base_revision, result_revision, COALESCE(idempotency_key,''), created_at
	FROM op WHERE project_id = ? AND id < ? ORDER BY id DESC LIMIT ?`

// TimelineBefore returns a bounded older page, oldest first. A zero cursor
// selects the latest page; positive cursors exclude that operation ID.
func (s *Store) TimelineBefore(ctx context.Context, projectID string, before int64, limit int) ([]OpRecord, error) {
	if before < 0 {
		return nil, fmt.Errorf("%w: timeline cursor must be non-negative", ErrInvalid)
	}
	if limit <= 0 {
		return nil, fmt.Errorf("%w: timeline limit must be positive", ErrInvalid)
	}
	query, args := latestTimelineSQL, []any{projectID, limit}
	if before > 0 {
		query, args = timelineBeforeSQL, []any{projectID, before, limit}
	}
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []OpRecord{}
	for rows.Next() {
		var r OpRecord
		var at, payload string
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.ChangeID, &at, &r.Actor.ID, &r.Actor.Session,
			&r.Type, &payload, &r.BaseRevision, &r.ResultRevision, &r.IdempotencyKey, &r.CreatedAt); err != nil {
			return nil, err
		}
		r.Actor.Type, r.Payload = ActorType(at), json.RawMessage(payload)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}

const changeByIdempotencyKeySQL = `SELECT change_id FROM op
	WHERE project_id = ? AND idempotency_key = ? ORDER BY id LIMIT 1`

// ChangeByIdempotencyKey looks up the change ID using the project's indexed
// idempotency key. It returns ErrNotFound when no change matches. Replay and
// request-equivalence checks remain owned by Apply.
func (s *Store) ChangeByIdempotencyKey(ctx context.Context, projectID, key string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, changeByIdempotencyKeySQL, projectID, key).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	return id, err
}
