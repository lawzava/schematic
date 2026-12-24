// Package loop is the draft compile, plan and apply loop (M2.6).
//
// A caller reports every semantic model change with Notify. The loop waits for
// the burst to settle (Config.Debounce), reads the head snapshot, compiles it
// for the draft environment, asks each adapter for a plan, and applies the
// plans. Safe and disruptive steps apply on their own. A plan with a
// destructive step pauses the whole pass: nothing is applied, and the status
// shows the destructive steps with a plan ID. Confirm(id) approves exactly that
// plan; a stale ID is rejected. The loop never applies prod.
//
// An adapter that fails single resources (reconcile.ResourceErrors, the static
// adapter) fails only their blocks: the other blocks apply and publish, the
// pass shows failed, records no generation, and retries.
//
// A block that is still being edited (compile.Incomplete: a table without a
// column, a frontend without a source) and the blocks that wait for it show
// incomplete with what they miss. Everything else applies and publishes. An
// adapter keeps what an incomplete resource deployed before (it gets that
// resource's last applied version, so it plans no change), but Publish gets
// the current complete graph only: nothing incomplete is served, and no grant
// is ever broader than the current model. The pass shows incomplete and
// records no generation. A data-bearing resource that exists and turned
// incomplete fails its block instead, and keeps its data.
//
// The package consumes compile and reconcile only, so the boundary rules hold:
// it never imports model or llm. The caller converts the model to a
// compile.Snapshot (Config.Snapshot), supplies the kind registry inside that
// snapshot, and activates the non-adapter parts of a graph (routes, the Data
// API) in Config.Publish.
package loop

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// Env is the only environment the loop applies in MVP 2.
const Env = "draft"

// DefaultDebounce is how long the loop waits after the last change.
const DefaultDebounce = 500 * time.Millisecond

// maxWaitFactor bounds how long a steady stream of changes can postpone a pass.
const maxWaitFactor = 8

// ErrStale is returned by Confirm when the ID is not the plan waiting for
// confirmation now.
var ErrStale = errors.New("loop: no such plan is waiting for confirmation")

// State is the plan status of a block, and of the draft as a whole.
type State string

const (
	Pending  State = "pending"
	Applying State = "applying"
	Applied  State = "applied"
	Failed   State = "failed"
	Waiting  State = "waiting" // paused on destructive steps until confirmed
	// Incomplete: the block is still being edited (compile.Incomplete), or
	// waits for one that is. The draft applied everything else.
	Incomplete State = "incomplete"
)

// Step is a step of a pass that waits for confirmation. Confirming applies
// the whole pass, so the status lists every step it holds; Safety tells the
// destructive ones from the rest (issue #117).
type Step struct {
	Key         string `json:"key"`
	Action      string `json:"action"`
	Safety      string `json:"safety"`
	Description string `json:"description"`
}

// Block is the plan status of one block (a model node, or the former owner of
// a resource that is being removed).
type Block struct {
	ID string `json:"id"`
	// Name is the block's slug, as the last snapshot that had the block gave
	// it: a removed block whose steps wait is named too (issue #117).
	Name    string `json:"name,omitempty"`
	State   State  `json:"state"`
	Message string `json:"message,omitempty"`
	// Steps lists the destructive steps of a waiting block.
	Steps []Step `json:"steps,omitempty"`
}

// Status is the draft plan status. Seq grows with every change of the status.
type Status struct {
	Project  string  `json:"project"`
	Env      string  `json:"env"`
	Seq      int64   `json:"seq"`
	State    State   `json:"state"`
	Revision int64   `json:"revision"`
	PlanID   string  `json:"planId,omitempty"`
	Message  string  `json:"message,omitempty"`
	Blocks   []Block `json:"blocks"`
	// Stack is the stack version the draft runs (its pin), StackCurrent the
	// newest one this binary defines, and UpgradeAvailable says the pin is
	// older (M5.3). Empty until the first pass has read the pin.
	Stack            string `json:"stack,omitempty"`
	StackCurrent     string `json:"stackCurrent,omitempty"`
	UpgradeAvailable bool   `json:"upgradeAvailable,omitempty"`
	// UpgradePending says a stack upgrade to UpgradeTarget was asked for and
	// has not applied yet: its pass waits for a confirmation or failed. Stack
	// and UpgradeAvailable still describe the stack that applied.
	UpgradePending bool   `json:"upgradePending,omitempty"`
	UpgradeTarget  string `json:"upgradeTarget,omitempty"`
}

func (s Status) clone() Status {
	s.Blocks = slices.Clone(s.Blocks)
	if s.Blocks == nil {
		s.Blocks = []Block{}
	}
	for i := range s.Blocks {
		s.Blocks[i].Steps = slices.Clone(s.Blocks[i].Steps)
	}
	return s
}

