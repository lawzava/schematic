// Package promote moves the draft head to the prod environment (M5.1,
// docs/block-catalog-and-model.md sections 6.3 and 8).
//
// A promotion is manual and has three parts. Plan compiles the head of the
// model for prod, asks every adapter for its plan against what prod runs now,
// and words the result for a person: per block, what changes, with the safety
// class of each step and the reason. Confirm approves exactly one plan by its
// ID and applies it, in the order the draft uses (the adapters in their order,
// then Publish for routes, the Data API, users and logic). Status says what
// prod runs and what the last attempt did.
//
// Every promote records a generation (Records): the canonical model, its
// semantic hash, the stack version, the plan text and the result. The prod
// pointer moves to a generation only after every step applied and Publish
// succeeded. A failure marks the generation failed, leaves the pointer where it
// was, and says what applied before it. Adapter steps are not rolled back (a
// SQLite plan is one transaction, a site switch is one rename), so a later
// promote starts from what prod holds now.
//
// A plan with a destructive step needs the caller to confirm it explicitly
// (Confirm's confirmDestructive); a plan ID that is not what Plan would return
// now is rejected as stale, like the draft loop's Confirm.
//
// The package consumes compile and reconcile only. It never imports model or
// llm: the caller supplies the head of the model and the generation records.
package promote

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// Env is the environment this package applies.
const Env = "prod"

// Errors.
var (
	// ErrStale answers a Confirm whose plan ID is not what Plan returns now:
	// the model, prod or the plan changed since it was shown.
	ErrStale = errors.New("promote: that plan is no longer current; review the new plan")
	// ErrDestructiveUnconfirmed answers a Confirm of a plan with destructive
	// steps that did not confirm them explicitly.
	ErrDestructiveUnconfirmed = errors.New("promote: the plan has destructive steps; confirm them explicitly")
	// ErrBusy answers a Plan or Confirm while another promotion is running.
	ErrBusy = errors.New("promote: a promotion is already running")
	// ErrNotPromotable answers a Confirm of a head that does not compile.
	ErrNotPromotable = errors.New("promote: the model does not compile for prod")
	// ErrNoGeneration answers a rollback to a generation that does not exist.
	ErrNoGeneration = errors.New("promote: no such generation")
	// ErrNotRollbackable answers a rollback to a generation that cannot be
	// the target: it never applied, or it is the one prod runs.
	ErrNotRollbackable = errors.New("promote: cannot roll back to that generation")
)

// DefaultSnapshotKeep is how many pre-promote snapshots are kept besides the
// one of the current generation.
const DefaultSnapshotKeep = 10

// Head is the draft head the promotion starts from.
type Head struct {
	Snapshot compile.Snapshot
	// Hash is the semantic hash of the snapshot.
	Hash string
	// Model is the canonical model JSON that a generation stores.
	Model json.RawMessage
}

// Gen is a generation as the promotion service sees it.
type Gen struct {
	ID           int64  `json:"id"`
	Seq          int64  `json:"seq"`
	Revision     int64  `json:"revision"`
	Hash         string `json:"semanticHash"`
	StackVersion string `json:"stackVersion"`
	Status       string `json:"status"`
	Result       string `json:"result,omitempty"`
	CreatedAt    string `json:"createdAt,omitempty"`
	AppliedAt    string `json:"appliedAt,omitempty"`
	// SnapshotRef is where the database snapshot taken before this generation
	// applied lives, for manual recovery only (decision #5). Empty when prod
	// had no database to copy.
	SnapshotRef string `json:"snapshotRef,omitempty"`
}

// NewGen is what Begin records.
type NewGen struct {
	Revision     int64
	Hash         string
	Model        json.RawMessage
	StackVersion string
	Plan         string
}

// Records stores the prod generations.
type Records interface {
	// Begin records a prod generation in the applying state, with the next
	// sequence number.
	Begin(ctx context.Context, g NewGen) (Gen, error)
	// Finish ends it. Finishing as applied moves the prod pointer, atomically.
	Finish(ctx context.Context, id int64, applied bool, result string) error
	// Next is the sequence number the next generation will get.
	Next(ctx context.Context) (int64, error)
	// Current returns the generation the prod pointer names and its model.
	Current(ctx context.Context) (g Gen, model json.RawMessage, ok bool, err error)
	// Get returns the generation with the given sequence number and its
	// model; ok is false when there is none.
	Get(ctx context.Context, seq int64) (g Gen, model json.RawMessage, ok bool, err error)
	// SetSnapshot stores the snapshot reference of a generation that is being
	// applied.
	SetSnapshot(ctx context.Context, id int64, ref string) error
}

// SnapshotUse is what the pre-promote snapshots take on disk.
type SnapshotUse struct {
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
	// Removed is how many the last retention pass deleted; Keep is the bound
	// it applied besides the current generation's snapshot.
	Removed int `json:"removed"`
	Keep    int `json:"keep"`
}

// Snapshotter takes the automatic database snapshot of every promote
// (decisions #21 and #32).
type Snapshotter interface {
	// Snapshot makes a consistent copy of every prod app database under a
	// label that sorts oldest first, and returns its reference. An empty
	// reference means prod had no database to copy.
	Snapshot(ctx context.Context, label string) (ref string, err error)
	// Prune deletes all but the newest keep snapshots and the protected ones,
	// and reports what remains.
	Prune(ctx context.Context, keep int, protect []string) (SnapshotUse, error)
}

