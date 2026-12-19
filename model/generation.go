package model

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

// Generations (docs/block-catalog-and-model.md sections 6.3 and 10, decision
// #5). A generation is the record of one model state applied, or being
// applied, to an environment: its canonical model, semantic hash, stack
// version, plan text and result. The record is written once; only its status
// and result change, and an applied or failed generation is final. Each
// environment has its own sequence. A promote creates a prod generation
// (M5.1); the prod pointer, environment.current_generation, moves only when a
// generation finishes as applied.

// GenerationStatus is where a generation is in its life.
type GenerationStatus string

const (
	GenerationPlanned  GenerationStatus = "planned"
	GenerationApplying GenerationStatus = "applying"
	GenerationApplied  GenerationStatus = "applied"
	GenerationFailed   GenerationStatus = "failed"
)

func (s GenerationStatus) valid() bool {
	switch s {
	case GenerationPlanned, GenerationApplying, GenerationApplied, GenerationFailed:
		return true
	}
	return false
}

// Generation is one row of the generation table. Model is empty in a list.
type Generation struct {
	ID           int64            `json:"id"`
	ProjectID    string           `json:"project"`
	Env          string           `json:"env"`
	Seq          int64            `json:"seq"`
	Revision     int64            `json:"revision"`
	SemanticHash string           `json:"semanticHash"`
	Model        json.RawMessage  `json:"model,omitempty"`
	StackVersion string           `json:"stackVersion"`
	Plan         string           `json:"plan"`
	Status       GenerationStatus `json:"status"`
	// Result says in words what the apply did: which steps applied and which
	// failed.
	Result    string `json:"result,omitempty"`
	CreatedAt string `json:"createdAt"`
	AppliedAt string `json:"appliedAt,omitempty"`
	// SnapshotRef names the database snapshot taken before the generation
	// applied (M5.2): a directory for manual recovery only, empty when there
	// was nothing to copy.
	SnapshotRef string `json:"snapshotRef,omitempty"`
	// GitCommit is the commit of the generation's text snapshot in the local
	// history repository (M5.6), written after the apply. It is empty until
	// then, and starts with "failed: " when the write failed; a failed write
	// never fails the apply.
	GitCommit string `json:"gitCommit,omitempty"`
}

// NewGeneration is the input of CreateGeneration. Model is the canonical
// model JSON (Snapshot.CanonicalJSON): it holds secrets by name only.
type NewGeneration struct {
	ProjectID    string
	Env          string
	Revision     int64
	SemanticHash string
	Model        json.RawMessage
	StackVersion string
	Plan         string
	// Status defaults to planned.
	Status GenerationStatus
}

func checkGenerationEnv(env string) error {
	if env != "draft" && env != "prod" {
		return fmt.Errorf("%w: environment must be draft or prod", ErrInvalid)
	}
	return nil
}

// CreateGeneration records a generation with the next sequence number of its
// environment.
func (s *Store) CreateGeneration(ctx context.Context, n NewGeneration) (Generation, error) {
	if n.Status == "" {
		n.Status = GenerationPlanned
	}
	return s.createGeneration(ctx, n, "", false)
}

// CreateAppliedGeneration records a generation that has already applied, as
// the draft's passes do: the row is written as applied, with result and the
// applied time, and the environment's pointer moves to it in the same
// transaction. A crash leaves both or neither, never an applying row. The
// status in n is ignored.
func (s *Store) CreateAppliedGeneration(ctx context.Context, n NewGeneration, result string) (Generation, error) {
	n.Status = GenerationApplied
	return s.createGeneration(ctx, n, result, true)
}