// Build is the code build state of one block, as Config.Builds reports it:
// State is Pending while a build runs and Failed when one failed, with
// Message saying which step and why. Any other state means built.
type Build struct {
	Block   string
	State   State
	Message string
}

// Describer is implemented by adapters that can word a step for the user, for
// example "Drop table orders (120 rows)".
type Describer interface {
	Describe(ctx context.Context, env string, s reconcile.Step) string
}

// Config wires the loop.
type Config struct {
	Project string
	// Snapshot returns the head revision of the model as compiler input,
	// including the kind registry.
	Snapshot func(ctx context.Context) (compile.Snapshot, error)
	// Head returns the model's current head revision, cheaply. The loop checks
	// it right before a confirmed destructive step. When nil, Snapshot is read
	// instead.
	Head func(ctx context.Context) (int64, error)
	// Barrier runs fn while every model write waits (api.Live.PauseWrites).
	// The loop runs the head check and the destructive apply inside it, and
	// nothing else (fetches and safe applies stay outside). A nil Barrier
	// means no barrier, for tests. A Barrier error that fn did not cause
	// (for example a context timeout) fails the pass; it is retried.
	Barrier func(ctx context.Context, fn func() error) error
	// DataBarrier runs fn while every use of the draft's app data waits (the
	// Data API, logic, code nodes). Refresh swaps the data and re-plans inside
	// it. A nil DataBarrier means none, for tests.
	DataBarrier func(ctx context.Context, fn func() error) error
	// Stack is the newest stack this binary defines (its settings apply to
	// every stack). The draft compiles with its pin instead (see Pin), so a
	// newer binary changes nothing running; Upgrade moves the pin here.
	Stack compile.Stack
	// Pin keeps the draft's stack version across restarts. It may be nil: the
	// draft then always compiles with Stack and never has an upgrade.
	Pin PinStore
	// Record learns of every pass that applied, to record draft generations
	// (section 6.3). When set it keeps the pin as well (see Recorder). It may
	// be nil: the first apply then writes the pin through Pin.
	Record Recorder
	// EnvView is the draft environment's non-secret values.
	EnvView compile.EnvView
	// Adapters each receive the resources of their Kinds. They apply in this
	// order, so list the one most likely to fail first (a static source that
	// is fetched and unpacked before SQLite changes).
	Adapters []reconcile.Adapter
	// RetryBase and RetryMax bound the backoff of the retry pass that follows
	// a failure that may heal by itself. Defaults 2 s and 60 s. A model change
	// resets the backoff.
	RetryBase, RetryMax time.Duration
	// Publish runs after every adapter applied: it activates what is not an
	// adapter's (routes, the Data API). It may be nil.
	Publish func(ctx context.Context, g compile.ResourceGraph) error
	// Builds reports the code builds of what Publish activated last (the
	// step.code nodes of logic blocks compile in the background after a
	// publish). A block that builds reads pending, and the pass is not done
	// until its builds end; a failed build fails its block and the pass.
	// The caller calls BuildsChanged when a build ends. It must not block.
	// Nil means nothing builds.
	Builds func() []Build
	// Debounce defaults to DefaultDebounce.
	Debounce time.Duration
	// OnChange receives each new status. It must not block.
	OnChange func(Status)
	Logger   *slog.Logger
}

// Loop is the draft loop of one project.
type Loop struct {
	cfg  Config
	log  *slog.Logger
	kick chan struct{}

	// cycleMu serializes passes with Confirm. approved is the plan ID that
	// the running pass may apply; guarded by cycleMu.
	cycleMu  sync.Mutex
	approved string
	// consumed is set when an approved destructive apply was started.
	consumed bool
	// retry is set by a pass that failed in a way that may heal by itself;
	// rearm tells Run to arm the retry timer when Confirm ran that pass.

	rearm chan struct{}

	mu     sync.Mutex
	status Status
	// pin is the stack version the draft runs; pinLoaded says it was read from
	// cfg.Pin, pinSaved that cfg.Pin holds it. Written under cycleMu and mu.
	pin                 string
	pinLoaded, pinSaved bool
	// target is the stack an upgrade asked for until a pass applies and
	// records it (Config.Record only); passes compile with it meanwhile, and
	// pin stays the applied stack. Written under cycleMu and mu.
	target string
	// pending is a pass that applied but could not be recorded. It is
	// recorded before any newer pass runs, and only dropped once recorded.
	// Guarded by cycleMu.
	pending *AppliedPass
	// deployed is what the adapters last applied: the adapter resources of
	// the last pass that published. An adapter gets an incomplete resource
	// again as it was there (see withKept). Guarded by cycleMu.
	deployed compile.ResourceGraph
	// names is the slug of every top-level block a pass has seen, for
	// Block.Name. Guarded by cycleMu.
	names map[string]string
	// awaiting is the pass that published and waits for its code builds
	// (Config.Builds); a newer pass or the recording of this one drops it.
	// built wakes Run when a build ended. Guarded by cycleMu.
	awaiting *published
	built    chan struct{}
}

