// Package cron reconciles schedule triggers into an in-process scheduler
// (gocron v2, docs/stack.md "Schedule triggers"). The adapter registers jobs
// inside the schematic binary, never in the operating system's cron. A job
// calls Options.Fire with the logic block and trigger it belongs to; the
// logic executor decides what to run.
//
// An Adapter serves one environment (Options.Env, draft by default; M5.1 adds
// a second one for prod). Adding
// a schedule is safe. Changing or removing one is disruptive: the job stops or
// is replaced, which interrupts nothing that holds data, so it is never
// destructive and needs no confirmation.
//
// The package consumes compile.Resource only. It never imports model or llm.
package cron

import (
	"bytes"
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
	"time"
	_ "time/tzdata" // zone names work in a container without a zone database

	"github.com/go-co-op/gocron/v2"
	"github.com/jonboulle/clockwork"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

const (
	kind = "schedule"

	// maxPending bounds the plans kept for Apply.
	maxPending = 16
)

// Options configure the adapter.
type Options struct {
	// Env is the environment this adapter serves: "draft" (the default) or
	// "prod" (M5.1). Each environment has an adapter, and a scheduler, of its
	// own.
	Env string
	// Clock drives the scheduler. Default is the real clock; tests pass a
	// clockwork fake clock.
	Clock clockwork.Clock
	// Fire runs when a schedule is due. It runs on the scheduler's goroutine,
	// and a job whose previous run has not finished is skipped, not queued.
	Fire   func(ctx context.Context, logic, trigger string, generation uint64)
	Logger *slog.Logger
}

// Adapter holds the registered schedules of the draft environment.
type Adapter struct {
	opts  Options
	env   string
	log   *slog.Logger
	sched gocron.Scheduler

	mu      sync.Mutex
	jobs    map[string]*registered
	pending []pendingPlan
	staged  *staged
	// stagedSeq numbers the stagings; generation is the logic model number of
	// the last Activate.
	stagedSeq  int
	generation uint64
}

var _ reconcile.Adapter = (*Adapter)(nil)

type registered struct {
	resource compile.Resource
	spec     spec
	job      gocron.Job
}

type spec struct {
	Cron    string `json:"cron"`
	TZ      string `json:"tz"`
	Logic   string `json:"logic"`
	Trigger string `json:"trigger"`
}

// pendingPlan remembers what a plan wants, so Apply needs nothing but the
// plan's guard. observed is the state the plan was made against.
type pendingPlan struct {
	guard    string
	observed string
	desired  map[string]*registered
	steps    []reconcile.Step
}

// New starts the scheduler. Close it when the adapter is no longer needed.
func New(opts Options) (*Adapter, error) {
	if opts.Fire == nil {
		return nil, errors.New("cron: Options.Fire is required")
	}
	if opts.Env == "" {
		opts.Env = "draft"
	}
	if opts.Env != "draft" && opts.Env != "prod" {
		return nil, fmt.Errorf("cron: environment must be draft or prod, got %q", opts.Env)
	}
	if opts.Clock == nil {
		opts.Clock = clockwork.NewRealClock()
	}
	log := opts.Logger
	if log == nil {
		log = slog.Default()
	}
	s, err := gocron.NewScheduler(gocron.WithClock(opts.Clock), gocron.WithLocation(time.UTC))
	if err != nil {
		return nil, err
	}
	s.Start()
	return &Adapter{opts: opts, env: opts.Env, log: log, sched: s, jobs: map[string]*registered{}}, nil
}

// Close stops the scheduler. Registered schedules stop firing.
func (a *Adapter) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sched.Shutdown()
}

func (a *Adapter) Kinds() []string { return []string{kind} }

func (a *Adapter) checkEnv(e string) error {
	if e != a.env {
		return fmt.Errorf("cron: this adapter runs the schedules of the %s environment only (got %q)", a.env, e)
	}
	return nil
}

func (a *Adapter) Observe(_ context.Context, e string) ([]compile.Resource, error) {
	if err := a.checkEnv(e); err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.observedLocked(), nil
}

func (a *Adapter) observedLocked() []compile.Resource {
	out := make([]compile.Resource, 0, len(a.jobs))
	for _, j := range a.jobs {
		out = append(out, j.resource)
	}
	slices.SortFunc(out, func(x, y compile.Resource) int { return cmp.Compare(x.Key, y.Key) })
	return out
}

