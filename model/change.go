package model

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// Result describes an applied (or replayed) change.
type Result struct {
	ChangeID string
	// Revision is the head revision after the change. A change with only
	// notes, ink or layout leaves it unchanged.
	Revision int64
	// Replayed is true when the idempotency key was seen before; nothing was
	// written and the original result is returned.
	Replayed bool
	// IDs has one entry per operation: the ID of the entity it created or
	// acted on, with generated IDs filled in.
	IDs []string
}

// envelope is the payload column of an op row.
type envelope struct {
	Args      json.RawMessage `json:"args"`                // the operation, IDs resolved
	Target    string          `json:"target,omitempty"`    // see Result.IDs
	Owner     string          `json:"owner,omitempty"`     // source node retained after edge deletion
	Touches   []string        `json:"touches,omitempty"`   // fields it changed, for conflict checks
	Req       string          `json:"req"`                 // hash of the whole change request
	Rationale string          `json:"rationale,omitempty"` // why, from the change
}

func (c Change) check() error {
	if c.ProjectID == "" {
		return fmt.Errorf("%w: change needs a project", ErrInvalid)
	}
	if err := c.Actor.check(); err != nil {
		return err
	}
	if c.IdempotencyKey == "" {
		return fmt.Errorf("%w: change needs an idempotency key", ErrInvalid)
	}
	if c.BaseRevision < 0 {
		return fmt.Errorf("%w: negative base revision", ErrInvalid)
	}
	if len(c.Ops) == 0 {
		return fmt.Errorf("%w: change has no operations", ErrInvalid)
	}
	for i, op := range c.Ops {
		if op == nil {
			return fmt.Errorf("%w: operation %d is nil", ErrInvalid, i)
		}
		if err := op.check(); err != nil {
			return fmt.Errorf("operation %d (%s): %w", i, op.Type(), err)
		}
	}
	return nil
}