// New validates cfg and returns a loop that has not started.
func New(cfg Config) (*Loop, error) {
	if cfg.Snapshot == nil {
		return nil, errors.New("loop: Config.Snapshot is required")
	}
	if cfg.Debounce <= 0 {
		cfg.Debounce = DefaultDebounce
	}
	if cfg.RetryBase <= 0 {
		cfg.RetryBase = 2 * time.Second
	}
	if cfg.RetryMax <= 0 {
		cfg.RetryMax = 60 * time.Second
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	return &Loop{
		cfg: cfg, log: log, kick: make(chan struct{}, 1), rearm: make(chan struct{}, 1), built: make(chan struct{}, 1),
		status: Status{Project: cfg.Project, Env: Env, State: Pending, Blocks: []Block{}},
	}, nil
}

// Notify reports a semantic change. It never blocks; calls in a burst are
// coalesced into one pass.
func (l *Loop) Notify() {
	select {
	case l.kick <- struct{}{}:
	default:
	}
}

// BuildsChanged reports that a code build of the published graph ended (see
// Config.Builds). It never blocks; the loop reads Config.Builds again.
func (l *Loop) BuildsChanged() {
	select {
	case l.built <- struct{}{}:
	default:
	}
}

// Status returns a copy of the current status.
func (l *Loop) Status() Status {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.view()
}

// view is the status with the stack fields filled in. The caller holds l.mu.
func (l *Loop) view() Status {
	out := l.status.clone()
	if l.pinLoaded {
		out.Stack, out.StackCurrent = l.pin, l.cfg.Stack.Version
		out.UpgradeAvailable = l.upgradable(l.pin)
		out.UpgradePending, out.UpgradeTarget = l.target != "", l.target
	}
	return out
}

// Run applies the model as it is now, then follows Notify until ctx ends.
func (l *Loop) Run(ctx context.Context) {
	l.Notify()
	var backoff time.Duration
	var timer *time.Timer
	var retryC <-chan time.Time
	disarm := func() {
		if timer != nil {
			timer.Stop()
		}
		timer, retryC = nil, nil
	}
	arm := func() {
		disarm()
		backoff = nextBackoff(backoff, l.cfg.RetryBase, l.cfg.RetryMax)
		timer = time.NewTimer(backoff)
		retryC = timer.C
	}
	defer disarm()
	for {
		select {
		case <-ctx.Done():
			return
		case <-l.kick:
			// A model change: start over, with a fresh backoff.
			disarm()
			backoff = 0
			l.markPending()
			if !l.settle(ctx) {
				return
			}
		case <-retryC:
			retryC = nil
		case <-l.rearm:
			// Confirm ran a pass that failed in a way that may heal.
			arm()
			continue
		case <-l.built:
			// A code build ended: the pass that waits for it may be done.
			// Its own retry, if any, is armed already.
			if l.concludeBuilds(ctx) && retryC == nil {
				arm()
			}
			continue
		}
		if l.runPass(ctx) {
			arm()
		} else {
			backoff = 0
		}
	}
}

// settle waits until no change arrived for the debounce period, or for
// maxWaitFactor periods in total. It reports false when ctx ended.
func (l *Loop) settle(ctx context.Context) bool {
	timer := time.NewTimer(l.cfg.Debounce)
	defer timer.Stop()
	limit := time.Now().Add(maxWaitFactor * l.cfg.Debounce)
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer.C:
			return true
		case <-l.kick:
			if time.Now().Before(limit) {
				timer.Reset(l.cfg.Debounce)
			}
		}
	}
}

// markPending shows that a change awaits its pass, unless a destructive plan
// waits (its dialog should not flicker).
func (l *Loop) markPending() {
	l.update(func(s *Status) bool {
		if s.State == Waiting || s.State == Pending {
			return false
		}
		s.State = Pending
		return true
	})
}

// update changes the status under the lock and reports it when fn says so.
func (l *Loop) update(fn func(*Status) bool) {
	l.mu.Lock()
	if !fn(&l.status) {
		l.mu.Unlock()
		return
	}
	l.status.Seq++
	out := l.view()
	l.mu.Unlock()
	if l.cfg.OnChange != nil {
		l.cfg.OnChange(out)
	}
}