// parse validates a desired schedule resource. The cron expression is checked
// by the scheduler's own parser on a throwaway scheduler.
func (a *Adapter) parse(r compile.Resource) (*registered, error) {
	if r.Kind != kind {
		return nil, fmt.Errorf("cron: %s is a %q resource, not a schedule", r.Key, r.Kind)
	}
	var s spec
	if err := json.Unmarshal(r.Spec, &s); err != nil {
		return nil, fmt.Errorf("cron: %s: %w", r.Key, err)
	}
	if strings.TrimSpace(s.Cron) == "" || s.Logic == "" || s.Trigger == "" {
		return nil, fmt.Errorf("cron: %s needs a cron expression, a logic block and a trigger", r.Key)
	}
	if s.TZ == "" {
		s.TZ = "UTC"
	}
	if _, err := time.LoadLocation(s.TZ); err != nil {
		return nil, fmt.Errorf("cron: %s: unknown time zone %q", r.Key, s.TZ)
	}
	check, err := gocron.NewScheduler(gocron.WithClock(a.opts.Clock))
	if err != nil {
		return nil, err
	}
	defer check.Shutdown()
	if _, err := check.NewJob(gocron.CronJob(definition(s), false), gocron.NewTask(func() {})); err != nil {
		return nil, fmt.Errorf("cron: %s: invalid cron expression %q", r.Key, s.Cron)
	}
	canon, err := canonical(r.Spec)
	if err != nil {
		return nil, fmt.Errorf("cron: %s: %w", r.Key, err)
	}
	r.Spec = canon
	return &registered{resource: r, spec: s}, nil
}

// definition is the cron text with its zone, in the scheduler's syntax.
func definition(s spec) string {
	if s.TZ == "" || s.TZ == "UTC" {
		return "CRON_TZ=UTC " + s.Cron
	}
	return "CRON_TZ=" + s.TZ + " " + s.Cron
}

func canonical(raw json.RawMessage) (json.RawMessage, error) {
	var v any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v) // encoding/json sorts object keys
}

