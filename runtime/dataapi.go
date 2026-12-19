// Package runtime holds the in-process pieces that serve a running system:
// today the Data API, later users, logic, code nodes and the egress proxy.
// It consumes compiled resources only (compile.ResourceGraph) and never
// imports model or llm.
//
// # Data API
//
// DataAPI is the table REST API with edge enforcement (docs/block-catalog-and-
// model.md section 4: edges are permissions). Every request is checked against
// the access.policy resources of the applied graph: the caller must be a
// consumer with an edge, the table must be in that edge's scope, and the HTTP
// method must be within the edge's mode.
//
// Trust boundary: the environment and the consumer come from request headers
// (HeaderEnvironment, HeaderConsumer). They are trustworthy only because the
// embedded Caddy sets them on every route that forwards here and overwrites any
// client-supplied value (reconcile/caddy: reverse_proxy header "set"). This
// handler must never be reachable except through those routes: do not mount it
// on the schematic UI/API listener. M2.6 wiring owes two things: Caddy must
// stamp HeaderConsumer (the node ID of the frontend or logic block the route
// belongs to; reconcile/caddy stamps only the environment and a route key
// today, so until then every request is denied for want of an edge, which
// fails closed), and the handler is mounted with http.StripPrefix so that
// paths are /tables/{table}[/{id}].
//
// Scope (docs/prototype-plan.md M2.3, M5.1): a DataAPI serves one environment.
// Handler is the draft's; HandlerFor("prod", ...) is the prod's. A request that
// names the other environment gets 403.
//
// # Table rules (M4.1)
//
// Each table has a read and a write rule, applied after the edge check:
//
//	public         no session needed
//	authenticated  any signed-in user of the consumer's users block
//	owner          a signed-in user, limited to the rows they own
//	logic-only     only a logic block's in-process call (step.call, code
//	               nodes), through its edge; never over HTTP
//	none, deny     never reachable (also anything unknown)
//	(empty)        the edge is the only gate, as before M4.1
//
// A logic call is known by its request context (runtime/internal/caller),
// which only the logic executor sets and no HTTP request can carry. Such a
// call's consumer is the logic block in the context, not the header.
//
// A rule that needs a user requires an identity edge from the consumer to a
// users block (Policy.Users; 403 without one, whatever cookie is sent) and a
// valid session (401 without one). Sessions are resolved by the Sessions set
// with SetSessions; without it those rules deny.
//
// The owner column of a table is the first TEXT column, in schema order, whose
// model ref is "users.user" of the caller's users block (Column.UserRef). An
// owner rule on a table with no such column denies (403). Under an owner rule:
// reads and lists only see rows whose owner column equals the user's ID; get,
// patch and delete of another user's row are 404; a created row is stamped
// with the user's ID; a body that names a different owner is 403. A write
// returns the row only if the read rule would let this caller read it: under
// an owner read rule that means the write must be owner-scoped too.
//
// State-changing requests must be same-origin (auth.SameOrigin): a session
// cookie alone does not let another site write. The cookie itself is issued
// and checked by runtime/auth.
package runtime

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/runtime/auth"
	incall "github.com/lawzava/schematic/runtime/internal/caller"
)

// Header names. HeaderEnvironment equals reconcile/caddy.HeaderEnvironment
// (checked by a test); HeaderConsumer is new and must be added to Caddy's Data
// API routes by M2.6.
const (
	HeaderEnvironment = "X-Schematic-Environment"
	HeaderConsumer    = "X-Schematic-Consumer"
)

const (
	// DefaultLimit and MaxLimit bound a collection read.
	DefaultLimit = 100
	MaxLimit     = 500

	// rowidField is the reserved response field and path key of a table
	// without a primary key.
	rowidField = "_rowid"

	maxBody   = 1 << 20
	maxWheres = 8
)

// Policy is one access.policy resource: one edge from a consumer to a data
// block, with the table IDs and mode it grants.
type Policy struct {
	Consumer string
	Data     string
	Tables   []string // table IDs
	Mode     string   // read, write, readwrite
	// Users is the users block the consumer is connected to by an identity
	// edge; empty when it has none, which denies every user-dependent rule.
	Users string
}

// Column is a column of a compiled sqlite.table. Type is the SQLite type from
// the compiler: TEXT, INTEGER, REAL or BLOB.
type Column struct {
	Name     string
	Type     string
	Nullable bool
	Primary  bool
	// UserRef is the users block this column references (model ref
	// "users.user"); empty for any other column. A TEXT column with a UserRef
	// is the table's owner column for that users block.
	UserRef string
}