// set replaces the status wholesale.
func (l *Loop) set(state State, rev int64, planID, message string, blocks map[string]*Block) {
	list := make([]Block, 0, len(blocks))
	for _, b := range blocks {
		b.Name = l.names[b.ID]
		list = append(list, *b)
	}
	slices.SortFunc(list, func(a, b Block) int { return cmp.Compare(a.ID, b.ID) })
	l.update(func(s *Status) bool {
		s.State, s.Revision, s.PlanID, s.Message, s.Blocks = state, rev, planID, message, list
		return true
	})
}

// Confirm approves the destructive plan with the given ID and runs a pass that
// applies it. It returns ErrStale when that plan is not the one waiting.
func (l *Loop) Confirm(ctx context.Context, planID string) error {
	l.cycleMu.Lock()
	defer l.cycleMu.Unlock()
	if st := l.Status(); st.State != Waiting || planID == "" || st.PlanID != planID {
		return ErrStale
	}
	// The pass reads the model again and plans from it. The approval holds
	// only if that plan has the same id (the same revision, guards and steps).
	l.approved, l.consumed = planID, false
	defer func() { l.approved = "" }()
	if l.pass(ctx) {
		select {
		case l.rearm <- struct{}{}:
		default:
		}
	}
	if !l.consumed {
		// The model or the plan moved on: a different plan waits now, or none.
		return ErrStale
	}
	return nil
}

// runPass runs one pass and reports whether a retry is due.
func (l *Loop) runPass(ctx context.Context) bool {
	l.cycleMu.Lock()
	defer l.cycleMu.Unlock()
	if retry, done := l.retryRecord(ctx); done {
		return retry
	}
	return l.pass(ctx)
}

type adapterPlan struct {
	adapter reconcile.Adapter
	plan    reconcile.Plan
	owners  []string // owners of the resources this adapter handles
}

// blockOwner is the block part of a resource key (owner/name).
func blockOwner(key string) string {
	owner, _, _ := strings.Cut(key, "/")
	return owner
}

