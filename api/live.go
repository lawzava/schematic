package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"time"

	"github.com/lawzava/schematic/model"
	_ "modernc.org/sqlite" // registered as "sqlite"; model imports it too
)

// Live is the server-wide event log behind the SSE stream.
//
// It holds no model truth. The model's op log stays the record of what
// happened; Live assigns every accepted change a monotonic event sequence
// number, keeps a bounded durable window of events so clients can resume
// with Last-Event-ID, and fans new events out to subscribers.
//
// The sequence lives in its own SQLite file (events.db), never reused:
// event.seq is AUTOINCREMENT, so ids survive restarts and pruning. Each
// project has a cursor, the last op row already turned into an event, which
// lets Recover publish changes that the model committed but the process
// never recorded (a crash between the two).
type Live struct {
	m   *model.Store
	db  *sql.DB
	log *slog.Logger

	heartbeat time.Duration
	retention int64
	subBuffer int
	// gate holds model writes while PauseWrites runs; writeWait bounds how
	// long a write waits for it.
	gate      writeGate
	writeWait time.Duration
	// onSemantic is called under mu for each recorded change that moved the
	// semantic revision. It must not block.
	onSemantic func(project string, revision int64)

	// mu serializes writes (apply, record, publish) and guards subs and seq.
	// Readers that need a state consistent with seq (snapshots, subscribing)
	// take the read lock.
	mu   sync.RWMutex
	seq  int64
	subs map[*subscriber]struct{}
	// behind holds the projects whose model has changes the event log has
	// not recorded yet (recording failed); healing holds the ones a retry
	// loop is already working on. Both are guarded by mu.
	behind  map[string]bool
	healing map[string]bool
	// recordFault, when set, fails every event write. Tests use it.
	recordFault func() error
	// backlogHook runs inside backlog between the prune check and the query.
	// Tests use it.
	backlogHook func()

	healBackoff time.Duration
	heals       sync.WaitGroup
	done        chan struct{}
	stopOnce    sync.Once
}

// ErrWritesPaused is returned by Apply when model writes stayed paused (see
// PauseWrites) for longer than the write wait. The caller retries.
var ErrWritesPaused = errors.New("api: model writes are paused")

// PauseWrites runs fn while every model write that goes through Apply (HTTP
// changes and MCP) waits, and returns once fn returned. Writes already in
// flight finish first. It gives up with ctx's error when they do not drain in
// time. fn must not call Apply or anything that waits for a write. The draft
// loop uses it so a destructive apply sees the model it was approved for.
func (l *Live) PauseWrites(ctx context.Context, fn func() error) error {
	return l.gate.pause(ctx, fn)
}

// WithWriteWait sets how long a write waits behind PauseWrites before it fails
// with ErrWritesPaused. The default is 10 seconds.
func WithWriteWait(d time.Duration) LiveOption { return func(l *Live) { l.writeWait = d } }

// ErrEventsBehind is returned by reads that need the event log to cover the
// model when it cannot be brought up to date.
var ErrEventsBehind = errors.New("api: event log is behind the model")

// WithHealBackoff sets the first delay of the retry loop that repairs the
// event log after a failed write; it doubles up to 5 seconds. The default is
// 100 ms.
func WithHealBackoff(d time.Duration) LiveOption { return func(l *Live) { l.healBackoff = d } }

// LiveOption configures OpenLive.
type LiveOption func(*Live)

// WithHeartbeat sets how often an idle SSE stream gets a comment line. The
// default is 15 seconds.
func WithHeartbeat(d time.Duration) LiveOption { return func(l *Live) { l.heartbeat = d } }

// WithRetention sets how many events are kept for resuming. A client whose
// Last-Event-ID is older gets a resync event. The default is 10000.
func WithRetention(n int) LiveOption { return func(l *Live) { l.retention = int64(n) } }

// WithSubscriberBuffer sets how many events may queue for one SSE client
// before it is dropped (it reconnects and catches up from the log). The
// default is 256.
func WithSubscriberBuffer(n int) LiveOption { return func(l *Live) { l.subBuffer = n } }