// createGeneration inserts the generation. applied says it is written final:
// with result, its applied time and the environment's pointer.
func (s *Store) createGeneration(ctx context.Context, n NewGeneration, result string, applied bool) (Generation, error) {
	if err := checkGenerationEnv(n.Env); err != nil {
		return Generation{}, err
	}
	if !n.Status.valid() {
		return Generation{}, fmt.Errorf("%w: generation status %q", ErrInvalid, n.Status)
	}
	if len(n.Model) == 0 || !json.Valid(n.Model) {
		return Generation{}, fmt.Errorf("%w: a generation needs the canonical model JSON", ErrInvalid)
	}
	if err := s.requireProject(ctx, n.ProjectID); err != nil {
		return Generation{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Generation{}, err
	}
	defer tx.Rollback()
	var seq int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) + 1 FROM generation WHERE project_id = ? AND env = ?`, n.ProjectID, n.Env).Scan(&seq); err != nil {
		return Generation{}, err
	}
	now := s.now()
	var appliedAt any // NULL until the generation applies
	if applied {
		appliedAt = now
	}
	res, err := tx.ExecContext(ctx, `INSERT INTO generation
		(project_id, env, seq, revision, semantic_hash, model, stack_version, plan, status, result, created_at, applied_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		n.ProjectID, n.Env, seq, n.Revision, n.SemanticHash, string(n.Model), n.StackVersion, n.Plan, string(n.Status), result, now, appliedAt)
	if err != nil {
		return Generation{}, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Generation{}, err
	}
	if applied {
		if _, err := tx.ExecContext(ctx, `INSERT INTO environment (project_id, name, current_generation) VALUES (?, ?, ?)
			ON CONFLICT (project_id, name) DO UPDATE SET current_generation = excluded.current_generation`, n.ProjectID, n.Env, id); err != nil {
			return Generation{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Generation{}, err
	}
	g := Generation{
		ID: id, ProjectID: n.ProjectID, Env: n.Env, Seq: seq, Revision: n.Revision, SemanticHash: n.SemanticHash,
		Model: n.Model, StackVersion: n.StackVersion, Plan: n.Plan, Status: n.Status, Result: result, CreatedAt: now,
	}
	if applied {
		g.AppliedAt = now
	}
	return g, nil
}

// SetGenerationSnapshot records the snapshot reference of a generation that is
// not final yet: the snapshot is taken after the generation is recorded as
// applying and before any step applies.
func (s *Store) SetGenerationSnapshot(ctx context.Context, id int64, ref string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var cur string
	err = tx.QueryRowContext(ctx, `SELECT status FROM generation WHERE id = ?`, id).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: generation %d", ErrNotFound, id)
	} else if err != nil {
		return err
	}
	if GenerationStatus(cur).rank() >= 2 {
		return fmt.Errorf("%w: generation %d is %s; its snapshot is final", ErrInvalid, id, cur)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE generation SET db_snapshot_ref = ? WHERE id = ?`, ref, id); err != nil {
		return err
	}
	return tx.Commit()
}

// SetGenerationCommit records the git commit of a generation's text snapshot
// (M5.6), or why writing it failed. The snapshot is written after the
// generation finished, so the generation may be final.
func (s *Store) SetGenerationCommit(ctx context.Context, id int64, commit string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	r, err := s.db.ExecContext(ctx, `UPDATE generation SET git_commit = ? WHERE id = ?`, commit, id)
	if err != nil {
		return err
	}
	if n, _ := r.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: generation %d", ErrNotFound, id)
	}
	return nil
}

// GenerationsAwaitingCommit returns the applied generations of a project,
// in both environments, that have no snapshot commit recorded yet, oldest
// first and without their models. It is the history's durable queue: what a
// crash left unwritten is found again on the next start.
func (s *Store) GenerationsAwaitingCommit(ctx context.Context, project string) ([]Generation, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+generationCols+` FROM generation
		WHERE project_id = ? AND status = ? AND COALESCE(git_commit, '') = '' ORDER BY id`, project, string(GenerationApplied))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Generation{}
	for rows.Next() {
		g, err := scanGeneration(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

// rank orders the statuses: a generation only moves forward.
func (s GenerationStatus) rank() int {
	switch s {
	case GenerationPlanned:
		return 0
	case GenerationApplying:
		return 1
	}
	return 2
}

// FinishGeneration moves a generation forward: planned, applying, then applied
// or failed. result says in words what happened. An applied or failed
// generation is final. Finishing as applied also moves the environment's
// pointer to it, in the same transaction, so the pointer never names a
// generation that did not fully apply.
func (s *Store) FinishGeneration(ctx context.Context, id int64, status GenerationStatus, result string) error {
	if !status.valid() {
		return fmt.Errorf("%w: generation status %q", ErrInvalid, status)
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var project, env, cur string
	err = tx.QueryRowContext(ctx, `SELECT project_id, env, status FROM generation WHERE id = ?`, id).Scan(&project, &env, &cur)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("%w: generation %d", ErrNotFound, id)
	} else if err != nil {
		return err
	}
	from := GenerationStatus(cur)
	if from.rank() >= 2 || status.rank() <= from.rank() {
		return fmt.Errorf("%w: generation %d is %s and cannot become %s", ErrInvalid, id, from, status)
	}
	if status == GenerationApplied {
		if _, err := tx.ExecContext(ctx, `UPDATE generation SET status = ?, result = ?, applied_at = ? WHERE id = ?`,
			string(status), result, s.now(), id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO environment (project_id, name, current_generation) VALUES (?, ?, ?)
			ON CONFLICT (project_id, name) DO UPDATE SET current_generation = excluded.current_generation`, project, env, id); err != nil {
			return err
		}
	} else if _, err := tx.ExecContext(ctx, `UPDATE generation SET status = ?, result = ? WHERE id = ?`, string(status), result, id); err != nil {
		return err
	}
	return tx.Commit()
}

