package kinds_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/kinds"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/snapshot"
)

// saved exports the fixture's model as a text snapshot, as a generation would.
func (f *graphFixture) saved() snapshot.Tree {
	f.t.Helper()
	ctx := context.Background()
	m, err := f.s.Snapshot(ctx, f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	hash, err := f.s.SemanticHash(ctx, f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	tree, err := snapshot.Export(snapshot.Input{Generation: snapshot.Meta{Env: "draft", Seq: 1, Revision: m.Revision, SemanticHash: hash, StackVersion: compile.StackVersion}, Model: *m})
	if err != nil {
		f.t.Fatal(err)
	}
	return tree
}

// Review of PR 99, round 2: a restore is checked against its own final graph.
// The snapshot's refs resolve there even though the live model recreated
// their targets with other stable IDs since.
func TestM8RestoreRefsResolveInTheSnapshot(t *testing.T) {
	ctx := context.Background()
	f := graph(t)
	users := node(2, "users", 0, `{}`)
	users.Slug = "accounts"
	withUser := strings.Replace(refTables("customers.id"), `"name":"email","type":"text"}`, `"name":"email","type":"text","ref":"accounts.user"}`, 1)
	f.ok(users, node(1, "data", 0, withUser), edge(10, 1, "identity", 2, "identity", `{}`))
	tree := f.saved()
	want, err := f.s.SemanticHash(ctx, f.project)
	if err != nil {
		t.Fatal(err)
	}
	// Remove both refs, recreate the column and the users block (same slug)
	// with new stable IDs, and write the same refs again.
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(refTables(""))})
	f.ok(model.NodeRemove{ID: gid(2)})
	recreated := node(3, "users", 0, `{}`)
	recreated.Slug = "accounts"
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(strings.Replace(withUser, `"c-customers-id"`, `"c-customers-id-2"`, 1))},
		recreated, edge(11, 1, "identity", 3, "identity", `{}`))
	res, err := snapshot.Restore(ctx, f.s, f.project, tree)
	if err != nil {
		t.Fatalf("restore of a valid snapshot: %v", err)
	}
	if res.Hash != want {
		t.Fatalf("restored hash %s, want %s", res.Hash, want)
	}
}

// refTables is a data config with customers and orders; orders.customer_id
// carries ref, or no ref when ref is "".
func refTables(ref string) string {
	field := ""
	if ref != "" {
		field = `,"ref":` + jsonString(ref)
	}
	return `{"tables":[` +
		`{"id":"t-customers","name":"customers","columns":[{"id":"c-customers-id","name":"id","type":"text","primary":true},{"id":"c-customers-email","name":"email","type":"text"}]},` +
		`{"id":"t-orders","name":"orders","columns":[{"id":"c-orders-id","name":"id","type":"text","primary":true},{"id":"c-orders-customer","name":"customer_id","type":"text"` + field + `}]}]}`
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func (f *graphFixture) nodeConfig(i int) string {
	f.t.Helper()
	snap, err := f.s.Snapshot(context.Background(), f.project)
	if err != nil {
		f.t.Fatal(err)
	}
	for _, n := range snap.Nodes {
		if n.ID == gid(i) {
			return string(n.Config)
		}
	}
	f.t.Fatalf("node %d missing", i)
	return ""
}

const refPath = "/tables/1/columns/1/ref"

func TestM11ColumnRefRefusesUnresolvable(t *testing.T) {
	for _, tc := range []struct{ ref, want string }{
		// The ID form names the table and column by stable IDs; the message
		// gives the name form of the same column.
		{"t-customers.c-customers-email", `Reference "t-customers.c-customers-email" does not name a table column. Use table.column, for example customers.email.`},
		{"customers.missing", `Reference "customers.missing" does not name a table column. Use table.column, for example customers.id.`},
		{"missing.id", `Reference "missing.id" does not name a table column. Use table.column, for example customers.id.`},
		{"customers", `Reference "customers" does not name a table column. Use table.column, for example customers.id.`},
	} {
		t.Run(tc.ref, func(t *testing.T) {
			for _, configure := range []bool{false, true} {
				f := graph(t)
				var op model.Op = node(1, "data", 0, refTables(tc.ref))
				if configure {
					f.ok(node(1, "data", 0, refTables("")))
					op = model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(refTables(tc.ref))}
				}
				f.invalid(refPath+": "+tc.want, op)
			}
		})
	}
}