// pass is one compile, plan, apply run. The caller holds cycleMu. It reports
// whether a failure may heal by itself (a transient error), so a retry is due.
func (l *Loop) pass(ctx context.Context) (retry bool) {
	// The builds an earlier publish started no longer decide any status.
	l.awaiting = nil
	if l.recordPending(ctx) != nil {
		return true // a newer pass waits until the applied one is recorded
	}
	snap, err := l.cfg.Snapshot(ctx)
	if err != nil {
		l.log.Warn("draft loop: read model", "err", err)
		l.update(func(s *Status) bool {
			s.State, s.Message = Failed, "Cannot read the model: "+err.Error()
			return true
		})
		return true
	}
	rev := snap.Revision
	if l.names == nil {
		l.names = map[string]string{}
	}
	for _, n := range snap.Nodes {
		if n.ParentID == "" && n.Slug != "" {
			l.names[n.ID] = n.Slug
		}
	}
	stack, err := l.compileStack(ctx)
	if err != nil {
		l.log.Warn("draft loop: read stack pin", "err", err)
		l.update(func(s *Status) bool {
			s.State, s.Message = Failed, "Cannot read the stack version: "+err.Error()
			return true
		})
		return true
	}
	graph, problems := compile.Compile(snap, stack, l.envView())
	if len(problems) > 0 {
		// A partial graph could prune data, so nothing is planned.
		blocks := map[string]*Block{}
		overall := ""
		for _, p := range problems {
			if p.NodeID == "" {
				overall = cmp.Or(overall, p.Message)
				continue
			}
			b := blocks[p.NodeID]
			if b == nil {
				b = &Block{ID: p.NodeID, State: Failed}
				blocks[p.NodeID] = b
			}
			b.Message = strings.TrimSpace(b.Message + " " + p.Message)
		}
		if overall == "" && len(blocks) == 0 {
			overall = "The model does not compile."
		}
		l.set(Failed, rev, "", overall, blocks)
		return false // only a model change can fix it
	}

	// Incomplete resources (issue #113) are not in the graph: their blocks
	// are still being edited, and say what is missing. What they deployed
	// before stays: applying, the graph the adapters get, holds the last
	// applied version of each adapter resource among them (kept), so the
	// adapters plan no change. Publish gets graph, the current complete
	// resources only: a retained version is never served, and grants
	// (access policies, auth bindings, logic links) are never retained.
	adapterKinds := map[string]bool{}
	for _, a := range l.cfg.Adapters {
		for _, k := range a.Kinds() {
			adapterKinds[k] = true
		}
	}
	applying := withKept(graph, l.deployed, adapterKinds)
	incomplete := map[string]compile.Incomplete{}
	for _, inc := range graph.Incomplete {
		incomplete[inc.Key] = inc
	}
	kept := map[string]bool{}
	blocks := map[string]*Block{}
	ownerOf := map[string]string{} // resource key to block
	for _, r := range applying.Resources {
		blocks[r.Owner] = &Block{ID: r.Owner, State: Applied}
		ownerOf[r.Key] = r.Owner
		if _, ok := incomplete[r.Key]; ok {
			kept[r.Key] = true
		}
	}
	ensure := func(id string) *Block {
		b := blocks[id]
		if b == nil {
			b = &Block{ID: id, State: Applied}
			blocks[id] = b
		}
		return b
	}
	for _, inc := range graph.Incomplete {
		ownerOf[inc.Key] = inc.Owner
		ensure(inc.Owner)
	}
	// setBlocks sets the status of this pass, with the incomplete blocks.
	setBlocks := func(state State, planID, message string) {
		markIncomplete(blocks, graph.Incomplete)
		l.set(state, rev, planID, message, blocks)
	}

	// isolated is set when an adapter failed single resources only
	// (reconcile.ResourceErrors): their blocks fail, every other block still
	// applies and publishes, and the pass records nothing and retries.
	var isolated bool
	failResources := func(prefix string, re reconcile.ResourceErrors) {
		isolated = true
		for key, err := range re {
			b := ensure(cmp.Or(ownerOf[key], blockOwner(key)))
			b.State, b.Message = Failed, prefix+err.Error()
		}
	}

	var plans []adapterPlan
	var planFailed bool
	handled := map[string]bool{}
	for _, a := range l.cfg.Adapters {
		var desired []compile.Resource
		var owners []string
		for _, r := range applying.Resources {
			if slices.Contains(a.Kinds(), r.Kind) {
				desired = append(desired, r)
				handled[r.Key] = true
				if !slices.Contains(owners, r.Owner) {
					owners = append(owners, r.Owner)
				}
			}
		}
		plan, err := a.Plan(ctx, Env, desired)
		var re reconcile.ResourceErrors
		if errors.As(err, &re) {
			l.log.Warn("draft loop: plan", "err", err)
			failResources("Cannot plan: ", re)
			err = nil
		}
		if err != nil {
			planFailed = true
			for _, o := range owners {
				b := ensure(o)
				b.State, b.Message = Failed, "Cannot plan: "+err.Error()
			}
			if len(owners) == 0 {
				l.log.Warn("draft loop: plan", "err", err)
			}
			continue
		}
		// Before the first publish (after a start) an incomplete resource
		// has no last version, and an adapter that has it plans to remove
		// it. A destructive removal is dropped, so its data stays (kept);
		// the plan keeps its guard, as the contract of reconcile.Plan.Guard
		// requires (SQLite applies such a plan, as a restore does). Any other
		// removal applies: the block is not served until it is complete.
		plan.Steps = slices.DeleteFunc(slices.Clone(plan.Steps), func(s reconcile.Step) bool {
			if _, ok := incomplete[s.Key]; ok && s.Safety == reconcile.Destructive {
				kept[s.Key] = true
				return true
			}
			return false
		})
		plans = append(plans, adapterPlan{a, plan, owners})
		for _, s := range plan.Steps {
			if b := ensure(blockOwner(s.Key)); b.State == Applied {
				b.State = Pending
			}
		}
	}
	if planFailed {
		setBlocks(Failed, "", planMessage(blocks))
		return true
	}
	// A data-bearing resource that exists and turned incomplete (every column
	// of a table was removed) is not an editing state: its block fails, and
	// it stays as it is with its data. Only a model change can fix it.
	keptData := false
	for _, key := range slices.Sorted(maps.Keys(kept)) {
		inc := incomplete[key]
		if inc.Safety == nil || !inc.Safety.DataBearing {
			continue
		}
		keptData = true
		b := ensure(inc.Owner)
		b.State = Failed
		b.Message = strings.TrimSpace(b.Message + " " + inc.Message + " It holds data, so the draft keeps it and its data but does not serve it: add what is missing, or delete it to remove it.")
	}

	// A destructive step pauses the whole pass: SQLite applies a plan as one
	// transaction, and a safe step may rely on the order of the others.
	var destructive []reconcile.Step
	described := map[string]string{}
	for _, ap := range plans {
		for _, s := range ap.plan.Steps {
			if s.Safety != reconcile.Destructive {
				continue
			}
			destructive = append(destructive, s)
			described[s.Key+"\x00"+s.Action] = describe(ctx, ap.adapter, s)
		}
	}
	// The id covers the whole plan: the revision, every adapter's guard and
	// every step, so any change invalidates an approval.
	id := planID(rev, plans, stack.Version, graphHash(applying))
	if len(destructive) > 0 {
		if l.approved != id {
			// Confirming applies the whole pass: every step it holds is
			// listed with its safety (issue #117), the destructive ones on
			// blocks that wait, the others on blocks that are paused.
			for _, ap := range plans {
				for _, s := range ap.plan.Steps {
					b := ensure(blockOwner(s.Key))
					if s.Safety == reconcile.Destructive {
						b.State = Waiting
						b.Message = "Waiting for you to confirm destructive changes."
					}
					b.Steps = append(b.Steps, Step{Key: s.Key, Action: s.Action, Safety: s.Safety.String(), Description: cmp.Or(described[s.Key+"\x00"+s.Action], describe(ctx, ap.adapter, s))})
				}
			}
			// Publish runs after the adapters and stops serving what the
			// model dropped (routes, grants, logic). Known only once a pass
			// published since the start.
			for _, s := range stoppedByPublish(l.deployed, graph, adapterKinds) {
				b := ensure(blockOwner(s.Key))
				b.Steps = append(b.Steps, s)
			}
			for _, b := range blocks {
				if b.State == Pending {
					b.Message = "Paused until the destructive changes are confirmed."
				}
			}
			setBlocks(Waiting, id, "")
			return false
		}
	}
	confirm := len(destructive) > 0 && l.approved == id

	setBlocks(Pending, "", "")
	for _, ap := range plans {
		if len(ap.plan.Steps) == 0 {
			continue
		}
		owners := stepOwners(ap.plan.Steps)
		destructiveStep := confirm && ap.plan.Destructive()
		var headErr, applyErr error
		var moved bool
		run := func() error {
			if destructiveStep {
				// The approval is for the model as planned. Check the head
				// right before the destructive step, inside the barrier so no
				// write lands between the check and the apply.
				head, err := l.head(ctx)
				if err != nil {
					headErr = err
					return nil
				}
				if head != rev {
					moved = true
					return nil
				}
				l.consumed = true
			}
			for _, o := range owners {
				if blocks[o].State != Failed {
					blocks[o].State = Applying
				}
			}
			l.set(Applying, rev, "", "", blocks)
			applyErr = ap.adapter.Apply(ctx, Env, ap.plan, destructiveStep)
			return nil
		}
		if destructiveStep && l.cfg.Barrier != nil {
			// Only the destructive apply runs with writes paused.
			if err := l.cfg.Barrier(ctx, run); err != nil {
				l.log.Warn("draft loop: pause writes", "err", err)
				l.update(func(s *Status) bool {
					s.State, s.Message = Failed, "Cannot pause model writes: "+err.Error()
					return true
				})
				return true
			}
		} else {
			_ = run()
		}
		if headErr != nil {
			l.log.Warn("draft loop: read head", "err", headErr)
			l.update(func(s *Status) bool {
				s.State, s.Message = Failed, "Cannot read the model: "+headErr.Error()
				return true
			})
			return true
		}
		if moved {
			// The model moved on: plan again from it. The approval is
			// dropped, so a destructive plan waits for a new confirmation.
			l.approved = ""
			return l.pass(ctx)
		}
		var re reconcile.ResourceErrors
		if errors.As(applyErr, &re) {
			l.log.Warn("draft loop: apply", "err", applyErr)
			failResources("", re)
			applyErr = nil
		}
		if err := applyErr; err != nil {
			l.log.Warn("draft loop: apply", "err", err)
			for _, b := range blocks {
				if b.State == Pending {
					b.Message = "Not applied: another block failed."
				}
			}
			for _, o := range owners {
				blocks[o].State, blocks[o].Message = Failed, err.Error()
			}
			setBlocks(Failed, "", "")
			return true
		}
		for _, o := range owners {
			if blocks[o].State != Failed {
				blocks[o].State = Applied
			}
		}
	}
	for _, b := range blocks {
		if b.State == Pending { // a step planned by an adapter that had nothing to apply
			b.State = Applied
		}
	}

	if l.cfg.Publish != nil {
		if err := l.cfg.Publish(ctx, graph); err != nil {
			l.log.Warn("draft loop: publish", "err", err)
			failed := false
			for _, r := range graph.Resources {
				if !handled[r.Key] {
					blocks[r.Owner].State, blocks[r.Owner].Message = Failed, "Cannot publish: "+err.Error()
					failed = true
				}
			}
			msg := ""
			if !failed {
				msg = "Cannot publish: " + err.Error()
			}
			setBlocks(Failed, "", msg)
			return true
		}
	}
	l.deployed = applying
	return l.conclude(ctx, &published{
		snap: snap, stack: stack.Version, plans: plans, described: described, blocks: blocks,
		incomplete: graph.Incomplete, isolated: isolated, keptData: keptData,
	})
}