// Sessions resolves the signed-in user of a request against a users block. It
// returns the user ID. *auth.Service is the implementation.
type Sessions interface {
	Session(env, usersID, consumer string, r *http.Request) (userID string, ok bool)
}

// Table is a compiled sqlite.table. Data is the owning data block's node ID
// (the resource owner), which an access.policy names.
type Table struct {
	Data    string
	ID      string
	Name    string
	Columns []Column
	// Read and Write are the table's access rules (owner, authenticated,
	// public, logic-only, or empty).
	Read, Write string
}

// Opener returns the app database of an environment. The caller owns the
// lifetime of the returned handle; Handler never closes it. Files is the
// standard implementation.
type Opener func(env string) (*sql.DB, error)

// ParseGraph extracts the Data API's view from a compiled resource graph.
func ParseGraph(g compile.ResourceGraph) ([]Policy, []Table, error) {
	var policies []Policy
	var tables []Table
	// A table name or a stable table ID that two resources use (two data
	// blocks of a model from before the edit-time check, issue #126) is
	// served for neither: the SQLite plan fails both blocks, and everything
	// else still publishes. SQLite folds ASCII letters only, and so does
	// this.
	names, ids := map[string]int{}, map[string]int{}
	for _, r := range g.Resources {
		if r.Kind == "sqlite.table" {
			var s struct{ ID, Name string }
			_ = json.Unmarshal(r.Spec, &s)
			names[asciiLower(s.Name)]++
			ids[s.ID]++
		}
	}
	for _, r := range g.Resources {
		switch r.Kind {
		case "access.policy":
			var s struct {
				Consumer string   `json:"consumer"`
				Data     string   `json:"data"`
				Tables   []string `json:"tables"`
				Mode     string   `json:"mode"`
				Users    string   `json:"users"`
			}
			if err := json.Unmarshal(r.Spec, &s); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", r.Key, err)
			}
			if s.Consumer == "" || s.Data == "" {
				return nil, nil, fmt.Errorf("%s: policy needs a consumer and a data block", r.Key)
			}
			policies = append(policies, Policy{Consumer: s.Consumer, Data: s.Data, Tables: s.Tables, Mode: s.Mode, Users: s.Users})
		case "sqlite.table":
			var s struct {
				ID      string `json:"id"`
				Name    string `json:"name"`
				Columns []struct {
					Name     string `json:"name"`
					Type     string `json:"type"`
					Nullable bool   `json:"nullable"`
					Primary  bool   `json:"primary"`
					// Ref is an object once compiled; {"nodeId": ...} names a
					// users block (other refs carry tableId and columnId).
					Ref *struct {
						NodeID string `json:"nodeId"`
					} `json:"ref"`
				} `json:"columns"`
				Access struct {
					Read  string `json:"read"`
					Write string `json:"write"`
				} `json:"access"`
			}
			if err := json.Unmarshal(r.Spec, &s); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", r.Key, err)
			}
			if s.ID == "" || s.Name == "" || len(s.Columns) == 0 {
				return nil, nil, fmt.Errorf("%s: table needs an ID, a name and columns", r.Key)
			}
			if names[asciiLower(s.Name)] > 1 || ids[s.ID] > 1 {
				continue
			}
			t := Table{Data: r.Owner, ID: s.ID, Name: s.Name, Read: s.Access.Read, Write: s.Access.Write}
			for _, c := range s.Columns {
				switch c.Type {
				case "TEXT", "INTEGER", "REAL", "BLOB":
				default:
					return nil, nil, fmt.Errorf("%s: unsupported column type %q", r.Key, c.Type)
				}
				col := Column{Name: c.Name, Type: c.Type, Nullable: c.Nullable, Primary: c.Primary}
				if c.Ref != nil {
					col.UserRef = c.Ref.NodeID
				}
				t.Columns = append(t.Columns, col)
			}
			tables = append(tables, t)
		}
	}
	return policies, tables, nil
}

// DataAPI is the Data API http.Handler. Build one with Handler; replace its
// scope with Swap whenever a new resource graph is applied.
type DataAPI struct {
	// env is the one environment this API serves ("draft" or "prod"); a
	// request that names another is refused.
	env      string
	open     Opener
	state    atomic.Pointer[state]
	sessions atomic.Pointer[Sessions]
	// gate pauses every request for a draft data refresh (see Pause).
	gate gate
}

// SetSessions sets how user-dependent rules find the signed-in user. Without
// it (or with nil) every owner and authenticated rule denies.
func (d *DataAPI) SetSessions(s Sessions) {
	if s == nil {
		d.sessions.Store(nil)
		return
	}
	d.sessions.Store(&s)
}