const generationCols = `id, project_id, env, seq, revision, semantic_hash, stack_version, plan, status, result, created_at, COALESCE(applied_at, ''), COALESCE(db_snapshot_ref, ''), COALESCE(git_commit, '')`

func scanGeneration(row interface{ Scan(...any) error }, withModel bool) (Generation, error) {
	var g Generation
	var status, mdl string
	dest := []any{&g.ID, &g.ProjectID, &g.Env, &g.Seq, &g.Revision, &g.SemanticHash, &g.StackVersion, &g.Plan, &status, &g.Result, &g.CreatedAt, &g.AppliedAt, &g.SnapshotRef, &g.GitCommit}
	if withModel {
		dest = append(dest, &mdl)
	}
	if err := row.Scan(dest...); err != nil {
		return Generation{}, err
	}
	g.Status = GenerationStatus(status)
	if withModel {
		g.Model = json.RawMessage(mdl)
	}
	return g, nil
}

// GetGeneration returns one generation with its model.
func (s *Store) GetGeneration(ctx context.Context, project, env string, seq int64) (Generation, error) {
	g, err := scanGeneration(s.db.QueryRowContext(ctx, `SELECT `+generationCols+`, model FROM generation WHERE project_id = ? AND env = ? AND seq = ?`, project, env, seq), true)
	if errors.Is(err, sql.ErrNoRows) {
		return Generation{}, fmt.Errorf("%w: generation %d of %s", ErrNotFound, seq, env)
	}
	return g, err
}

// CurrentGeneration returns the generation an environment's pointer names, with
// its model. ok is false when the environment has none.
func (s *Store) CurrentGeneration(ctx context.Context, project, env string) (g Generation, ok bool, err error) {
	if err := checkGenerationEnv(env); err != nil {
		return Generation{}, false, err
	}
	var id sql.NullInt64
	err = s.db.QueryRowContext(ctx, `SELECT current_generation FROM environment WHERE project_id = ? AND name = ?`, project, env).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && !id.Valid) {
		return Generation{}, false, nil
	}
	if err != nil {
		return Generation{}, false, err
	}
	g, err = scanGeneration(s.db.QueryRowContext(ctx, `SELECT `+generationCols+`, model FROM generation WHERE id = ?`, id.Int64), true)
	if err != nil {
		return Generation{}, false, err
	}
	return g, true, nil
}

// ListGenerations returns an environment's generations, newest first, without
// their models.
func (s *Store) ListGenerations(ctx context.Context, project, env string, limit int) ([]Generation, error) {
	if err := checkGenerationEnv(env); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+generationCols+` FROM generation WHERE project_id = ? AND env = ? ORDER BY seq DESC LIMIT ?`, project, env, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Generation{}
	for rows.Next() {
		g, err := scanGeneration(rows, false)
		if err != nil {
			return nil, err
		}
		out = append(out, g)
	}
	return out, rows.Err()
}