// published is a pass that applied and published: what concluding it needs
// once the code builds that the publish started have ended.
type published struct {
	snap      compile.Snapshot
	stack     string
	plans     []adapterPlan
	described map[string]string
	// blocks are the block states the pass ended with, before builds.
	blocks             map[string]*Block
	incomplete         []compile.Incomplete
	isolated, keptData bool
}

// concludeBuilds concludes the pass that waits for its builds, if any. It
// reports whether a retry is due.
func (l *Loop) concludeBuilds(ctx context.Context) bool {
	l.cycleMu.Lock()
	defer l.cycleMu.Unlock()
	if l.awaiting == nil {
		return false
	}
	return l.conclude(ctx, l.awaiting)
}

// conclude sets the outcome of a pass that published, with the state of the
// code builds its publish started (Config.Builds). While a build runs, its
// block and the pass read pending and the pass waits (awaiting) for
// BuildsChanged: a slow build never holds the loop. A failed build fails its
// block and the pass, which records no generation; only a model change can
// fix it. The caller holds cycleMu. It reports whether a retry is due.
func (l *Loop) conclude(ctx context.Context, p *published) (retry bool) {
	blocks := make(map[string]*Block, len(p.blocks))
	for id, b := range p.blocks {
		c := *b
		c.Steps = slices.Clone(b.Steps)
		blocks[id] = &c
	}
	building, buildFailed := false, false
	if l.cfg.Builds != nil {
		for _, bs := range l.cfg.Builds() {
			b := blocks[bs.Block]
			if b == nil || b.State == Failed {
				continue
			}
			switch bs.State {
			case Pending:
				b.State, b.Message, building = Pending, bs.Message, true
			case Failed:
				b.State, b.Message, buildFailed = Failed, bs.Message, true
			}
		}
	}
	markIncomplete(blocks, p.incomplete)
	rev := p.snap.Revision
	l.awaiting = nil
	switch {
	case building:
		// What applied is served; the pass is done once every build ended.
		l.awaiting = p
		l.set(Pending, rev, "", "", blocks)
		return p.isolated
	case p.isolated || p.keptData || buildFailed:
		// The healthy blocks run and are served; the pass is not a draft
		// generation until every block applied. Only a resource failure may
		// heal by itself. A later build change may still conclude it again.
		l.awaiting = p
		l.set(Failed, rev, "", "", blocks)
		return p.isolated
	case len(p.incomplete) > 0:
		// Everything complete applied and is served. Like a failed pass, an
		// incomplete one is not a draft generation: the model it compiled is
		// not what runs. The pass that completes the model records one.
		l.awaiting = p
		l.set(Incomplete, rev, "", "", blocks)
		return false
	}
	l.mu.Lock()
	from := l.pin // the applied stack; passPlan words an upgrade from it
	l.mu.Unlock()
	plan, result := passPlan(p.snap, from, p.stack, p.plans, p.described)
	applied := AppliedPass{Revision: rev, StackVersion: p.stack, Plan: plan, Result: result}
	if err := l.record(ctx, applied); err != nil {
		l.recordFailed(applied, err, blocks)
		return true
	}
	l.set(Applied, rev, "", "", blocks)
	return false
}