// Describer is implemented by adapters that can word a step for a person, for
// example "Drop table orders (120 rows)".
type Describer interface {
	Describe(ctx context.Context, env string, s reconcile.Step) string
}

// Config wires the service.
type Config struct {
	Project string
	// Head returns the draft head.
	Head func(ctx context.Context) (Head, error)
	// Decode turns the stored model of a generation back into compiler input.
	// Restore uses it.
	Decode func(model json.RawMessage, revision int64) (compile.Snapshot, error)
	// Stack is the newest stack this binary defines (its settings apply to
	// every stack). A promote compiles with the stack prod's current generation
	// recorded, or with this one before the first promote; PlanUpgrade offers
	// this one when prod is pinned to an older stack (M5.3).
	Stack compile.Stack
	// EnvView is the prod environment's non-secret values.
	EnvView compile.EnvView
	// Adapters each receive the resources of their Kinds and apply in this
	// order.
	Adapters []reconcile.Adapter
	// Publish activates what is not an adapter's. It is the last step: a
	// failure leaves the previous routes and permissions in place.
	Publish func(ctx context.Context, g compile.ResourceGraph) error
	// Check, when set, vets the graph a plan would apply beyond compiling it:
	// the cmd layer builds the code steps of its logic blocks (issue #126).
	// Any problem refuses the plan, as an incomplete block does. It may take
	// as long as a build; ctx bounds it.
	Check   func(ctx context.Context, g compile.ResourceGraph) []Problem
	Records Records
	// Snapshots takes the snapshot before every promote and rollback applies.
	// Nil takes none (tests, a deployment with no SQLite data).
	Snapshots Snapshotter
	// SnapshotKeep is how many snapshots retention keeps besides the current
	// generation's; zero means DefaultSnapshotKeep.
	SnapshotKeep int
	// OnChange receives each new status. It must not block.
	OnChange func(Status)
	Logger   *slog.Logger
}

// Service is the promotion service of one project.
type Service struct {
	cfg Config
	log *slog.Logger

	// run serializes Plan, Confirm and Restore.
	run sync.Mutex

	mu    sync.Mutex // guards the fields below
	st    phase
	graph *compile.ResourceGraph // what prod runs, nil before the first promote
	names map[string]string      // block ID to slug, for wording
	snaps *SnapshotUse           // what the snapshots took after the last retention pass
}

// New validates cfg.
func New(cfg Config) (*Service, error) {
	if cfg.Head == nil || cfg.Records == nil || cfg.Publish == nil {
		return nil, errors.New("promote: Head, Records and Publish are required")
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Service{cfg: cfg, log: log, names: map[string]string{}, st: phase{state: Idle}}, nil
}

// State is where the promotion service is.
type State string

const (
	Idle      State = "idle"
	Restoring State = "restoring" // re-applying the current generation after a start
	Applying  State = "applying"
	Applied   State = "applied"
	Failed    State = "failed"
	// Degraded: prod serves its current generation, but an adapter could not
	// converge to it without a destructive step, which a restart never takes.
	Degraded State = "degraded"
)

type phase struct {
	state   State
	message string
	last    *Gen
	applied []string
	pending []Step
}

// Status is what prod runs and what the last promotion did.
type Status struct {
	Project string `json:"project"`
	Env     string `json:"env"`
	State   State  `json:"state"`
	Message string `json:"message,omitempty"`
	// Current is the generation the prod pointer names; nil before the first
	// promote.
	Current *Gen `json:"current,omitempty"`
	// Last is the latest attempt while it is applying, and after it failed.
	Last *Gen `json:"last,omitempty"`
	// Applied lists the steps the running or failed attempt applied so far.
	Applied []string `json:"applied,omitempty"`
	// Pending lists, when prod is degraded, the steps that would make it match
	// its generation again and why they were not taken.
	Pending []Step `json:"pending,omitempty"`
	// DraftRevision and DraftHash identify the draft head.
	DraftRevision int64  `json:"draftRevision"`
	DraftHash     string `json:"draftHash"`
	// Differs says the draft head is not what prod runs.
	Differs bool `json:"differs"`
	// StackVersion is the stack a promote compiles with: the one prod's
	// current generation recorded (the pin).
	StackVersion string `json:"stackVersion"`
	// StackCurrent is the newest stack this binary defines.
	StackCurrent string `json:"stackCurrent"`
	// UpgradeAvailable says StackCurrent is newer than the pin. It applies only
	// through a promote of PlanUpgrade's plan.
	UpgradeAvailable bool `json:"upgradeAvailable"`
	// Snapshots is the disk the pre-promote snapshots take, after the last
	// retention pass; nil before the first promote of this process.
	Snapshots *SnapshotUse `json:"snapshots,omitempty"`
}

// Status reports the promotion state against the current draft head.
func (s *Service) Status(ctx context.Context) (Status, error) {
	head, err := s.cfg.Head(ctx)
	if err != nil {
		return Status{}, err
	}
	cur, _, ok, err := s.cfg.Records.Current(ctx)
	if err != nil {
		return Status{}, err
	}
	s.mu.Lock()
	ph := s.st
	snaps := s.snaps
	s.mu.Unlock()
	out := Status{
		Project: s.cfg.Project, Env: Env, State: ph.state, Message: ph.message, Applied: slices.Clone(ph.applied), Pending: slices.Clone(ph.pending),
		DraftRevision: head.Snapshot.Revision, DraftHash: head.Hash, StackCurrent: s.cfg.Stack.Version,
	}
	out.StackVersion = s.pinned(cur, ok)
	out.UpgradeAvailable = s.upgradable(out.StackVersion)
	if snaps != nil {
		u := *snaps
		out.Snapshots = &u
	}
	if ph.last != nil && (ph.state == Applying || ph.state == Failed) {
		l := *ph.last
		out.Last = &l
	}
	if ok {
		out.Current = &cur
		out.Differs = cur.Hash != head.Hash
	} else {
		out.Differs = len(head.Snapshot.Nodes) > 0
	}
	return out, nil
}

func (s *Service) set(fn func(*phase)) {
	s.mu.Lock()
	fn(&s.st)
	s.mu.Unlock()
	if s.cfg.OnChange != nil {
		if st, err := s.Status(context.Background()); err == nil {
			s.cfg.OnChange(st)
		}
	}
}

func (s *Service) busy() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.st.state == Applying || s.st.state == Restoring
}