func (a *Adapter) Plan(_ context.Context, e string, desired []compile.Resource) (reconcile.Plan, error) {
	p := reconcile.Plan{Env: e, Steps: []reconcile.Step{}}
	if err := a.checkEnv(e); err != nil {
		return p, err
	}
	want := map[string]*registered{}
	for _, r := range desired {
		parsed, err := a.parse(r)
		if err != nil {
			return p, err
		}
		if want[r.Key] != nil {
			return p, fmt.Errorf("cron: duplicate resource key %s", r.Key)
		}
		want[r.Key] = parsed
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	keys := map[string]bool{}
	for k := range want {
		keys[k] = true
	}
	for k := range a.jobs {
		keys[k] = true
	}
	order := make([]string, 0, len(keys))
	for k := range keys {
		order = append(order, k)
	}
	slices.Sort(order)
	for _, key := range order {
		have, now := a.jobs[key], want[key]
		switch {
		case have == nil:
			p.Steps = append(p.Steps, reconcile.Step{Key: key, Action: "register", Safety: reconcile.Safe,
				Detail: fmt.Sprintf("Run on schedule %s (%s)", now.spec.Cron, now.spec.TZ)})
		case now == nil:
			p.Steps = append(p.Steps, reconcile.Step{Key: key, Action: "unregister", Safety: reconcile.Disruptive,
				Detail: fmt.Sprintf("Stop schedule %s (%s)", have.spec.Cron, have.spec.TZ)})
		case !bytes.Equal(have.resource.Spec, now.resource.Spec):
			p.Steps = append(p.Steps, reconcile.Step{Key: key, Action: "reschedule", Safety: reconcile.Disruptive,
				Detail: fmt.Sprintf("Change schedule %s (%s) to %s (%s)", have.spec.Cron, have.spec.TZ, now.spec.Cron, now.spec.TZ)})
		}
	}
	observed := a.fingerprintLocked()
	h := sha256.New()
	fmt.Fprint(h, observed)
	for _, k := range order {
		if w := want[k]; w != nil {
			fmt.Fprintf(h, "\x00%s\x00%s", k, w.resource.Spec)
		}
	}
	p.Guard = hex.EncodeToString(h.Sum(nil))[:16]
	// A plan that changes nothing supersedes a staging left by a publish that
	// failed: the desired state is the active one again. A plan with steps
	// leaves the staging alone; only its Apply replaces it.
	if len(p.Steps) == 0 {
		a.staged = nil
	}
	a.pending = append(a.pending, pendingPlan{guard: p.Guard, observed: observed, desired: want, steps: slices.Clone(p.Steps)})
	if len(a.pending) > maxPending {
		a.pending = a.pending[len(a.pending)-maxPending:]
	}
	return p, nil
}

// fingerprintLocked identifies the registered schedules.
func (a *Adapter) fingerprintLocked() string {
	h := sha256.New()
	for _, r := range a.observedLocked() {
		fmt.Fprintf(h, "%s\x00%s\x00", r.Key, r.Spec)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// Apply registers, replaces and removes jobs as the plan says. A plan made
// before another apply is stale and rejected; the caller plans again.
func (a *Adapter) Apply(_ context.Context, e string, p reconcile.Plan, confirmDestructive bool) error {
	if err := a.checkEnv(e); err != nil {
		return err
	}
	if p.Env != e {
		return fmt.Errorf("cron: plan environment %q does not match %q", p.Env, e)
	}
	if p.Destructive() && !confirmDestructive {
		return errors.New("cron: destructive plan requires explicit confirmation")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	idx := slices.IndexFunc(a.pending, func(pp pendingPlan) bool { return pp.guard == p.Guard })
	if p.Guard == "" || idx < 0 {
		return errors.New("cron: unknown or expired plan; plan again")
	}
	pp := a.pending[idx]
	if pp.observed != a.fingerprintLocked() {
		return errors.New("cron: stale plan: the schedules changed since it was made")
	}
	// The guard covers the desired specs and the observed state, not the step
	// list, so compare every step with the stored plan before running any:
	// a different list, even of the same length, is not the plan that was made.
	if !slices.EqualFunc(p.Steps, pp.steps, func(a, b reconcile.Step) bool {
		return a.Key == b.Key && a.Action == b.Action && a.Safety == b.Safety && a.Detail == b.Detail && slices.Equal(a.SQL, b.SQL)
	}) {
		return errors.New("cron: stale plan: its steps are not the ones that were planned")
	}
	if len(p.Steps) == 0 {
		return nil // nothing to stage
	}
	a.stagedSeq++
	st := &staged{id: fmt.Sprintf("%s#%d", p.Guard, a.stagedSeq), steps: slices.Clone(p.Steps), desired: map[string]*registered{}}
	for _, s := range p.Steps {
		switch s.Action {
		case "unregister":
		case "register", "reschedule":
			want := pp.desired[s.Key]
			if want == nil {
				return fmt.Errorf("cron: %s is not part of the planned state", s.Key)
			}
			st.desired[s.Key] = want
		default:
			return fmt.Errorf("cron: unknown action %q", s.Action)
		}
	}
	// Nothing is registered or stopped yet: the plan is staged, validated and
	// ready, and the active schedules keep running until Activate.
	a.staged = st
	a.pending = slices.Delete(a.pending, idx, idx+1)
	return nil
}

// staged is an applied plan waiting for Activate. id names this staging: it
// differs for every Apply, even of the same plan.
type staged struct {
	id      string
	steps   []reconcile.Step
	desired map[string]*registered
}

// Staged returns the ID of the staged plan, or "" when nothing is staged. A
// publish reads it before it starts and hands it back to Activate.
func (a *Adapter) Staged() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.staged == nil {
		return ""
	}
	return a.staged.id
}

func (a *Adapter) generationNow() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.generation
}

// Activate switches in the staging named planID: it registers, replaces and
// removes the jobs. The caller calls it when the rest of the draft (routes, the
// logic model) went live, so a failed publish leaves the previous schedules
// running. It fails, changing nothing, when the staging is not planID: another
// Apply replaced it, or an empty plan dropped it. With planID "" and nothing
// staged it only records the generation.
//
// generation is the number of the logic model that was published with this
// activation. Every job fires with the generation of the last Activate, so the
// executor can skip a fire that belongs to an older model.
func (a *Adapter) Activate(planID string, generation uint64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.staged
	switch {
	case st == nil && planID != "":
		return fmt.Errorf("cron: staging %s is gone: it was activated or replaced", planID)
	case st != nil && st.id != planID:
		return fmt.Errorf("cron: staging %s was replaced by %s", planID, st.id)
	}
	a.staged = nil
	a.generation = generation
	if st == nil {
		return nil
	}
	for _, s := range st.steps {
		if err := a.removeLocked(s.Key); err != nil {
			return err
		}
		if s.Action == "unregister" {
			continue
		}
		if err := a.addLocked(s.Key, st.desired[s.Key]); err != nil {
			return err
		}
	}
	return nil
}

func (a *Adapter) removeLocked(key string) error {
	j := a.jobs[key]
	if j == nil {
		return nil
	}
	if err := a.sched.RemoveJob(j.job.ID()); err != nil {
		return fmt.Errorf("cron: remove %s: %w", key, err)
	}
	delete(a.jobs, key)
	return nil
}

func (a *Adapter) addLocked(key string, r *registered) error {
	logic, trigger := r.spec.Logic, r.spec.Trigger
	job, err := a.sched.NewJob(
		gocron.CronJob(definition(r.spec), false),
		gocron.NewTask(func(ctx context.Context) { a.opts.Fire(ctx, logic, trigger, a.generationNow()) }),
		gocron.WithName(key),
		// A slow run is not stacked up behind itself.
		gocron.WithSingletonMode(gocron.LimitModeReschedule),
	)
	if err != nil {
		return fmt.Errorf("cron: register %s: %w", key, err)
	}
	r.job = job
	a.jobs[key] = r
	return nil
}