// markIncomplete shows each incomplete resource on its block: a block that
// applied everything else reads incomplete, with what it misses or waits for.
// A block in any other state keeps it.
func markIncomplete(blocks map[string]*Block, incomplete []compile.Incomplete) {
	for _, inc := range incomplete {
		b := blocks[inc.Owner]
		if b == nil {
			continue
		}
		switch b.State {
		case Applied:
			b.State, b.Message = Incomplete, inc.Message
		case Incomplete:
			if !strings.Contains(b.Message, inc.Message) {
				b.Message += " " + inc.Message
			}
		}
	}
}

// withKept is g with, for each incomplete resource of a kind in kinds (the
// adapters'), the version last had: an adapter keeps what a block that is
// being edited deployed (a table and its rows, a site, a schedule). Any other
// kind is never kept: a route, a permission or logic runs only as the
// current model says, or not at all.
func withKept(g, last compile.ResourceGraph, kinds map[string]bool) compile.ResourceGraph {
	if len(g.Incomplete) == 0 {
		return g
	}
	waiting := map[string]bool{}
	for _, inc := range g.Incomplete {
		waiting[inc.Key] = true
	}
	out := g
	out.Resources = slices.Clone(g.Resources)
	out.Edges = slices.Clone(g.Edges)
	have := map[string]bool{}
	for _, r := range out.Resources {
		have[r.Key] = true
	}
	for _, r := range last.Resources {
		if waiting[r.Key] && kinds[r.Kind] && !have[r.Key] {
			out.Resources = append(out.Resources, r)
		}
	}
	slices.SortFunc(out.Resources, func(a, b compile.Resource) int { return cmp.Compare(a.Key, b.Key) })
	return out
}