// Step is one readable line of a plan.
type Step struct {
	// Block is the model block the step belongs to, and Name its slug.
	Block string `json:"block"`
	Name  string `json:"name,omitempty"`
	Key   string `json:"key"`
	// Action is the adapter's action name, or "publish" for a change that
	// Publish makes (a route, a permission, users, logic).
	Action string `json:"action"`
	// Safety is safe, disruptive or destructive.
	Safety      string `json:"safety"`
	Description string `json:"description"`
	// Reason says why the step has its safety class.
	Reason string `json:"reason"`
}

// Problem is a reason the head cannot be promoted.
type Problem struct {
	Block   string `json:"block,omitempty"`
	Message string `json:"message"`
	// Incomplete says the block is still being edited (issue #113): it
	// compiles, but not all of it can run yet.
	Incomplete bool `json:"incomplete,omitempty"`
	// Temporary says the problem is the server's, not the model's: for
	// example the code could not be built right now. The same plan may work
	// when asked again.
	Temporary bool `json:"temporary,omitempty"`
}

// Plan is the readable plan of a promotion.
type Plan struct {
	// ID identifies exactly this plan; Confirm approves by it.
	ID      string `json:"id,omitempty"`
	Project string `json:"project"`
	Env     string `json:"env"`
	// Revision and Hash identify the draft head the plan promotes.
	Revision     int64  `json:"revision"`
	Hash         string `json:"semanticHash"`
	StackVersion string `json:"stackVersion"`
	// StackFrom is set on a stack upgrade plan: the stack prod is pinned to
	// now. The generation records StackVersion, the stack it moves to.
	StackFrom string `json:"stackFrom,omitempty"`
	// Generation is the sequence number the new generation will get, and From
	// the one prod runs now (0 before the first promote).
	Generation int64  `json:"generation"`
	From       int64  `json:"from"`
	Steps      []Step `json:"steps"`
	// Destructive says a step loses data; Confirm then needs explicit consent.
	Destructive bool `json:"destructive"`
	// Empty says no step changes anything: promoting only records a generation.
	Empty bool `json:"empty"`
	// RollbackTo is set when the plan rolls prod back to that earlier
	// generation (M5.2): the new generation's model equals it.
	RollbackTo int64 `json:"rollbackTo,omitempty"`
	// Notes are plain sentences a rollback adds to the plan: what it does not
	// restore, which tables start empty.
	Notes []string `json:"notes,omitempty"`
	// Text is the plan as plain text, the form stored with the generation.
	Text string `json:"text"`
	// Problems are set when the head does not compile; nothing can be promoted.
	Problems []Problem `json:"problems,omitempty"`
}

type adapterPlan struct {
	adapter reconcile.Adapter
	plan    reconcile.Plan
}

// computed is a plan with what applying it needs.
type computed struct {
	plan     Plan
	head     Head
	graph    compile.ResourceGraph
	adapters []adapterPlan
}

// Plan computes the readable plan for the current draft head.
func (s *Service) Plan(ctx context.Context) (Plan, error) {
	if !s.run.TryLock() {
		return Plan{}, ErrBusy
	}
	defer s.run.Unlock()
	c, err := s.compute(ctx, false, 0)
	if err != nil {
		return Plan{}, err
	}
	return c.plan, nil
}

// pinned is the stack prod runs: the one its current generation recorded, or
// the binary's newest before the first promote.
func (s *Service) pinned(cur Gen, ok bool) string {
	if ok && cur.StackVersion != "" {
		return cur.StackVersion
	}
	return s.cfg.Stack.Version
}

// upgradable says the binary's newest stack is newer than the pin. A pin this
// binary does not define is not an upgrade: the plan reports it as a problem.
func (s *Service) upgradable(pinned string) bool {
	return pinned != s.cfg.Stack.Version && compile.IsSupported(pinned)
}

// PlanUpgrade computes the plan of promoting the draft head with the binary's
// newest stack, when prod is pinned to an older one: ok is false otherwise.
// Confirm approves it by its ID like any plan. Prod changes only then.
func (s *Service) PlanUpgrade(ctx context.Context) (p Plan, ok bool, err error) {
	if !s.run.TryLock() {
		return Plan{}, false, ErrBusy
	}
	defer s.run.Unlock()
	cur, _, has, err := s.cfg.Records.Current(ctx)
	if err != nil {
		return Plan{}, false, err
	}
	if !s.upgradable(s.pinned(cur, has)) {
		return Plan{}, false, nil
	}
	c, err := s.compute(ctx, true, 0)
	if err != nil {
		return Plan{}, false, err
	}
	return c.plan, true, nil
}