// WithLiveLogger sets the logger. The default is slog.Default().
func WithLiveLogger(log *slog.Logger) LiveOption { return func(l *Live) { l.log = log } }

const liveSchema = `
CREATE TABLE IF NOT EXISTS event (
  seq INTEGER PRIMARY KEY AUTOINCREMENT,
  project TEXT NOT NULL,
  type TEXT NOT NULL,
  data TEXT NOT NULL,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS event_project ON event (project, seq);
CREATE TABLE IF NOT EXISTS cursor (
  project TEXT PRIMARY KEY,
  last_op INTEGER NOT NULL,
  revision INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value INTEGER NOT NULL);
`

// OpenLive opens or creates the event log at path, on top of the model.
func OpenLive(path string, m *model.Store, opts ...LiveOption) (*Live, error) {
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Set("_txlock", "immediate")
	dsn := (&url.URL{Scheme: "file", Opaque: path, RawQuery: q.Encode()}).String()
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("api: open event log %s: %w", path, err)
	}
	l := &Live{
		m: m, db: db, log: slog.Default(),
		heartbeat: 15 * time.Second, retention: 10000, subBuffer: 256, writeWait: 10 * time.Second,
		subs: map[*subscriber]struct{}{}, done: make(chan struct{}),
		behind: map[string]bool{}, healing: map[string]bool{}, healBackoff: 100 * time.Millisecond,
	}
	for _, o := range opts {
		o(l)
	}
	if _, err := db.Exec(liveSchema); err != nil {
		db.Close()
		return nil, fmt.Errorf("api: event log schema: %w", err)
	}
	err = db.QueryRow(`SELECT COALESCE((SELECT seq FROM sqlite_sequence WHERE name = 'event'), 0)`).Scan(&l.seq)
	if err != nil {
		db.Close()
		return nil, err
	}
	return l, nil
}

// Close shuts the streams down and closes the event log.
func (l *Live) Close() error {
	l.Shutdown()
	l.heals.Wait()
	return l.db.Close()
}

// Shutdown ends every open SSE stream and refuses new ones. Register it with
// http.Server.RegisterOnShutdown, since Shutdown waits for open requests.
func (l *Live) Shutdown() { l.stopOnce.Do(func() { close(l.done) }) }

// Event is one broadcast event as stored and sent.
type Event struct {
	Seq     int64
	Project string
	Type    string // "change"; ephemeral events (Broadcast) have Seq 0
	Data    []byte // JSON object including "seq"
	// Semantic and Revision describe a "change" event as it was recorded;
	// they are not set on events read back from the log.
	Semantic bool
	Revision int64
}

// changeEvent is the JSON data of a "change" event. Ops carry the arguments
// as the model stored them (generated IDs filled in), so a client can apply
// the event without refetching; ArgsOmitted says the arguments were too big
// to keep and the client should refetch the snapshot instead.
type changeEvent struct {
	Seq         int64        `json:"seq"`
	Project     string       `json:"project"`
	ChangeID    string       `json:"changeId"`
	Revision    int64        `json:"revision"`
	Semantic    bool         `json:"semantic"`
	Actor       model.Actor  `json:"actor"`
	Rationale   string       `json:"rationale,omitempty"`
	CreatedAt   string       `json:"createdAt"`
	Ops         []changeEvOp `json:"ops"`
	ArgsOmitted bool         `json:"argsOmitted,omitempty"`
}