// head returns the current head revision of the model.
func (l *Loop) head(ctx context.Context) (int64, error) {
	if l.cfg.Head != nil {
		return l.cfg.Head(ctx)
	}
	s, err := l.cfg.Snapshot(ctx)
	return s.Revision, err
}

// nextBackoff doubles cur from base up to max.
func nextBackoff(cur, base, max time.Duration) time.Duration {
	if cur <= 0 {
		return min(base, max)
	}
	return min(cur*2, max)
}

func (l *Loop) envView() compile.EnvView {
	v := l.cfg.EnvView
	v.Name = Env
	return v
}

// stoppedByPublish lists what the next publish stops serving: resources no
// adapter owns that were published (last) and are not in graph, one line per
// block and wording. Empty until a pass has published since the start.
func stoppedByPublish(last, graph compile.ResourceGraph, adapterKinds map[string]bool) []Step {
	want := map[string]bool{}
	for _, r := range graph.Resources {
		want[r.Key] = true
	}
	seen := map[string]bool{}
	var out []Step
	for _, o := range last.Resources {
		if want[o.Key] || adapterKinds[o.Kind] {
			continue
		}
		var text string
		switch o.Kind {
		case "route":
			var spec struct{ PathPrefix string }
			_ = json.Unmarshal(o.Spec, &spec)
			text = strings.TrimSpace("Stop serving the address " + spec.PathPrefix)
		case "access.policy":
			text = "Remove an access grant"
		case "auth.binding":
			text = "Remove sign-in"
		case "users.auth":
			text = "Remove the users block (its users database file is kept)"
		case "logic.graph", "logic.step", "event.trigger":
			text = "Stop the logic"
		case "integration.preset":
			text = "Remove the integration"
		default:
			text = "Remove " + o.Kind
		}
		if k := o.Owner + "\x00" + text; !seen[k] {
			seen[k] = true
			out = append(out, Step{Key: o.Key, Action: "publish", Safety: reconcile.Disruptive.String(), Description: text})
		}
	}
	return out
}

// describe words a step of a paused pass for the confirmation dialog: the
// adapter's own words when it has them, else a sentence for the action.
func describe(ctx context.Context, a reconcile.Adapter, s reconcile.Step) string {
	desc := s.Detail
	if d, ok := a.(Describer); ok {
		desc = d.Describe(ctx, Env, s)
	}
	if desc != "" && !strings.HasPrefix(desc, "{") {
		return desc
	}
	switch s.Action {
	case "deploy":
		return "Deploy the site files"
	case "remove":
		return "Remove the site files; the site stops being served"
	}
	return s.Action + " " + s.Key
}

// planMessage is the overall message of a failed pass when no block carries
// the failure.
func planMessage(blocks map[string]*Block) string {
	for _, b := range blocks {
		if b.State == Failed {
			return ""
		}
	}
	return "Cannot plan the draft."
}

// stepOwners returns the distinct block IDs of the steps, sorted.
func stepOwners(steps []reconcile.Step) []string {
	var out []string
	for _, s := range steps {
		if o := blockOwner(s.Key); !slices.Contains(out, o) {
			out = append(out, o)
		}
	}
	slices.Sort(out)
	return out
}

// planID identifies the complete plan: the model revision it was built from,
// and for every adapter its guard and every step, safe or not. Approving an
// ID approves exactly that plan. bind adds what else the pass will do: the
// pinned stack version and a hash of the graph it publishes (see graphHash).
func planID(rev int64, plans []adapterPlan, bind ...string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%d", Env, rev)
	for _, b := range bind {
		fmt.Fprintf(h, "\x00bind\x00%s", b)
	}
	for i, ap := range plans {
		fmt.Fprintf(h, "\x00adapter\x00%d\x00%s", i, ap.plan.Guard)
		for _, s := range ap.plan.Steps {
			fmt.Fprintf(h, "\x00step\x00%s\x00%s\x00%d\x00%s", s.Key, s.Action, s.Safety, s.Detail)
			if s.Guard != "" {
				fmt.Fprintf(h, "\x00guard\x00%s", s.Guard)
			}
			for _, q := range s.SQL {
				fmt.Fprintf(h, "\x00%s", q)
			}
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}