// PlanRollback computes the plan that makes prod run generation seq again: a
// new generation whose model equals that one, planned against prod as it is
// now. It changes nothing. Data is never restored (decision #5): a table the
// target has and prod lacks starts empty, and what the target lacks and prod
// has is removed only by a destructive step.
func (s *Service) PlanRollback(ctx context.Context, seq int64) (Plan, error) {
	if !s.run.TryLock() {
		return Plan{}, ErrBusy
	}
	defer s.run.Unlock()
	if seq < 1 {
		return Plan{}, fmt.Errorf("%w: %d", ErrNoGeneration, seq)
	}
	c, err := s.compute(ctx, false, seq)
	if err != nil {
		return Plan{}, err
	}
	return c.plan, nil
}

// computeFor computes the plan that Confirm's planID approves: the pinned one,
// or the upgrade plan when prod is pinned to an older stack and the ID is that
// plan's. An ID that is neither gets the pinned plan, which then differs. A
// rollback is never approved here: its plan ID carries the kind "rollback", so
// it differs from every promote and upgrade plan.
func (s *Service) computeFor(ctx context.Context, planID string) (*computed, error) {
	c, err := s.compute(ctx, false, 0)
	if err != nil || c.plan.ID == planID || !s.upgradable(c.plan.StackVersion) {
		return c, err
	}
	u, uerr := s.compute(ctx, true, 0)
	if uerr == nil && u.plan.ID == planID {
		return u, nil
	}
	return c, nil
}

// source is the model a plan promotes: the draft head, or the model of an
// earlier generation.
//
// A rollback compiles with the stack generation N recorded, not with prod's
// current pin: the model of N was written and checked against that stack, and
// the new generation records it, so a rollback also moves the pin back to N's
// stack (the plan notes say so when it differs). When this
// binary no longer defines N's stack the rollback is refused with a clear
// message instead of compiling N with rules it was never applied with.
func (s *Service) source(ctx context.Context, cur Gen, haveCur bool, rollbackTo int64) (Head, compile.Stack, error) {
	stack := s.cfg.Stack
	if rollbackTo == 0 {
		head, err := s.cfg.Head(ctx)
		if err != nil {
			return Head{}, stack, fmt.Errorf("promote: read the model: %w", err)
		}
		return head, stack, nil
	}
	g, model, ok, err := s.cfg.Records.Get(ctx, rollbackTo)
	if err != nil {
		return Head{}, stack, err
	}
	switch {
	case !ok:
		return Head{}, stack, fmt.Errorf("%w: %d", ErrNoGeneration, rollbackTo)
	case g.Status != "applied":
		return Head{}, stack, fmt.Errorf("%w: generation %d did not apply", ErrNotRollbackable, rollbackTo)
	case haveCur && cur.Seq == rollbackTo:
		return Head{}, stack, fmt.Errorf("%w: prod already runs generation %d", ErrNotRollbackable, rollbackTo)
	case s.cfg.Decode == nil:
		return Head{}, stack, errors.New("promote: Config.Decode is required to roll back")
	case g.StackVersion != "" && !compile.IsSupported(g.StackVersion):
		return Head{}, stack, fmt.Errorf("%w: generation %d was applied with stack %s, which this version no longer supports; it cannot be compiled again", ErrNotRollbackable, rollbackTo, g.StackVersion)
	}
	snap, err := s.cfg.Decode(model, g.Revision)
	if err != nil {
		return Head{}, stack, fmt.Errorf("promote: read generation %d: %w", rollbackTo, err)
	}
	if g.StackVersion != "" {
		stack.Version = g.StackVersion
	}
	return Head{Snapshot: snap, Hash: g.Hash, Model: model}, stack, nil
}