// state is immutable once published. A request loads it once, so a Swap never
// changes the rules halfway through a request.
type state struct {
	consumers map[string][]Policy
	tables    map[string]*tableInfo // by exact table name
}

type tableInfo struct {
	Table
	cols map[string]Column
	pk   *Column // nil: addressed by rowid
}

var _ http.Handler = (*DataAPI)(nil)

// Handler returns a Data API over the given scope. The opener is called per
// request; it should return a shared, long-lived handle (see Files).
func Handler(policies []Policy, tables []Table, open Opener) *DataAPI {
	return HandlerFor("draft", policies, tables, open)
}

// HandlerFor is Handler for another environment: "draft" or "prod" (M5.1).
// Each environment has its own DataAPI, so its scope, its sessions and its
// database file never mix with the other's.
func HandlerFor(env string, policies []Policy, tables []Table, open Opener) *DataAPI {
	d := &DataAPI{env: env, open: open}
	d.Swap(policies, tables)
	return d
}

// Swap atomically replaces the policies and tables. It is safe to call
// concurrently with requests.
func (d *DataAPI) Swap(policies []Policy, tables []Table) {
	s := &state{consumers: map[string][]Policy{}, tables: map[string]*tableInfo{}}
	// The state owns copies of everything: callers may reuse or mutate their
	// slices after Swap without changing authorization or racing a request.
	for _, p := range policies {
		p.Tables = slices.Clone(p.Tables)
		s.consumers[p.Consumer] = append(s.consumers[p.Consumer], p)
	}
	ambiguous := map[string]bool{}
	for _, t := range tables {
		t.Columns = slices.Clone(t.Columns)
		if t.Name == "" || len(t.Columns) == 0 {
			continue
		}
		if _, dup := s.tables[t.Name]; dup {
			ambiguous[t.Name] = true
			continue
		}
		ti := &tableInfo{Table: t, cols: map[string]Column{}}
		for i, c := range t.Columns {
			ti.cols[c.Name] = c
			if c.Primary && ti.pk == nil {
				ti.pk = &t.Columns[i]
			}
		}
		s.tables[t.Name] = ti
	}
	// Two data blocks claiming one name cannot be told apart in a URL: fail closed.
	for name := range ambiguous {
		delete(s.tables, name)
	}
	d.state.Store(s)
}

type op int

const (
	opRead op = iota
	opWrite
)

func (o op) String() string {
	if o == opRead {
		return "read"
	}
	return "write"
}

type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func fail(status int, format string, args ...any) *apiError {
	return &apiError{status, fmt.Sprintf(format, args...)}
}