type changeEvOp struct {
	ID     int64           `json:"id"`
	Owner  string          `json:"owner,omitempty"`
	Type   string          `json:"type"`
	Target string          `json:"target,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
}

// maxEventArgs bounds the operation arguments kept in one event; ink strokes
// can be large and the model's op log already holds them.
const maxEventArgs = 64 << 10

// opPayload is the part of the model's op payload the event needs.
type opPayload struct {
	Args      json.RawMessage `json:"args"`
	Target    string          `json:"target"`
	Rationale string          `json:"rationale"`
	Owner     string          `json:"owner"`
}

// Applied is the outcome of Live.Apply.
type Applied struct {
	model.Result
	// Seq is the event sequence of the change, 0 when unknown.
	Seq int64
	// Pending is true when the model committed the change but the event log
	// has not recorded it yet. A background loop keeps retrying, and so does
	// any retry of the change with the same idempotency key; once recorded,
	// the change is published and its Seq is returned.
	Pending bool
}

// Apply applies the change in the model, records it as an event and
// publishes it. The model is the truth: when recording fails after the model
// committed, the result is still returned with Pending set, the project is
// marked behind, and the event log is repaired by a retry loop with backoff.
// A replay (same idempotency key) runs the same catch-up, so a retry repairs
// the log too.
func (l *Live) Apply(ctx context.Context, ch model.Change) (Applied, error) {
	// Writes wait while a destructive draft apply holds the gate (PauseWrites),
	// but never longer than the write wait: a stalled apply must not hang the
	// canvas.
	wait, cancel := context.WithTimeout(ctx, l.writeWait)
	err := l.gate.enter(wait)
	cancel()
	if err != nil {
		if ctx.Err() != nil {
			return Applied{}, ctx.Err()
		}
		return Applied{}, ErrWritesPaused
	}
	defer l.gate.leave()
	l.mu.Lock()
	defer l.mu.Unlock()
	res, err := l.m.Apply(ctx, ch)
	if err != nil {
		return Applied{Result: res}, err
	}
	out := Applied{Result: res}
	// The request may be cancelled now; the change is committed regardless.
	ctx = context.WithoutCancel(ctx)
	_, serr := l.syncLocked(ctx, ch.ProjectID)
	if serr != nil {
		l.log.Error("record event", "project", ch.ProjectID, "err", serr)
	}
	seq, found, ferr := l.seqOfChange(ctx, ch.ProjectID, res.ChangeID)
	switch {
	case found:
		out.Seq = seq
	case serr != nil || ferr != nil:
		out.Pending = true
	}
	return out, nil
}

// seqOfChange finds the event of a change.
func (l *Live) seqOfChange(ctx context.Context, project, changeID string) (seq int64, found bool, err error) {
	err = l.db.QueryRowContext(ctx, `SELECT seq FROM event WHERE project = ? AND json_extract(data, '$.changeId') = ?`,
		project, changeID).Scan(&seq)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	return seq, err == nil, err
}

// Recover turns ops that the model holds but the event log never saw into
// events, for the projects it already tracks and the ones named. Call it at
// start-up. It is idempotent.
func (l *Live) Recover(ctx context.Context, projects ...string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	rows, err := l.db.QueryContext(ctx, `SELECT project FROM cursor`)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	var all []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			rows.Close()
			return err
		}
		seen[p] = true
		all = append(all, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, p := range projects {
		if !seen[p] {
			seen[p] = true
			all = append(all, p)
		}
	}
	for _, p := range all {
		if _, err := l.syncLocked(ctx, p); err != nil {
			return err
		}
	}
	return nil
}

// Seq returns the sequence of the latest event.
func (l *Live) Seq() int64 {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.seq
}

// syncLocked is syncOnce plus the repair bookkeeping: a failure marks the
// project behind and starts its retry loop, a success clears the mark. The
// caller holds l.mu for writing.
func (l *Live) syncLocked(ctx context.Context, project string) ([]Event, error) {
	evs, err := l.syncOnce(ctx, project)
	if err == nil {
		delete(l.behind, project)
		return evs, nil
	}
	l.behind[project] = true
	if !l.healing[project] {
		l.healing[project] = true
		l.heals.Add(1)
		go l.heal(project)
	}
	return evs, err
}

// heal retries syncOnce with doubling backoff until the event log has caught
// up with the model or the Live shuts down.
func (l *Live) heal(project string) {
	defer l.heals.Done()
	delay := l.healBackoff
	for {
		t := time.NewTimer(delay)
		select {
		case <-l.done:
			t.Stop()
			return
		case <-t.C:
		}
		l.mu.Lock()
		_, err := l.syncOnce(context.Background(), project)
		if err == nil {
			delete(l.behind, project)
			delete(l.healing, project)
			l.mu.Unlock()
			return
		}
		l.mu.Unlock()
		l.log.Warn("event log still behind", "project", project, "err", err)
		delay = min(delay*2, 5*time.Second)
	}
}

// syncOnce reads the project's ops after its cursor, records one event per
// change and publishes them. The caller holds l.mu for writing.
func (l *Live) syncOnce(ctx context.Context, project string) ([]Event, error) {
	var lastOp, rev int64
	err := l.db.QueryRowContext(ctx, `SELECT last_op, revision FROM cursor WHERE project = ?`, project).Scan(&lastOp, &rev)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var out []Event
	limit := 512
	for {
		recs, err := l.m.Timeline(ctx, project, lastOp, limit)
		if err != nil {
			return out, err
		}
		complete := len(recs) < limit
		groups := groupByChange(recs)
		if !complete {
			// The last change may continue on the next page.
			if len(groups) == 1 {
				limit *= 2
				continue
			}
			groups = groups[:len(groups)-1]
		}
		for _, g := range groups {
			ev, err := l.record(ctx, project, g, rev)
			if err != nil {
				return out, err
			}
			lastOp, rev = g[len(g)-1].ID, g[0].ResultRevision
			out = append(out, ev)
			l.publishLocked(ev)
		}
		if complete {
			return out, nil
		}
	}
}

func groupByChange(recs []model.OpRecord) [][]model.OpRecord {
	var out [][]model.OpRecord
	for _, r := range recs {
		if n := len(out); n > 0 && out[n-1][0].ChangeID == r.ChangeID {
			out[n-1] = append(out[n-1], r)
			continue
		}
		out = append(out, []model.OpRecord{r})
	}
	return out
}

// record stores the event for one change and advances the project cursor in
// one transaction.
func (l *Live) record(ctx context.Context, project string, g []model.OpRecord, prevRev int64) (Event, error) {
	if l.recordFault != nil {
		if err := l.recordFault(); err != nil {
			return Event{}, err
		}
	}
	first := g[0]
	ce := changeEvent{
		Project: project, ChangeID: first.ChangeID, Revision: first.ResultRevision,
		Semantic: first.ResultRevision > prevRev, Actor: first.Actor, CreatedAt: first.CreatedAt,
		Ops: make([]changeEvOp, 0, len(g)),
	}
	size := 0
	for _, r := range g {
		var p opPayload
		if err := json.Unmarshal(r.Payload, &p); err != nil {
			return Event{}, fmt.Errorf("api: op %d payload: %w", r.ID, err)
		}
		if ce.Rationale == "" {
			ce.Rationale = p.Rationale
		}
		size += len(p.Args)
		ce.Ops = append(ce.Ops, changeEvOp{ID: r.ID, Owner: p.Owner, Type: r.Type, Target: p.Target, Args: p.Args})
	}
	if size > maxEventArgs {
		ce.ArgsOmitted = true
		for i := range ce.Ops {
			ce.Ops[i].Args = nil
		}
	}

	tx, err := l.db.BeginTx(ctx, nil)
	if err != nil {
		return Event{}, err
	}
	defer tx.Rollback()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	r, err := tx.ExecContext(ctx, `INSERT INTO event (project, type, data, created_at) VALUES (?, 'change', '{}', ?)`, project, now)
	if err != nil {
		return Event{}, err
	}
	ce.Seq, err = r.LastInsertId()
	if err != nil {
		return Event{}, err
	}
	data, err := json.Marshal(ce)
	if err != nil {
		return Event{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE event SET data = ? WHERE seq = ?`, string(data), ce.Seq); err != nil {
		return Event{}, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO cursor (project, last_op, revision) VALUES (?, ?, ?)
		ON CONFLICT(project) DO UPDATE SET last_op = excluded.last_op, revision = excluded.revision`,
		project, g[len(g)-1].ID, first.ResultRevision); err != nil {
		return Event{}, err
	}
	if cut := ce.Seq - l.retention; cut > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM event WHERE seq <= ?`, cut); err != nil {
			return Event{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('pruned', ?)
			ON CONFLICT(key) DO UPDATE SET value = MAX(value, excluded.value)`, cut); err != nil {
			return Event{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Event{}, err
	}
	l.seq = ce.Seq
	return Event{Seq: ce.Seq, Project: project, Type: "change", Data: data, Semantic: ce.Semantic, Revision: ce.Revision}, nil
}

// subscriber is one SSE client. ch is closed when the client is dropped for
// being too slow.
type subscriber struct {
	project string
	ch      chan Event
}

// publishLocked hands the event to every subscriber of its project without
// ever blocking: a subscriber whose queue is full is dropped and must
// reconnect with Last-Event-ID.
func (l *Live) publishLocked(ev Event) {
	if ev.Semantic && l.onSemantic != nil {
		l.onSemantic(ev.Project, ev.Revision)
	}
	for s := range l.subs {
		if s.project != ev.Project {
			continue
		}
		select {
		case s.ch <- ev:
		default:
			delete(l.subs, s)
			close(s.ch)
		}
	}
}

// SetOnSemanticChange registers fn to run for every recorded change that moved
// the semantic revision (layout, ink and note changes do not). fn runs while
// Live holds its lock, so it must return at once, for example by signalling a
// channel.
func (l *Live) SetOnSemanticChange(fn func(project string, revision int64)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.onSemantic = fn
}

// Broadcast sends an ephemeral event to the project's SSE clients. It is not
// stored and has no sequence number, so it never moves Last-Event-ID; a client
// that missed it asks for the state again (for example GET plan).
func (l *Live) Broadcast(project, typ string, data []byte) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.publishLocked(Event{Project: project, Type: typ, Data: data})
}

// subscribe registers a subscriber and returns it with the current sequence,
// atomically: every event after the returned sequence arrives on the channel
// or is already in the log.
func (l *Live) subscribe(project string) (*subscriber, int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	s := &subscriber{project: project, ch: make(chan Event, l.subBuffer)}
	l.subs[s] = struct{}{}
	return s, l.seq
}

func (l *Live) unsubscribe(s *subscriber) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if _, ok := l.subs[s]; ok {
		delete(l.subs, s)
		close(s.ch)
	}
}

// backlog returns the project's events with a sequence in (after, upTo], or
// resync=true when events after `after` are no longer available (pruned) or
// `after` is ahead of the log (the log was replaced).
func (l *Live) backlog(ctx context.Context, project string, after, upTo int64) (evs []Event, resync bool, err error) {
	// Pruning happens inside record, under the write lock. Holding the read
	// lock makes the prune check and the query one atomic read.
	l.mu.RLock()
	defer l.mu.RUnlock()
	var pruned int64
	err = l.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT value FROM meta WHERE key = 'pruned'), 0)`).Scan(&pruned)
	if err != nil {
		return nil, false, err
	}
	if after < pruned || after > upTo {
		return nil, true, nil
	}
	if l.backlogHook != nil {
		l.backlogHook() // tests widen the window between check and query
	}
	rows, err := l.db.QueryContext(ctx, `SELECT seq, type, data FROM event WHERE project = ? AND seq > ? AND seq <= ? ORDER BY seq`, project, after, upTo)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	for rows.Next() {
		ev := Event{Project: project}
		var data string
		if err := rows.Scan(&ev.Seq, &ev.Type, &data); err != nil {
			return nil, false, err
		}
		ev.Data = []byte(data)
		evs = append(evs, ev)
	}
	return evs, false, rows.Err()
}