// compute plans the draft head for prod with the pinned stack, with the
// binary's newest one when upgrade is set, or the model of generation
// rollbackTo (when above 0) with the stack that generation recorded.
func (s *Service) compute(ctx context.Context, upgrade bool, rollbackTo int64) (*computed, error) {
	cur, _, ok, err := s.cfg.Records.Current(ctx)
	if err != nil {
		return nil, err
	}
	head, stack, err := s.source(ctx, cur, ok, rollbackTo)
	if err != nil {
		return nil, err
	}
	if rollbackTo == 0 {
		stack.Version = s.pinned(cur, ok)
	}
	p := Plan{Project: s.cfg.Project, Env: Env, Revision: head.Snapshot.Revision, Hash: head.Hash, StackVersion: stack.Version, Steps: []Step{}, RollbackTo: rollbackTo}
	if upgrade {
		p.StackFrom, stack.Version, p.StackVersion = stack.Version, s.cfg.Stack.Version, s.cfg.Stack.Version
	}
	if ok {
		p.From = cur.Seq
	}
	graph, problems := compile.Compile(head.Snapshot, stack, s.envView())
	if len(problems) > 0 {
		for _, pr := range problems {
			p.Problems = append(p.Problems, Problem{Block: pr.NodeID, Message: pr.Message})
		}
		p.Text = "The model does not compile for prod."
		return &computed{plan: p, head: head}, nil
	}
	// Prod never runs a model with a part left out (issue #113): a draft
	// with an incomplete block is refused, naming each one.
	if len(graph.Incomplete) > 0 {
		slugs := map[string]string{}
		for _, n := range head.Snapshot.Nodes {
			slugs[n.ID] = n.Slug
		}
		for _, inc := range graph.Incomplete {
			pr := Problem{Block: inc.Owner, Message: fmt.Sprintf("Block %q is incomplete: %s", cmp.Or(slugs[inc.Owner], inc.Owner), inc.Message), Incomplete: true}
			if !slices.Contains(p.Problems, pr) {
				p.Problems = append(p.Problems, pr)
			}
		}
		p.Text = "The draft has incomplete blocks. Finish or delete them before you promote."
		return &computed{plan: p, head: head}, nil
	}
	// Prod never runs a code step that does not build (issue #126).
	if s.cfg.Check != nil {
		if problems := s.cfg.Check(ctx, graph); len(problems) > 0 {
			p.Problems = problems
			p.Text = "The code could not be built right now. Try again."
			for _, pr := range problems {
				if !pr.Temporary {
					p.Text = "The draft has code that does not build. Fix it before you promote."
					break
				}
			}
			return &computed{plan: p, head: head}, nil
		}
	}
	s.rememberNames(head.Snapshot)
	var aps []adapterPlan
	handled := map[string]bool{}
	byKey := map[string]compile.Resource{}
	for _, r := range graph.Resources {
		byKey[r.Key] = r
	}
	for _, a := range s.cfg.Adapters {
		var desired []compile.Resource
		for _, r := range graph.Resources {
			if slices.Contains(a.Kinds(), r.Kind) {
				desired = append(desired, r)
			}
		}
		for _, k := range a.Kinds() {
			handled[k] = true
		}
		plan, err := a.Plan(ctx, Env, desired)
		if err != nil {
			return nil, fmt.Errorf("promote: plan %s: %w", strings.Join(a.Kinds(), ","), err)
		}
		aps = append(aps, adapterPlan{a, plan})
		for _, st := range plan.Steps {
			res, has := byKey[st.Key]
			p.Steps = append(p.Steps, s.word(ctx, a, st, res, has))
			if st.Safety == reconcile.Destructive {
				p.Destructive = true
			}
		}
	}
	s.mu.Lock()
	prev := s.graph
	s.mu.Unlock()
	p.Steps = append(p.Steps, s.publishSteps(prev, graph, handled)...)
	p.Empty = len(p.Steps) == 0
	// The generation sequence is read at confirm time; a plan shows the next one.
	p.Generation = p.From + 1
	if next, err := s.cfg.Records.Next(ctx); err == nil {
		p.Generation = next
	}
	if rollbackTo > 0 {
		p.Notes = rollbackNotes(p)
		if pin := s.pinned(cur, ok); pin != p.StackVersion {
			p.Notes = append(p.Notes, fmt.Sprintf("Generation %d ran on stack %s and prod is pinned to %s: rolling back moves the pin back to %s.", rollbackTo, p.StackVersion, pin, p.StackVersion))
		}
	}
	p.ID = planID(p, aps, cur.ID)
	p.Text = planText(p)
	return &computed{plan: p, head: head, graph: graph, adapters: aps}, nil
}

func (s *Service) envView() compile.EnvView {
	v := s.cfg.EnvView
	v.Name = Env
	return v
}

func (s *Service) rememberNames(sn compile.Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range sn.Nodes {
		s.names[n.ID] = n.Slug
	}
}

func (s *Service) nameOf(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.names[id]
}

// planID covers the revision, the hash, every adapter's guard and every step,
// so any change invalidates an approval. It is also bound to the kind of
// promotion (promote or stack upgrade), the stack it moves from and to, and the
// generation prod runs (curID), so an approval cannot be replayed once it
// applied, nor taken for another kind of promotion with the same steps.
func planID(p Plan, aps []adapterPlan, curID int64) string {
	h := sha256.New()
	kind := "promote"
	switch {
	case p.RollbackTo > 0:
		kind = "rollback"
	case p.StackFrom != "":
		kind = "upgrade"
	}
	fmt.Fprintf(h, "%s\x00%s\x00%d\x00%s\x00%s\x00%s\x00%s\x00%d", Env, p.Project, p.Revision, p.Hash, p.StackVersion, kind, p.StackFrom, curID)
	if p.RollbackTo > 0 { // the target generation, so one rollback approval is not another's
		fmt.Fprintf(h, "\x00rollback-to\x00%d", p.RollbackTo)
	}
	for i, ap := range aps {
		fmt.Fprintf(h, "\x00adapter\x00%d\x00%s", i, ap.plan.Guard)
		for _, st := range ap.plan.Steps {
			fmt.Fprintf(h, "\x00step\x00%s\x00%s\x00%d\x00%s", st.Key, st.Action, st.Safety, st.Detail)
			if st.Guard != "" {
				fmt.Fprintf(h, "\x00guard\x00%s", st.Guard)
			}
			for _, q := range st.SQL {
				fmt.Fprintf(h, "\x00%s", q)
			}
		}
	}
	for _, st := range p.Steps {
		if st.Action == "publish" {
			fmt.Fprintf(h, "\x00publish\x00%s\x00%s\x00%s", st.Key, st.Safety, st.Description)
		}
	}
	id := hex.EncodeToString(h.Sum(nil))[:16]
	if kind == "upgrade" {
		return upgradePrefix + id
	}
	return id
}

const upgradePrefix = "upgrade:"

// IsUpgradeID selects the replacement plan on a stale response only.
// Confirmation always compares the entire ID to the recomputed plan.
func IsUpgradeID(id string) bool { return strings.HasPrefix(id, upgradePrefix) }