func (d *DataAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	leave := d.admit(w, r)
	if leave == nil {
		return
	}
	defer leave()
	w.Header().Set("Cache-Control", "no-store")
	status, body := d.serve(w, r)
	switch v := body.(type) {
	case nil:
		w.WriteHeader(status)
	case *apiError:
		writeJSON(w, v.status, map[string]string{"error": v.msg})
	default:
		writeJSON(w, status, v)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		status, b = http.StatusInternalServerError, []byte(`{"error":"response could not be encoded"}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

// serve returns the status and a body: nil (no body), *apiError, or a value to
// encode as JSON.
func (d *DataAPI) serve(w http.ResponseWriter, r *http.Request) (int, any) {
	st := d.state.Load()
	if env := r.Header.Get(HeaderEnvironment); env != d.env {
		return 0, fail(http.StatusForbidden, "this Data API serves the %s environment only (environment %q)", d.env, env)
	}
	consumer := r.Header.Get(HeaderConsumer)
	// An in-process call of the logic executor names its logic block in the
	// request context (runtime/internal/caller), which no HTTP client can
	// set. It is the consumer then; the header does not count.
	logic, fromLogic := incall.Logic(r.Context())
	if fromLogic {
		consumer = logic
	}
	policies := st.consumers[consumer]
	if consumer == "" || len(policies) == 0 {
		return 0, fail(http.StatusForbidden, "no edge connects this caller to a data block; add a data-api edge to grant access")
	}
	// Split the escaped path, then unescape each segment, so a key containing
	// "/" (sent as %2F) is one segment rather than a path separator.
	rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/tables/")
	if !ok || rest == "" {
		return 0, fail(http.StatusNotFound, "unknown path; use /tables/{table}[/{id}]")
	}
	segments := strings.Split(rest, "/")
	if len(segments) > 2 || segments[0] == "" || (len(segments) == 2 && segments[1] == "") {
		return 0, fail(http.StatusNotFound, "unknown path; use /tables/{table}[/{id}]")
	}
	name, id, hasID := "", "", len(segments) == 2
	var err error
	if name, err = url.PathUnescape(segments[0]); err != nil {
		return 0, fail(http.StatusBadRequest, "malformed escape in the path")
	}
	if hasID {
		if id, err = url.PathUnescape(segments[1]); err != nil {
			return 0, fail(http.StatusBadRequest, "malformed escape in the path")
		}
	}
	var want op
	switch r.Method {
	case http.MethodGet:
		want = opRead
	case http.MethodPost:
		want = opWrite
		if hasID {
			return 0, fail(http.StatusNotFound, "POST goes to /tables/{table}")
		}
	case http.MethodPatch, http.MethodDelete:
		want = opWrite
		if !hasID {
			return 0, fail(http.StatusNotFound, "%s goes to /tables/{table}/{id}", r.Method)
		}
	default:
		w.Header().Set("Allow", "GET, POST, PATCH, DELETE")
		return 0, fail(http.StatusMethodNotAllowed, "method not allowed")
	}
	t := st.tables[name]
	if t == nil {
		return 0, fail(http.StatusNotFound, "unknown table")
	}
	granted, canRead, canWrite := false, false, false
	users := ""
	for _, p := range policies {
		if p.Data != t.Data || !contains(p.Tables, t.ID) {
			continue
		}
		granted = true
		if users == "" {
			users = p.Users
		}
		canRead = canRead || p.Mode == "read" || p.Mode == "readwrite"
		canWrite = canWrite || p.Mode == "write" || p.Mode == "readwrite"
	}
	if !granted {
		return 0, fail(http.StatusForbidden, "table %q is not granted by any edge of this caller", t.Name)
	}
	if (want == opRead && !canRead) || (want == opWrite && !canWrite) {
		return 0, fail(http.StatusForbidden, "the edge to table %q does not grant %s mode", t.Name, want)
	}
	// A browser must not be able to make another site change data with the
	// signed-in user's cookie.
	if want == opWrite && !auth.SameOrigin(r) {
		return 0, fail(http.StatusForbidden, "cross-site request refused")
	}
	rule := t.Read
	if want == opWrite {
		rule = t.Write
	}
	who := &caller{d: d, r: r, users: users, logic: fromLogic}
	sc, apiErr := who.scope(t, rule, want)
	if apiErr != nil {
		return 0, apiErr
	}
	// A write may send the row back only to a caller that could GET it: the
	// edge must grant read and the table's read rule must allow it too. Under
	// an owner read rule the row must also be the caller's own, so the write
	// has to be owner-scoped as well.
	if want == opWrite && canRead {
		rsc, rerr := who.scope(t, t.Read, opRead)
		canRead = rerr == nil && (rsc.ownerCol == "" || rsc == sc)
	}

	db, err := d.open(d.env)
	if err != nil || db == nil {
		return 0, fail(http.StatusServiceUnavailable, "the %s database is not available yet", d.env)
	}
	q := query{ctx: r.Context(), db: db, t: t, ownerCol: sc.ownerCol, ownerVal: sc.ownerVal}
	var (
		status int
		body   any
	)
	switch r.Method {
	case http.MethodGet:
		if hasID {
			status, body, err = q.get(id)
		} else {
			status, body, err = q.list(r)
		}
	case http.MethodPost:
		status, body, err = q.create(w, r, canRead)
	case http.MethodPatch:
		status, body, err = q.update(w, r, id, canRead)
	case http.MethodDelete:
		status, body, err = q.remove(id)
	}
	if err != nil {
		return 0, mapError(err)
	}
	return status, body
}

// scope is what a table rule leaves of a request: when ownerCol is set, the
// request sees and writes only rows whose ownerCol equals ownerVal.
type scope struct{ ownerCol, ownerVal string }

// caller resolves the signed-in user of one request, at most once.
type caller struct {
	d     *DataAPI
	r     *http.Request
	users string // the users block of the consumer's identity edge, or ""
	// logic is set for an in-process call of a logic block (see serve).
	logic bool
	done  bool
	uid   string
	ok    bool
}

func (c *caller) user() (string, bool) {
	if !c.done {
		c.done = true
		if s := c.d.sessions.Load(); s != nil && *s != nil {
			c.uid, c.ok = (*s).Session(c.d.env, c.users, c.r.Header.Get(HeaderConsumer), c.r)
		}
	}
	return c.uid, c.ok
}

// scope applies a table access rule to the caller (docs/prototype-plan.md
// M4.1):
//
//   - "" (no rule) and public: the data-api edge is the only gate.
//   - authenticated: any signed-in user of the consumer's users block.
//   - owner: a signed-in user, limited to rows whose owner column (the first
//     TEXT column that references that users block) equals the user's ID.
//   - logic-only: only an in-process call of a logic block (c.logic), through
//     that block's edge, which serve has already checked. Never over HTTP.
//   - none, deny and unknown values: never reachable.
//
// A user-dependent rule needs an identity edge from the consumer to a users
// block (403 without one) and a valid session (401 without one).
func (c *caller) scope(t *tableInfo, rule string, want op) (scope, *apiError) {
	switch rule {
	case "", "public":
		return scope{}, nil
	case "logic-only":
		if c.logic {
			return scope{}, nil
		}
		return scope{}, fail(http.StatusForbidden, "table %q has %s access rule %q, which does not allow Data API %s", t.Name, want, rule, want)
	case "authenticated", "owner":
	default:
		return scope{}, fail(http.StatusForbidden, "table %q has %s access rule %q, which does not allow Data API %s", t.Name, want, rule, want)
	}
	if c.users == "" {
		return scope{}, fail(http.StatusForbidden, "table %q has %s access rule %q, which needs a signed-in user; connect this caller to a users block with an identity edge", t.Name, want, rule)
	}
	if s := c.d.sessions.Load(); s == nil || *s == nil {
		return scope{}, fail(http.StatusForbidden, "table %q has %s access rule %q, but user sessions are not available", t.Name, want, rule)
	}
	uid, ok := c.user()
	if !ok {
		return scope{}, fail(http.StatusUnauthorized, "sign in to %s table %q (access rule %q)", want, t.Name, rule)
	}
	if rule == "authenticated" {
		return scope{}, nil
	}
	col := t.ownerColumn(c.users)
	if col == "" {
		return scope{}, fail(http.StatusForbidden, "table %q has %s access rule \"owner\" but no text column references the users block of this caller; add a column with ref users.user", t.Name, want)
	}
	return scope{ownerCol: col, ownerVal: uid}, nil
}

// ownerColumn is the column that names a row's owner: the first TEXT column,
// in schema order, whose ref is the users block (a column "ref: users.user" in
// the model). Empty when there is none.
func (t *tableInfo) ownerColumn(users string) string {
	for _, c := range t.Columns {
		if c.UserRef == users && c.Type == "TEXT" {
			return c.Name
		}
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func mapError(err error) *apiError {
	var ae *apiError
	if errors.As(err, &ae) {
		return ae
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return fail(http.StatusRequestEntityTooLarge, "request body is larger than %d bytes", maxBody)
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "constraint failed"):
		return fail(http.StatusBadRequest, "constraint violation: a required value is missing, not unique, or points to a missing row")
	case strings.Contains(msg, "no such table"), strings.Contains(msg, "no such column"):
		return fail(http.StatusServiceUnavailable, "the draft schema is not applied yet")
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return fail(http.StatusServiceUnavailable, "request canceled")
	}
	return fail(http.StatusInternalServerError, "data store error")
}

// query runs statements for one table. Identifiers in SQL come only from the
// compiled table spec, quoted; request text is only ever a bound parameter.
type query struct {
	ctx context.Context
	db  *sql.DB
	t   *tableInfo
	// ownerCol, when set, limits every statement to rows whose column equals
	// ownerVal (the owner rule).
	ownerCol, ownerVal string
}

// ownerAnd returns " AND <owner column> = ?" and its argument, or nothing.
func (q query) ownerAnd() (string, []any) {
	if q.ownerCol == "" {
		return "", nil
	}
	return " AND " + quote(q.ownerCol) + " = ?", []any{q.ownerVal}
}

// ownerBody applies the owner rule to a write body: a new row is stamped with
// the caller, and no write may name another owner.
func (q query) ownerBody(body map[string]any, stamp bool) error {
	if q.ownerCol == "" {
		return nil
	}
	v, present := body[q.ownerCol]
	if !present {
		if stamp {
			body[q.ownerCol] = q.ownerVal
		}
		return nil
	}
	if s, ok := v.(string); !ok || s != q.ownerVal {
		return fail(http.StatusForbidden, "rows belong to the signed-in user; %q cannot name another user", q.ownerCol)
	}
	return nil
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// keyName and keyExpr describe the row key: the primary key column, or rowid.
func (q query) keyName() string {
	if q.t.pk != nil {
		return q.t.pk.Name
	}
	return rowidField
}

func (q query) keyExpr() string {
	if q.t.pk != nil {
		return quote(q.t.pk.Name)
	}
	return "rowid"
}

func (q query) keyColumn() Column {
	if q.t.pk != nil {
		return *q.t.pk
	}
	return Column{Name: "rowid", Type: "INTEGER"}
}

// selectList is every column, then rowid when the table has no primary key.
func (q query) selectList() string {
	parts := make([]string, 0, len(q.t.Columns)+1)
	for _, c := range q.t.Columns {
		parts = append(parts, quote(c.Name))
	}
	if q.t.pk == nil {
		parts = append(parts, "rowid")
	}
	return strings.Join(parts, ", ")
}

type row = map[string]any

// scan reads one result row of selectList into a JSON row and its key.
func (q query) scan(rows *sql.Rows) (row, any, error) {
	n := len(q.t.Columns)
	if q.t.pk == nil {
		n++
	}
	vals := make([]any, n)
	ptrs := make([]any, n)
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	if err := rows.Scan(ptrs...); err != nil {
		return nil, nil, err
	}
	out := make(row, len(q.t.Columns))
	for i, c := range q.t.Columns {
		out[c.Name] = jsonValue(c.Type, vals[i])
	}
	var key any
	if q.t.pk != nil {
		key = out[q.t.pk.Name]
	} else {
		key = jsonValue("INTEGER", vals[n-1])
		// Without a primary key the rowid is the row's address. A real column
		// of the same name wins; such a row can only be listed.
		if _, clash := q.t.cols[rowidField]; !clash {
			out[rowidField] = key
		}
	}
	return out, key, nil
}

func jsonValue(typ string, v any) any {
	switch v := v.(type) {
	case nil:
		return nil
	case []byte:
		if typ == "BLOB" {
			return v // encoded as base64
		}
		return string(v)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		return v
	case int64:
		if typ == "REAL" {
			return float64(v)
		}
		return v
	case string:
		if typ == "BLOB" {
			return []byte(v)
		}
		return v
	}
	return v
}

// param converts text (a key, cursor or filter value) to the column's type.
func param(c Column, s string) (any, error) {
	switch c.Type {
	case "TEXT":
		return s, nil
	case "INTEGER":
		v, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return nil, fail(http.StatusBadRequest, "%q needs an integer value", c.Name)
		}
		return v, nil
	case "REAL":
		v, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fail(http.StatusBadRequest, "%q needs a number", c.Name)
		}
		return v, nil
	case "BLOB":
		v, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			return nil, fail(http.StatusBadRequest, "%q needs base64 text", c.Name)
		}
		return v, nil
	}
	return nil, fail(http.StatusInternalServerError, "data store error")
}

// bodyValue converts a decoded JSON value to a bound argument for the column.
func bodyValue(c Column, v any) (any, error) {
	if v == nil {
		if !c.Nullable {
			return nil, fail(http.StatusBadRequest, "%q cannot be null", c.Name)
		}
		return nil, nil
	}
	bad := func(want string) error { return fail(http.StatusBadRequest, "%q needs %s", c.Name, want) }
	switch c.Type {
	case "TEXT":
		if s, ok := v.(string); ok {
			return s, nil
		}
		return nil, bad("a string")
	case "INTEGER":
		switch v := v.(type) {
		case json.Number:
			i, err := strconv.ParseInt(v.String(), 10, 64)
			if err != nil {
				return nil, bad("an integer")
			}
			return i, nil
		case bool:
			if v {
				return int64(1), nil
			}
			return int64(0), nil
		}
		return nil, bad("an integer")
	case "REAL":
		if n, ok := v.(json.Number); ok {
			f, err := strconv.ParseFloat(n.String(), 64)
			if err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f, nil
			}
		}
		return nil, bad("a number")
	case "BLOB":
		if s, ok := v.(string); ok {
			b, err := base64.StdEncoding.DecodeString(s)
			if err != nil {
				return nil, bad("base64 text")
			}
			return b, nil
		}
		return nil, bad("base64 text")
	}
	return nil, fail(http.StatusInternalServerError, "data store error")
}

func (q query) rowKey(id string) (any, error) {
	k, err := param(q.keyColumn(), id)
	if err != nil {
		return nil, fail(http.StatusBadRequest, "the row id in the path does not fit the %s key", strings.ToLower(q.keyColumn().Type))
	}
	return k, nil
}

func (q query) get(id string) (int, any, error) {
	key, err := q.rowKey(id)
	if err != nil {
		return 0, nil, err
	}
	own, ownArgs := q.ownerAnd()
	rows, err := q.db.QueryContext(q.ctx, "SELECT "+q.selectList()+" FROM "+quote(q.t.Name)+" WHERE "+q.keyExpr()+" = ?"+own, append([]any{key}, ownArgs...)...)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		if err = rows.Err(); err != nil {
			return 0, nil, err
		}
		return 0, nil, fail(http.StatusNotFound, "no such row")
	}
	out, _, err := q.scan(rows)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusOK, out, nil
}

func (q query) list(r *http.Request) (int, any, error) {
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return 0, nil, fail(http.StatusBadRequest, "malformed query string")
	}
	return q.listParams(params)
}

func (q query) listParams(params url.Values) (int, any, error) {
	if v, ok := params["count"]; ok && (len(v) != 1 || (v[0] != "true" && v[0] != "false")) {
		return 0, nil, fail(http.StatusBadRequest, "count must be a single true or false")
	}
	count := params.Get("count") == "true"
	limit := DefaultLimit
	if v, ok := params["limit"]; !count && ok {
		n, err := strconv.Atoi(v[0])
		if err != nil || n < 1 || n > MaxLimit {
			return 0, nil, fail(http.StatusBadRequest, "limit must be an integer from 1 to %d", MaxLimit)
		}
		limit = n
	}
	var where []string
	var args []any
	if q.ownerCol != "" {
		where, args = append(where, quote(q.ownerCol)+" = ?"), append(args, q.ownerVal)
	}
	if v, ok := params["after"]; !count && ok {
		k, err := q.rowKey(v[0])
		if err != nil {
			return 0, nil, fail(http.StatusBadRequest, "after must be a row key of the table")
		}
		where, args = append(where, q.keyExpr()+" > ?"), append(args, k)
	}
	if len(params["where"]) > maxWheres {
		return 0, nil, fail(http.StatusBadRequest, "at most %d where filters", maxWheres)
	}
	for _, w := range params["where"] {
		col, rest, ok := strings.Cut(w, ":")
		opName, val, ok2 := strings.Cut(rest, ":")
		if !ok || !ok2 {
			return 0, nil, fail(http.StatusBadRequest, "where must be column:op:value")
		}
		c, known := q.t.cols[col]
		if !known {
			return 0, nil, fail(http.StatusBadRequest, "where names an unknown column")
		}
		var sqlOp string
		switch opName {
		case "eq":
			sqlOp = "="
		case "lt":
			sqlOp = "<"
		case "gt":
			sqlOp = ">"
		case "like":
			sqlOp = "LIKE"
			if c.Type != "TEXT" {
				return 0, nil, fail(http.StatusBadRequest, "like works on text columns only")
			}
		default:
			return 0, nil, fail(http.StatusBadRequest, "where op must be eq, lt, gt or like")
		}
		v, err := param(c, val)
		if err != nil {
			return 0, nil, err
		}
		where, args = append(where, quote(c.Name)+" "+sqlOp+" ?"), append(args, v)
	}
	from := " FROM " + quote(q.t.Name)
	if len(where) > 0 {
		from += " WHERE " + strings.Join(where, " AND ")
	}
	if count {
		var total int64
		if err := q.db.QueryRowContext(q.ctx, "SELECT COUNT(*)"+from, args...).Scan(&total); err != nil {
			return 0, nil, err
		}
		return http.StatusOK, map[string]any{"count": total}, nil
	}
	sqlText := "SELECT " + q.selectList() + from + " ORDER BY " + q.keyExpr() + " LIMIT ?"
	args = append(args, limit+1)
	rows, err := q.db.QueryContext(q.ctx, sqlText, args...)
	if err != nil {
		return 0, nil, err
	}
	defer rows.Close()
	out := []row{}
	var keys []any
	for rows.Next() {
		rw, key, err := q.scan(rows)
		if err != nil {
			return 0, nil, err
		}
		out, keys = append(out, rw), append(keys, key)
	}
	if err = rows.Err(); err != nil {
		return 0, nil, err
	}
	resp := map[string]any{"rows": out}
	if len(out) > limit {
		resp["rows"] = out[:limit]
		resp["next"] = keys[limit-1]
	}
	return http.StatusOK, resp, nil
}

// readBody decodes a JSON object whose keys are all known, writable columns.
func (q query) readBody(w http.ResponseWriter, r *http.Request) (map[string]any, error) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return nil, fail(http.StatusUnsupportedMediaType, "send Content-Type: application/json")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, err
		}
		return nil, fail(http.StatusBadRequest, "body must be one JSON object")
	}
	if _, err := dec.Token(); err != io.EOF {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, err
		}
		return nil, fail(http.StatusBadRequest, "body must be one JSON object")
	}
	if body == nil {
		return nil, fail(http.StatusBadRequest, "body must be one JSON object")
	}
	for k := range body {
		if _, ok := q.t.cols[k]; !ok {
			return nil, fail(http.StatusBadRequest, "unknown column %q", k)
		}
	}
	return body, nil
}

// assignments returns the columns present in body in schema order.
func (q query) assignments(body map[string]any) (cols []string, args []any, err error) {
	for _, c := range q.t.Columns {
		v, ok := body[c.Name]
		if !ok {
			continue
		}
		arg, err := bodyValue(c, v)
		if err != nil {
			return nil, nil, err
		}
		cols, args = append(cols, quote(c.Name)), append(args, arg)
	}
	return cols, args, nil
}

// returning picks what a write may send back: the whole row for a caller that
// may read the table, only the key for a write-only edge.
func (q query) returning(canRead bool) string {
	if canRead {
		return q.selectList()
	}
	return q.keyExpr()
}

func (q query) returned(rows *sql.Rows, canRead bool) (any, error) {
	defer rows.Close()
	if !rows.Next() {
		if err := rows.Err(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if canRead {
		out, _, err := q.scan(rows)
		return out, err
	}
	var key any
	if err := rows.Scan(&key); err != nil {
		return nil, err
	}
	return row{q.keyName(): jsonValue(q.keyColumn().Type, key)}, rows.Err()
}

func (q query) create(w http.ResponseWriter, r *http.Request, canRead bool) (int, any, error) {
	body, err := q.readBody(w, r)
	if err != nil {
		return 0, nil, err
	}
	if err = q.ownerBody(body, true); err != nil {
		return 0, nil, err
	}
	cols, args, err := q.assignments(body)
	if err != nil {
		return 0, nil, err
	}
	stmt := "INSERT INTO " + quote(q.t.Name)
	if len(cols) == 0 {
		stmt += " DEFAULT VALUES"
	} else {
		stmt += " (" + strings.Join(cols, ", ") + ") VALUES (?" + strings.Repeat(", ?", len(cols)-1) + ")"
	}
	rows, err := q.db.QueryContext(q.ctx, stmt+" RETURNING "+q.returning(canRead), args...)
	if err != nil {
		return 0, nil, err
	}
	out, err := q.returned(rows, canRead)
	if err != nil {
		return 0, nil, err
	}
	return http.StatusCreated, out, nil
}

func (q query) update(w http.ResponseWriter, r *http.Request, id string, canRead bool) (int, any, error) {
	key, err := q.rowKey(id)
	if err != nil {
		return 0, nil, err
	}
	body, err := q.readBody(w, r)
	if err != nil {
		return 0, nil, err
	}
	if len(body) == 0 {
		return 0, nil, fail(http.StatusBadRequest, "nothing to update")
	}
	if q.t.pk != nil {
		if _, ok := body[q.t.pk.Name]; ok {
			return 0, nil, fail(http.StatusBadRequest, "the primary key %q cannot be changed", q.t.pk.Name)
		}
	}
	if err = q.ownerBody(body, false); err != nil {
		return 0, nil, err
	}
	cols, args, err := q.assignments(body)
	if err != nil {
		return 0, nil, err
	}
	for i := range cols {
		cols[i] += " = ?"
	}
	own, ownArgs := q.ownerAnd()
	stmt := "UPDATE " + quote(q.t.Name) + " SET " + strings.Join(cols, ", ") + " WHERE " + q.keyExpr() + " = ?" + own
	args = append(append(args, key), ownArgs...)
	if !canRead {
		res, err := q.db.ExecContext(q.ctx, stmt, args...)
		if err != nil {
			return 0, nil, err
		}
		if n, err := res.RowsAffected(); err != nil {
			return 0, nil, err
		} else if n == 0 {
			return 0, nil, fail(http.StatusNotFound, "no such row")
		}
		return http.StatusNoContent, nil, nil
	}
	rows, err := q.db.QueryContext(q.ctx, stmt+" RETURNING "+q.selectList(), args...)
	if err != nil {
		return 0, nil, err
	}
	out, err := q.returned(rows, true)
	if err != nil {
		return 0, nil, err
	}
	if out == nil {
		return 0, nil, fail(http.StatusNotFound, "no such row")
	}
	return http.StatusOK, out, nil
}

func (q query) remove(id string) (int, any, error) {
	key, err := q.rowKey(id)
	if err != nil {
		return 0, nil, err
	}
	own, ownArgs := q.ownerAnd()
	res, err := q.db.ExecContext(q.ctx, "DELETE FROM "+quote(q.t.Name)+" WHERE "+q.keyExpr()+" = ?"+own, append([]any{key}, ownArgs...)...)
	if err != nil {
		return 0, nil, err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, nil, err
	}
	if n == 0 {
		return 0, nil, fail(http.StatusNotFound, "no such row")
	}
	return http.StatusNoContent, nil, nil
}

// asciiLower folds table names as SQLite does: ASCII letters only.
func asciiLower(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, s)
}