func TestM11ColumnRefAcceptsTableColumn(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "data", 0, refTables("customers.id")))
	// Names fold ASCII case like SQLite, as the compiler resolves them.
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(refTables("Customers.Email"))})
	if got := f.nodeConfig(1); !strings.Contains(got, `"ref":"Customers.Email"`) {
		t.Fatalf("config = %s", got)
	}
}

func TestM11ColumnRefAcceptsConnectedUsers(t *testing.T) {
	f := graph(t)
	users := node(2, "users", 0, `{}`)
	users.Slug = "accounts"
	// The block and its identity edge arrive in one change: the ref is
	// accepted before the edge exists.
	f.ok(users, node(1, "data", 0, refTables("accounts.user")), edge(10, 1, "identity", 2, "identity", `{}`))
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(refTables("ACCOUNTS.user"))})
	// Once connected, a users ref must name the connected users block.
	f.invalid(refPath+`: Reference "people.user" names no connected users block. Use accounts.user for the connected users block, or table.column for a table column.`,
		model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(refTables("people.user"))})
}

func TestM2ColumnRenameFollowsRef(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "data", 0, refTables("customers.id")))
	renamed := strings.Replace(strings.Replace(refTables("customers.id"), `"name":"customers"`, `"name":"clients"`, 1), `"name":"id"`, `"name":"key"`, 1)
	// The edit renames the referenced table and column by their stable IDs
	// and leaves the ref text as it was; the ref follows the rename.
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(renamed)})
	if got := f.nodeConfig(1); !strings.Contains(got, `"ref":"clients.key"`) {
		t.Fatalf("ref did not follow the rename: %s", got)
	}
	// A rename that also writes the new ref is accepted as written.
	again := strings.Replace(strings.Replace(renamed, `"name":"key"`, `"name":"uid"`, 1), `"ref":"customers.id"`, `"ref":"clients.uid"`, 1)
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(again)})
	if got := f.nodeConfig(1); !strings.Contains(got, `"ref":"clients.uid"`) {
		t.Fatalf("written ref changed: %s", got)
	}
}

func TestM11ColumnRefRemovalRefused(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "data", 0, refTables("customers.email")))
	removed := strings.Replace(refTables("customers.email"), `,{"id":"c-customers-email","name":"email","type":"text"}`, ``, 1)
	f.invalid(refPath+`: Reference "customers.email" names a column this edit removes. Change or remove the reference in the same edit.`,
		model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(removed)})
	// Removing the ref with the column is fine.
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(strings.Replace(removed, `,"ref":"customers.email"`, ``, 1))})
}

// A model stored before the check keeps compiling to the compiler's own
// problem (the draft fails until the ref is fixed), and an edit that leaves the
// bad ref as it is stays allowed, so the rest of the block can still change.
func TestM11ColumnRefExistingBadRefStillLoads(t *testing.T) {
	bad := refTables("t-customers.c-customers-id")
	reg := kinds.New()
	snap := compile.Snapshot{Registry: reg, Nodes: []compile.Node{{ID: "data", Kind: "data", KindVersion: 1, Slug: "data", Config: json.RawMessage(bad)}}}
	_, problems := compile.Compile(snap, compile.Stack{Version: compile.StackVersion}, compile.EnvView{Name: "draft"})
	want := `Reference "t-customers.c-customers-id" does not name an existing table column or connected user entity.`
	if len(problems) != 1 || !strings.Contains(problems[0].Message, want) {
		t.Fatalf("problems = %+v, want %q", problems, want)
	}
	f := storedGraph(t, bad)
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(strings.Replace(bad, `"name":"email"`, `"name":"mail"`, 1))})
}

// storedGraph is a fixture whose data block 1 was stored with config before
// the ref check existed (written without a registry).
func storedGraph(t *testing.T, config string) *graphFixture {
	t.Helper()
	path := filepath.Join(t.TempDir(), "model.db")
	raw, err := model.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := raw.CreateProject(context.Background(), "test")
	if err != nil {
		t.Fatal(err)
	}
	seed := model.Change{ProjectID: p.ID, IdempotencyKey: "seed", Actor: model.Actor{Type: model.ActorUser}, Ops: []model.Op{node(1, "data", 0, config)}}
	if _, err := raw.Apply(context.Background(), seed); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := model.Open(path, model.WithValidator(kinds.NewValidator(kinds.New())))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return &graphFixture{t: t, s: s, project: p.ID, rev: 1, seq: 1}
}