func planText(p Plan) string {
	var b strings.Builder
	switch {
	case p.RollbackTo > 0:
		fmt.Fprintf(&b, "Roll back to generation %d (recorded as generation %d; replaces generation %d).\n", p.RollbackTo, p.Generation, p.From)
	case p.From == 0:
		fmt.Fprintf(&b, "Promote revision %d to prod (first generation).\n", p.Revision)
	default:
		fmt.Fprintf(&b, "Promote revision %d to prod (replaces generation %d).\n", p.Revision, p.From)
	}
	if p.StackFrom != "" {
		fmt.Fprintf(&b, "Upgrade the stack from %s to %s.\n", p.StackFrom, p.StackVersion)
	}
	if len(p.Steps) == 0 {
		if p.RollbackTo > 0 {
			b.WriteString("No block changes: rolling back only records the generation.\n")
		} else {
			b.WriteString("No block changes: promoting only records the generation.\n")
		}
	}
	last := "\x00"
	for _, st := range p.Steps {
		if st.Block != last {
			name := cmp.Or(st.Name, st.Block)
			fmt.Fprintf(&b, "\nBlock %s\n", name)
			last = st.Block
		}
		fmt.Fprintf(&b, "  [%s] %s\n", st.Safety, st.Description)
	}
	if len(p.Notes) > 0 {
		b.WriteString("\nNotes\n")
		for _, n := range p.Notes {
			fmt.Fprintf(&b, "  - %s\n", n)
		}
	}
	return b.String()
}

// rollbackNotes words what a rollback does not do. Data is forward-only
// (decisions #5 and #21): the plan re-applies configuration, so a table comes
// back empty and a column or table the target lacks goes only through a
// destructive step that the person confirms.
func rollbackNotes(p Plan) []string {
	notes := []string{fmt.Sprintf("Rolling back re-applies the configuration of generation %d only. Data is never restored: rows stay as they are now, and a table or column that generation %d did not have is removed only by a destructive step you confirm.", p.RollbackTo, p.RollbackTo)}
	if p.Destructive {
		notes = append(notes, "The destructive steps remove data from prod, and a later rollback does not bring it back. The snapshot taken just before this rollback keeps a copy for manual recovery.")
	}
	for _, st := range p.Steps {
		switch {
		case st.Safety != reconcile.Destructive.String() && st.Action == "create_table":
			notes = append(notes, fmt.Sprintf("%s: the table starts empty. Rows it held before are not restored; they stay in the older snapshots for manual recovery.", st.Description))
		}
	}
	return notes
}

// Confirm approves the plan with the given ID and applies it. The plan is
// computed again from the model and prod as they are now; the approval holds
// only if that plan has the same ID. A plan with destructive steps also needs
// confirmDestructive. A stale guard before any change returns ErrStale even
// if a failed generation was recorded. Other apply failures return a failed
// generation with nil error: the failure is the result.
func (s *Service) Confirm(ctx context.Context, planID string, confirmDestructive bool) (Gen, error) {
	return s.confirm(ctx, 0, planID, confirmDestructive)
}

// ConfirmRollback approves the rollback plan with the given ID and applies it,
// as Confirm does for a promote: the plan is computed again against prod as it
// is now, and a plan with destructive steps also needs confirmDestructive.
func (s *Service) ConfirmRollback(ctx context.Context, seq int64, planID string, confirmDestructive bool) (Gen, error) {
	if seq < 1 {
		return Gen{}, fmt.Errorf("%w: %d", ErrNoGeneration, seq)
	}
	return s.confirm(ctx, seq, planID, confirmDestructive)
}