func (c Change) requestHash() (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

// Apply applies a change atomically. Either every operation takes effect, in
// order, and the change produces one revision (when it has a semantic
// operation), or nothing is written and the error says why:
//
//   - ErrInvalid: malformed, or rejected by the Validator
//   - ErrNotFound, ErrDuplicate: a referenced entity is missing, or a slug or
//     ID is taken
//   - *ConflictError (ErrConflict): a field the change touches was modified
//     after BaseRevision
//   - *ProposalError (ErrPinned): an LLM change touches a field set by a user
//     or agent
//   - ErrIdempotencyMismatch: the key was used for a different change
//
// A change whose idempotency key was already applied returns the original
// Result with Replayed set.
func (s *Store) Apply(ctx context.Context, ch Change) (Result, error) {
	return s.apply(ctx, ch, nil)
}

// replacement is how ApplyReplacement differs from Apply.
type replacement struct {
	wantHash string
}

// ApplyReplacement applies a change that replaces the whole model, for a
// restore from a text snapshot (decision #22). After every operation ran,
// every node and edge of the final model, kept or written, is validated
// against the complete graph, instead of node configs operation by
// operation, so references that only hold once the whole graph is back (an
// event trigger's source edge) are fine; this holds even when the change only
// moves layout. NodeReplaceConfig is valid only here. The change commits only when the
// resulting semantic hash equals wantHash; otherwise nothing is written and
// the error wraps ErrInvalid.
func (s *Store) ApplyReplacement(ctx context.Context, ch Change, wantHash string) (Result, error) {
	if wantHash == "" {
		return Result{}, fmt.Errorf("%w: a replacement needs the semantic hash it must produce", ErrInvalid)
	}
	return s.apply(ctx, ch, &replacement{wantHash: wantHash})
}

func (s *Store) apply(ctx context.Context, ch Change, rep *replacement) (Result, error) {
	if err := ch.check(); err != nil {
		return Result{}, err
	}
	req, err := ch.requestHash()
	if err != nil {
		return Result{}, err
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Result{}, err
	}
	defer tx.Rollback()

	var head int64
	err = tx.QueryRowContext(ctx, `SELECT head_revision FROM project WHERE id = ?`, ch.ProjectID).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) {
		return Result{}, fmt.Errorf("%w: project %s", ErrNotFound, ch.ProjectID)
	} else if err != nil {
		return Result{}, err
	}

	if res, ok, err := replay(ctx, tx, ch, req); err != nil || ok {
		return res, err
	}
	if ch.BaseRevision > head {
		return Result{}, fmt.Errorf("%w: base revision %d is ahead of head %d", ErrInvalid, ch.BaseRevision, head)
	}

	semantic := false
	for _, op := range ch.Ops {
		semantic = semantic || op.semantic()
	}
	rev := head
	if semantic {
		rev = head + 1
	}
	changeID, err := s.ids()
	if err != nil {
		return Result{}, err
	}

	// Per-field conflict check against everything accepted since the base
	// revision. Only semantic changes are checked: layout, ink and notes are
	// last-writer-wins.
	var prior []string
	if semantic && ch.BaseRevision < head {
		if prior, err = touchesSince(ctx, tx, ch.ProjectID, ch.BaseRevision); err != nil {
			return Result{}, err
		}
	}
	conflict := func(claims []string) error {
		if fields := overlapping(prior, claims); len(fields) > 0 {
			return &ConflictError{BaseRevision: ch.BaseRevision, Head: head, Fields: fields}
		}
		return nil
	}
	var static []string
	for _, op := range ch.Ops {
		static = append(static, op.touches()...)
	}
	if err := conflict(static); err != nil {
		return Result{}, err
	}

	a := &applier{s: s, ctx: ctx, tx: tx, ch: &ch, now: s.now(), rep: rep}
	if semantic || rep != nil {
		if err := a.captureBefore(); err != nil {
			return Result{}, err
		}
	}
	res := Result{ChangeID: changeID, Revision: rev, IDs: make([]string, 0, len(ch.Ops))}
	var all []string
	for _, op := range ch.Ops {
		opID, err := a.insertOp(op, changeID, rev)
		if err != nil {
			return Result{}, err
		}
		a.opID, a.resolved, a.extra, a.owner = opID, op, nil, ""
		if err := op.apply(a); err != nil {
			var pe *ProposalError
			if errors.As(err, &pe) {
				pe.Change = ch
			}
			return Result{}, err
		}
		touches := append(a.resolved.touches(), a.extra...)
		all = append(all, touches...)
		args, err := json.Marshal(a.resolved)
		if err != nil {
			return Result{}, err
		}
		env := envelope{Args: args, Target: a.resolved.target(), Owner: a.owner, Touches: touches, Req: req, Rationale: ch.Rationale}
		payload, err := json.Marshal(env)
		if err != nil {
			return Result{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE op SET payload = ? WHERE id = ?`, string(payload), opID); err != nil {
			return Result{}, err
		}
		res.IDs = append(res.IDs, env.Target)
	}
	if err := conflict(all); err != nil {
		return Result{}, err
	}
	// New top-level nodes without a layout get a grid cell (placement.go).
	if addsNodes(ch) {
		if err := placeUnplaced(ctx, tx, ch.ProjectID); err != nil {
			return Result{}, err
		}
	}
	// A replacement checks the whole final model, even when it only moved
	// layout.
	if semantic || rep != nil {
		if err := a.validateFinal(); err != nil {
			return Result{}, err
		}
		if err := a.validateChange(); err != nil {
			return Result{}, err
		}
		if rep != nil {
			snap, err := snapshotTx(ctx, tx, ch.ProjectID)
			if err != nil {
				return Result{}, err
			}
			if got := snap.Hash(); got != rep.wantHash {
				return Result{}, fmt.Errorf("%w: the replacement gives semantic hash %s, not %s; the kind registry normalizes a config differently", ErrInvalid, got, rep.wantHash)
			}
		}
	}
	if semantic {
		if _, err := tx.ExecContext(ctx, `UPDATE project SET head_revision = ? WHERE id = ?`, rev, ch.ProjectID); err != nil {
			return Result{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Result{}, err
	}
	return res, nil
}

// replay returns the original result when the change's idempotency key was
// applied before.
func replay(ctx context.Context, tx *sql.Tx, ch Change, req string) (Result, bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT change_id, result_revision, payload FROM op
		WHERE project_id = ? AND idempotency_key = ? ORDER BY id`, ch.ProjectID, ch.IdempotencyKey)
	if err != nil {
		return Result{}, false, err
	}
	defer rows.Close()
	var res Result
	for rows.Next() {
		var payload string
		if err := rows.Scan(&res.ChangeID, &res.Revision, &payload); err != nil {
			return Result{}, false, err
		}
		var env envelope
		if err := json.Unmarshal([]byte(payload), &env); err != nil {
			return Result{}, false, fmt.Errorf("model: corrupt op payload: %w", err)
		}
		if env.Req != req {
			return Result{}, false, ErrIdempotencyMismatch
		}
		res.IDs = append(res.IDs, env.Target)
	}
	if err := rows.Err(); err != nil {
		return Result{}, false, err
	}
	res.Replayed = len(res.IDs) > 0
	return res, res.Replayed, nil
}

// touchesSince returns every field key touched by operations accepted after
// the given revision.
func touchesSince(ctx context.Context, tx *sql.Tx, project string, base int64) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT payload FROM op WHERE project_id = ? AND result_revision > ?`, project, base)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var payload string
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		var env envelope
		if err := json.Unmarshal([]byte(payload), &env); err != nil {
			return nil, fmt.Errorf("model: corrupt op payload: %w", err)
		}
		out = append(out, env.Touches...)
	}
	return out, rows.Err()
}

// overlapping returns the sorted, distinct claims that overlap a prior touch.
func overlapping(prior, claims []string) []string {
	var out []string
	for _, c := range claims {
		for _, p := range prior {
			if overlaps(c, p) {
				out = append(out, c)
				break
			}
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// applier carries the state of one change while its operations run inside the
// transaction.
type applier struct {
	s   *Store
	ctx context.Context
	tx  *sql.Tx
	ch  *Change
	now string

	opID     int64    // row of the operation being applied
	resolved Op       // that operation with generated IDs filled in
	extra    []string // touches beyond resolved.touches()
	owner    string   // timeline owner of an entity removed by this operation

	rep    *replacement // set by ApplyReplacement
	before *graphView   // the graph before the first operation, for ValidateChange
}

func (a *applier) insertOp(op Op, changeID string, rev int64) (int64, error) {
	r, err := a.tx.ExecContext(a.ctx, `INSERT INTO op
		(project_id, change_id, actor_type, actor_id, session_id, type, payload, base_revision, result_revision, idempotency_key, created_at)
		VALUES (?, ?, ?, ?, ?, ?, '{}', ?, ?, ?, ?)`,
		a.ch.ProjectID, changeID, string(a.ch.Actor.Type), nullable(a.ch.Actor.ID), nullable(a.ch.Actor.Session),
		op.Type(), a.ch.BaseRevision, rev, a.ch.IdempotencyKey, a.now)
	if err != nil {
		return 0, err
	}
	return r.LastInsertId()
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// newID returns id, or a generated one when empty.
func (a *applier) newID(id string) (string, error) {
	if id != "" {
		return id, nil
	}
	return a.s.ids()
}

// idTaken reports whether any node or edge already uses id. Node and edge IDs
// share one space because field_source.owner_id holds either.
func (a *applier) idTaken(id string) (bool, error) {
	var n int
	err := a.tx.QueryRowContext(a.ctx, `SELECT (SELECT COUNT(*) FROM node WHERE id = ?) + (SELECT COUNT(*) FROM edge WHERE id = ?)`, id, id).Scan(&n)
	return n > 0, err
}

func notFound(what, id string) error { return fmt.Errorf("%w: %s %s", ErrNotFound, what, id) }

func (a *applier) invalid(err error) error {
	if errors.Is(err, ErrInvalid) {
		return err
	}
	return fmt.Errorf("%w: %v", ErrInvalid, err)
}