// Review of PR 99, finding 1: a users ref is checked against the final graph
// of the change, so one without a matching identity connection is refused.
func TestM11ColumnRefUsersNeedsConnection(t *testing.T) {
	const want = `Reference "%s" names no connected users block. Connect the data block's identity port to a users block and use <users slug>.user, or use table.column for a table column.`
	f := graph(t)
	f.invalid(refPath+": "+strings.Replace(want, "%s", "missing.user", 1), node(1, "data", 0, refTables("missing.user")))
	users := node(2, "users", 0, `{}`)
	users.Slug = "accounts"
	f.ok(users)
	// A users block that exists but is not connected does not count.
	f.invalid(refPath+": "+strings.Replace(want, "%s", "accounts.user", 1), node(1, "data", 0, refTables("accounts.user")))
	// A working users ref may not lose its connection or its users block's slug.
	f.ok(node(1, "data", 0, refTables("accounts.user")), edge(10, 1, "identity", 2, "identity", `{}`))
	f.invalid(refPath+`: Reference "accounts.user" names no connected users block.`, model.EdgeDisconnect{ID: gid(10)})
	f.invalid(refPath+`: Reference "accounts.user" names no connected users block.`, model.NodeRename{ID: gid(2), Slug: "people"})
	// Renaming the users block together with the ref is fine.
	f.ok(model.NodeRename{ID: gid(2), Slug: "people"}, model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(refTables("people.user"))})
}

// Review of PR 99, finding 3: refs are checked once the whole change has run,
// so a change whose final state is valid passes whatever its order.
func TestM11ColumnRefCheckedOnFinalChange(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "data", 0, refTables("customers.email")))
	removed := strings.Replace(refTables("customers.email"), `,{"id":"c-customers-email","name":"email","type":"text"}`, ``, 1)
	// The column goes first, its ref second.
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(removed)},
		model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(strings.Replace(removed, `,"ref":"customers.email"`, ``, 1))})
	// The ref is written before a later operation adds its target.
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(strings.Replace(removed, `,"ref":"customers.email"`, `,"ref":"customers.mail"`, 1))},
		model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(strings.Replace(refTables("customers.mail"), `"name":"email"`, `"name":"mail"`, 1))})
	if got := f.nodeConfig(1); !strings.Contains(got, `"ref":"customers.mail"`) {
		t.Fatalf("config = %s", got)
	}
}

// Review of PR 99, finding 4: the compiler splits a ref at the first dot, so a
// rename to a dotted name cannot be followed and is refused while a ref names it.
func TestM2ColumnRenameToDottedNameRefused(t *testing.T) {
	f := graph(t)
	f.ok(node(1, "data", 0, refTables("customers.id")))
	dotted := strings.Replace(refTables("customers.id"), `"name":"customers"`, `"name":"sales.customers"`, 1)
	f.invalid(refPath+`: Reference "customers.id" names a column this edit renames to sales.customers.id, which a reference cannot name because it splits at the first ".". Choose names without "." or remove the reference.`,
		model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(dotted)})
	// Without a ref naming it, a dotted name stays allowed.
	f.ok(model.NodeConfigure{ID: gid(1), Patch: json.RawMessage(strings.Replace(dotted, `,"ref":"customers.id"`, ``, 1))})
}

// Review of PR 99, finding 2: a replacement (restore) writes configs before it
// validates them; its refs are compared with the model from before the change.
func TestM8ReplacementChecksColumnRefs(t *testing.T) {
	replace := func(f *graphFixture, config string) error {
		ch := model.Change{ProjectID: f.project, BaseRevision: f.rev, IdempotencyKey: "restore", Actor: model.Actor{Type: model.ActorUser},
			Ops: []model.Op{model.NodeReplaceConfig{ID: gid(1), Config: json.RawMessage(config)}}}
		_, err := f.s.ApplyReplacement(context.Background(), ch, "not-the-hash")
		return err
	}
	f := graph(t)
	f.ok(node(1, "data", 0, refTables("customers.id")))
	err := replace(f, refTables("t-customers.c-customers-id"))
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), refPath+`: Reference "t-customers.c-customers-id" does not name a table column.`) {
		t.Fatalf("new bad ref in a replacement: %v", err)
	}
	// A bad ref the model already had is kept; only the deliberately wrong
	// hash refuses this replacement.
	f = storedGraph(t, refTables("t-customers.c-customers-id"))
	err = replace(f, strings.Replace(refTables("t-customers.c-customers-id"), `"name":"email"`, `"name":"mail"`, 1))
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "semantic hash") {
		t.Fatalf("stored bad ref in a replacement: %v", err)
	}
}