func (s *Service) confirm(ctx context.Context, rollbackTo int64, planID string, confirmDestructive bool) (Gen, error) {
	if !s.run.TryLock() {
		return Gen{}, ErrBusy
	}
	defer s.run.Unlock()
	if planID == "" {
		return Gen{}, ErrStale
	}
	var c *computed
	var err error
	if rollbackTo > 0 {
		c, err = s.compute(ctx, false, rollbackTo)
	} else {
		c, err = s.computeFor(ctx, planID)
	}
	if err != nil {
		return Gen{}, err
	}
	if len(c.plan.Problems) > 0 {
		return Gen{}, ErrNotPromotable
	}
	if c.plan.ID != planID {
		return Gen{}, ErrStale
	}
	if c.plan.Destructive && !confirmDestructive {
		return Gen{}, ErrDestructiveUnconfirmed
	}
	// The plan was approved and is checked: from here a client that gives up
	// must not abort the apply halfway, so it runs to its own end.
	ctx = context.WithoutCancel(ctx)
	g, err := s.cfg.Records.Begin(ctx, NewGen{
		Revision: c.head.Snapshot.Revision, Hash: c.head.Hash, Model: c.head.Model,
		StackVersion: c.plan.StackVersion, Plan: c.plan.Text,
	})
	if err != nil {
		return Gen{}, fmt.Errorf("promote: record the generation: %w", err)
	}
	s.set(func(p *phase) { p.state, p.message, p.last, p.applied, p.pending = Applying, "", &g, nil, nil })

	// The snapshot comes first: a promote that cannot take it applies nothing.
	var applied []string
	applyErr := s.snapshot(ctx, &g)
	if applyErr == nil {
		applied, applyErr = s.apply(ctx, c, confirmDestructive, func(step string) {
			s.set(func(p *phase) { p.applied = append(p.applied, step) })
		})
	}
	if applyErr != nil {
		msg := failureText(applyErr, applied)
		s.log.Warn("promote: apply failed", "generation", g.Seq, "err", applyErr)
		// The finish must not depend on a canceled request context.
		finishErr := s.cfg.Records.Finish(context.WithoutCancel(ctx), g.ID, false, msg)
		if finishErr != nil {
			s.log.Error("promote: record the failure", "err", finishErr)
		}
		g.Status, g.Result = "failed", msg
		s.retain(ctx, g)
		s.set(func(p *phase) { p.state, p.message, p.last = Failed, msg, &g })
		if finishErr == nil && len(applied) == 0 && errors.Is(applyErr, reconcile.ErrStalePlan) {
			return g, ErrStale
		}
		return g, nil
	}
	// The count is the plan's steps, the lines the person confirmed; applied
	// groups them by adapter.
	result := fmt.Sprintf("Applied %d plan steps.", len(c.plan.Steps))
	if len(c.plan.Steps) == 1 {
		result = "Applied 1 plan step."
	}
	if len(c.plan.Steps) == 0 {
		result = "Nothing to change; the generation was recorded."
	}
	if rollbackTo > 0 {
		result = fmt.Sprintf("Rolled back to generation %d. %s", rollbackTo, result)
	}
	if err := s.cfg.Records.Finish(context.WithoutCancel(ctx), g.ID, true, result); err != nil {
		// Everything applied but the pointer did not move: report it as failed.
		msg := "Applied, but recording the generation failed: " + err.Error()
		s.set(func(p *phase) { p.state, p.message, p.last = Failed, msg, &g })
		g.Status, g.Result = "failed", msg
		return g, nil
	}
	g.Status, g.Result = "applied", result
	graph := c.graph
	s.mu.Lock()
	s.graph = &graph
	s.mu.Unlock()
	s.retain(ctx, g)
	s.set(func(p *phase) { p.state, p.message, p.last, p.applied = Applied, result, &g, nil })
	return g, nil
}

// snapshot takes the pre-promote database snapshot for generation g and stores
// its reference on the generation. Its error aborts the promote.
func (s *Service) snapshot(ctx context.Context, g *Gen) error {
	if s.cfg.Snapshots == nil {
		return nil
	}
	ref, err := s.cfg.Snapshots.Snapshot(ctx, fmt.Sprintf("g%08d", g.Seq))
	if err != nil {
		return fmt.Errorf("take the pre-promote database snapshot: %w", err)
	}
	if ref != "" {
		if err := s.cfg.Records.SetSnapshot(ctx, g.ID, ref); err != nil {
			return fmt.Errorf("record the pre-promote database snapshot: %w", err)
		}
	}
	g.SnapshotRef = ref
	return nil
}

// retain deletes the snapshots beyond the newest SnapshotKeep, keeping the one
// of the current generation (which a failed promote leaves older) and the one
// just taken. A failure is logged: the promote itself is done.
func (s *Service) retain(ctx context.Context, g Gen) {
	if s.cfg.Snapshots == nil {
		return
	}
	keep := cmp.Or(s.cfg.SnapshotKeep, DefaultSnapshotKeep)
	protect := []string{g.SnapshotRef}
	cur, _, ok, err := s.cfg.Records.Current(ctx)
	if err != nil {
		// Without the current generation's snapshot reference, retention could
		// delete the one snapshot it must keep: skip it this time.
		s.log.Warn("promote: snapshot retention skipped, cannot read the current generation", "err", err)
		return
	}
	if ok {
		protect = append(protect, cur.SnapshotRef)
	}
	use, err := s.cfg.Snapshots.Prune(ctx, keep, protect)
	if err != nil {
		s.log.Warn("promote: snapshot retention", "err", err)
	}
	s.mu.Lock()
	s.snaps = &use
	s.mu.Unlock()
}

func failureText(err error, applied []string) string {
	msg := "Not promoted: " + err.Error() + "."
	if len(applied) > 0 {
		msg += " Applied before the failure: " + strings.Join(applied, "; ") + "."
	} else {
		msg += " Nothing was applied."
	}
	return msg + " Prod keeps serving the previous generation's routes."
}

// apply runs the adapters in order, then Publish. It returns what applied.
func (s *Service) apply(ctx context.Context, c *computed, confirm bool, note func(string)) (applied []string, err error) {
	// The snapshot may take time. Recheck before a site switch goes live.
	for _, ap := range c.adapters {
		if check, ok := ap.adapter.(reconcile.Preflighter); ok && len(ap.plan.Steps) != 0 {
			if err := check.Preflight(ctx, Env, ap.plan); err != nil {
				return nil, err
			}
		}
	}
	for _, ap := range c.adapters {
		if len(ap.plan.Steps) == 0 {
			continue
		}
		if err := ap.adapter.Apply(ctx, Env, ap.plan, confirm && ap.plan.Destructive()); err != nil {
			return applied, err
		}
		line := fmt.Sprintf("%s (%d step(s))", strings.Join(ap.adapter.Kinds(), ","), len(ap.plan.Steps))
		applied = append(applied, line)
		note(line)
	}
	if err := s.cfg.Publish(ctx, c.graph); err != nil {
		return applied, fmt.Errorf("publish: %w", err)
	}
	note("routes, permissions, users and logic")
	applied = append(applied, "routes, permissions, users and logic")
	return applied, nil
}

// Restore applies the generation the prod pointer names again, after a start:
// the files and tables are still there, but schedules, routes and the Data
// API live in memory. It never records a generation and never applies a
// destructive step. An adapter that cannot converge without one is left as it
// is and the status turns degraded, listing the pending steps; the routes and
// services of the generation are published all the same. A plan that needs one
// means prod diverged from its
// generation, which is reported and left alone.
func (s *Service) Restore(ctx context.Context) error {
	s.run.Lock()
	defer s.run.Unlock()
	cur, model, ok, err := s.cfg.Records.Current(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}
	if s.cfg.Decode == nil {
		return errors.New("promote: Config.Decode is required to restore")
	}
	snap, err := s.cfg.Decode(model, cur.Revision)
	if err != nil {
		return fmt.Errorf("promote: read generation %d: %w", cur.Seq, err)
	}
	s.rememberNames(snap)
	s.set(func(p *phase) { p.state, p.message = Restoring, "" })
	fail := func(err error) error {
		msg := fmt.Sprintf("Cannot restore generation %d: %v", cur.Seq, err)
		s.set(func(p *phase) { p.state, p.message = Failed, msg })
		return errors.New(msg)
	}
	// A generation keeps compiling with the stack it was applied with.
	stack := s.cfg.Stack
	stack.Version = cur.StackVersion
	graph, problems := compile.Compile(snap, stack, s.envView())
	if len(problems) > 0 {
		return fail(errors.New(problems[0].Message))
	}
	if len(graph.Incomplete) > 0 { // never promoted so; restoring would prune it
		return fail(errors.New(graph.Incomplete[0].Message))
	}
	c := &computed{graph: graph}
	var pending []Step
	resByKey := map[string]compile.Resource{}
	for _, r := range graph.Resources {
		resByKey[r.Key] = r
	}
	for _, a := range s.cfg.Adapters {
		var desired []compile.Resource
		for _, r := range graph.Resources {
			if slices.Contains(a.Kinds(), r.Kind) {
				desired = append(desired, r)
			}
		}
		// An adapter that cannot converge (it needs a destructive step, or
		// cannot even plan) is left as it is and reported; the routes and
		// services of the generation are published all the same.
		plan, err := a.Plan(ctx, Env, desired)
		if err != nil {
			pending = append(pending, Step{
				Key: strings.Join(a.Kinds(), ","), Action: "plan", Safety: reconcile.Disruptive.String(),
				Description: "Cannot check " + strings.Join(a.Kinds(), ", ") + " against generation " + fmt.Sprint(cur.Seq),
				Reason:      "Planning failed: " + err.Error(),
			})
			continue
		}
		if plan.Destructive() {
			// Every safe and disruptive step still applies; only the
			// destructive ones wait. The filtered plan keeps the adapter's
			// guard, as the contract of reconcile.Plan.Guard requires.
			kept := plan
			var held []reconcile.Step
			kept.Steps, held = restorable(plan.Steps)
			for _, st := range held {
				w := s.word(ctx, a, st, resByKey[st.Key], resByKey[st.Key].Key != "")
				if st.Safety == reconcile.Destructive {
					w.Reason = fmt.Sprintf("Not taken on a restart because it can lose data. %s Routes and services of generation %d still publish this block as that generation defines it. Promote to review and resolve it.", w.Reason, cur.Seq)
				} else {
					w.Reason = fmt.Sprintf("Waits for a destructive step on the same resource that a restart does not take. Promote to review and resolve it (generation %d).", cur.Seq)
				}
				pending = append(pending, w)
			}
			plan = kept
		}
		c.adapters = append(c.adapters, adapterPlan{a, plan})
	}
	for _, ap := range c.adapters {
		if len(ap.plan.Steps) == 0 {
			continue
		}
		if err := ap.adapter.Apply(ctx, Env, ap.plan, false); err != nil {
			pending = append(pending, Step{
				Key: strings.Join(ap.adapter.Kinds(), ","), Action: "apply", Safety: reconcile.Disruptive.String(),
				Description: "Apply " + strings.Join(ap.adapter.Kinds(), ", ") + " of generation " + fmt.Sprint(cur.Seq),
				Reason:      "It failed: " + err.Error(),
			})
		}
	}
	if err := s.cfg.Publish(ctx, graph); err != nil {
		return fail(fmt.Errorf("publish: %w", err))
	}
	s.mu.Lock()
	s.graph = &graph
	s.mu.Unlock()
	if len(pending) > 0 {
		msg := fmt.Sprintf("Prod serves generation %d, but %d step(s) could not be applied on restart.", cur.Seq, len(pending))
		s.set(func(p *phase) { p.state, p.message, p.pending = Degraded, msg, pending })
		return nil
	}
	s.set(func(p *phase) { p.state, p.message, p.pending = Idle, "", nil })
	return nil
}

// restorable splits a plan's steps for a restart: destructive steps are held,
// and so is every later step on the same resource or a resource below it,
// since it may depend on the held change (a rebuild after a column change).
// Steps on unrelated resources are kept in their original order.
func restorable(steps []reconcile.Step) (kept, held []reconcile.Step) {
	var blocked []string
	related := func(key string) bool {
		for _, b := range blocked {
			if key == b || strings.HasPrefix(key, b+"/") || strings.HasPrefix(b, key+"/") {
				return true
			}
		}
		return false
	}
	for _, st := range steps {
		if st.Safety == reconcile.Destructive || related(st.Key) {
			held = append(held, st)
			blocked = append(blocked, st.Key)
			continue
		}
		kept = append(kept, st)
	}
	return kept, held
}
