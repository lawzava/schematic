package loop

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// Stack pinning (M5.3, docs/block-catalog-and-model.md section 6.4). The draft
// compiles with the stack version it was pinned to when it first applied, so a
// binary with a newer stack changes nothing running: the draft plan stays
// empty. The status then says "upgrade available"; UpgradePlan shows what the
// newer stack would change, and Upgrade, an explicit action, moves the pin and
// applies it like any other pass (a destructive step still waits for its
// confirmation).

// PinStore keeps the stack version the draft runs. The caller records it as a
// draft generation, so the pin survives a restart.
type PinStore interface {
	// Pinned returns the recorded stack version; ok is false before the first
	// apply.
	Pinned(ctx context.Context) (version string, ok bool, err error)
	// SetPin records version as pinned, applied at model revision revision.
	SetPin(ctx context.Context, version string, revision int64) error
}

// ErrNoUpgrade is returned by Upgrade when the draft runs the newest stack.
var ErrNoUpgrade = errors.New("loop: no stack upgrade is available")

// upgradable says the binary's newest stack is newer than the pin. A pin this
// binary does not define is not an upgrade: the pass fails with a clear message.
func (l *Loop) upgradable(pin string) bool {
	return pin != "" && pin != l.cfg.Stack.Version && compile.IsSupported(pin)
}

// compileStack returns the stack a pass compiles with: the stack an upgrade
// asked for while it has not applied, else the pin. The caller holds cycleMu.
func (l *Loop) compileStack(ctx context.Context) (compile.Stack, error) {
	s, err := l.pinnedStack(ctx)
	if err != nil {
		return s, err
	}
	l.mu.Lock()
	s.Version = cmp.Or(l.target, s.Version)
	l.mu.Unlock()
	return s, nil
}

// pinnedStack returns the stack the draft applied last, its pin. The first
// call reads the pin; a draft that never applied runs the newest stack. The
// caller holds cycleMu.
func (l *Loop) pinnedStack(ctx context.Context) (compile.Stack, error) {
	l.mu.Lock()
	loaded := l.pinLoaded
	l.mu.Unlock()
	if !loaded {
		version, saved := "", false
		if l.cfg.Pin != nil {
			v, ok, err := l.cfg.Pin.Pinned(ctx)
			if err != nil {
				return compile.Stack{}, err
			}
			version, saved = v, ok
		}
		l.mu.Lock()
		l.pin, l.pinSaved, l.pinLoaded = cmp.Or(version, l.cfg.Stack.Version), saved, true
		l.mu.Unlock()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	s := l.cfg.Stack
	s.Version = l.pin
	return s, nil
}

// recordPin stores the pin when the first pass applied. The caller holds
// cycleMu.
func (l *Loop) recordPin(ctx context.Context, rev int64) error {
	l.mu.Lock()
	version, saved := l.pin, l.pinSaved
	l.mu.Unlock()
	if saved || l.cfg.Pin == nil {
		return nil
	}
	if err := l.cfg.Pin.SetPin(ctx, version, rev); err != nil {
		return err
	}
	l.mu.Lock()
	l.pinSaved = true
	l.mu.Unlock()
	return nil
}

// graphHash fingerprints the graph a pass publishes. Compile output is
// deterministic, so equal graphs hash equally; a stack change that only moves
// routes changes it although every adapter plans the same steps.
func graphHash(g compile.ResourceGraph) string {
	raw, err := json.Marshal(g)
	if err != nil {
		return "unhashable:" + err.Error()
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// UpgradeStep is one line of the upgrade plan.
type UpgradeStep struct {
	Block string `json:"block"`
	Key   string `json:"key"`
	// Action is the adapter's action name, or "publish" for a change that
	// Publish makes (a route, a permission, logic).
	Action string `json:"action"`
	// Safety is safe, disruptive or destructive.
	Safety      string `json:"safety"`
	Description string `json:"description"`
}

// UpgradePlan is what moving the draft to the newest stack would change.
type UpgradePlan struct {
	// Available is false when the draft runs the newest stack (or a pin this
	// binary does not define); the rest is then empty.
	Available bool          `json:"available"`
	Project   string        `json:"project"`
	Env       string        `json:"env"`
	From      string        `json:"from"`
	To        string        `json:"to"`
	Revision  int64         `json:"revision"`
	Steps     []UpgradeStep `json:"steps"`
	// Destructive says a step loses data; Upgrade then pauses for the usual
	// confirmation.
	Destructive bool `json:"destructive"`
	// Empty says no step changes anything: upgrading only moves the pin.
	Empty    bool     `json:"empty"`
	Problems []string `json:"problems,omitempty"`
	Text     string   `json:"text"`
}

// UpgradePlan compares what the draft runs (the model compiled with the pin)
// with the model compiled with the newest stack, and asks every adapter for
// its plan. It changes nothing.
func (l *Loop) UpgradePlan(ctx context.Context) (UpgradePlan, error) {
	l.cycleMu.Lock()
	defer l.cycleMu.Unlock()
	pinned, err := l.pinnedStack(ctx)
	if err != nil {
		return UpgradePlan{}, err
	}
	up := UpgradePlan{Project: l.cfg.Project, Env: Env, From: pinned.Version, To: l.cfg.Stack.Version, Steps: []UpgradeStep{}}
	if !l.upgradable(pinned.Version) {
		return up, nil
	}
	up.Available = true
	snap, err := l.cfg.Snapshot(ctx)
	if err != nil {
		return UpgradePlan{}, fmt.Errorf("loop: read the model: %w", err)
	}
	up.Revision = snap.Revision
	next, problems := compile.Compile(snap, l.cfg.Stack, l.envView())
	if len(problems) > 0 {
		for _, p := range problems {
			up.Problems = append(up.Problems, p.Message)
		}
		up.Text = fmt.Sprintf("The model does not compile with stack %s, so the draft cannot upgrade from %s.", up.To, up.From)
		return up, nil
	}
	// What the draft runs now; if the model no longer compiles with the pin,
	// every publish resource reads as added.
	prev, _ := compile.Compile(snap, pinned, l.envView())
	handled := map[string]bool{}
	for _, a := range l.cfg.Adapters {
		var desired []compile.Resource
		for _, r := range next.Resources {
			if slices.Contains(a.Kinds(), r.Kind) {
				desired = append(desired, r)
			}
		}
		for _, k := range a.Kinds() {
			handled[k] = true
		}
		plan, err := a.Plan(ctx, Env, desired)
		if err != nil {
			return UpgradePlan{}, fmt.Errorf("loop: plan %s: %w", strings.Join(a.Kinds(), ","), err)
		}
		for _, s := range plan.Steps {
			if slices.ContainsFunc(next.Incomplete, func(inc compile.Incomplete) bool { return inc.Key == s.Key }) {
				continue // a pass keeps an incomplete resource as it is
			}
			desc := cmp.Or(s.Detail, s.Action+" "+s.Key)
			if d, ok := a.(Describer); ok {
				desc = d.Describe(ctx, Env, s)
			}
			up.Steps = append(up.Steps, UpgradeStep{Block: blockOwner(s.Key), Key: s.Key, Action: s.Action, Safety: s.Safety.String(), Description: desc})
			if s.Safety == reconcile.Destructive {
				up.Destructive = true
			}
		}
	}
	up.Steps = append(up.Steps, publishChanges(prev, next, handled)...)
	up.Empty = len(up.Steps) == 0
	up.Text = upgradeText(up)
	return up, nil
}

// publishChanges words what Publish would change: resources no adapter owns
// that the newest stack adds, changes or drops. A drop is disruptive.
func publishChanges(prev, next compile.ResourceGraph, handled map[string]bool) []UpgradeStep {
	old := map[string]compile.Resource{}
	for _, r := range prev.Resources {
		old[r.Key] = r
	}
	want := map[string]bool{}
	var steps []UpgradeStep
	for _, r := range next.Resources {
		want[r.Key] = true
		if handled[r.Kind] {
			continue
		}
		o, had := old[r.Key]
		switch {
		case !had:
			steps = append(steps, UpgradeStep{Block: r.Owner, Key: r.Key, Action: "publish", Safety: "safe", Description: "Add " + r.Kind + " " + r.Key})
		case !bytes.Equal(o.Spec, r.Spec):
			steps = append(steps, UpgradeStep{Block: r.Owner, Key: r.Key, Action: "publish", Safety: "safe", Description: changeText(o, r)})
		}
	}
	for _, o := range prev.Resources {
		if !want[o.Key] && !handled[o.Kind] {
			steps = append(steps, UpgradeStep{Block: o.Owner, Key: o.Key, Action: "publish", Safety: "disruptive", Description: "Remove " + o.Kind + " " + o.Key})
		}
	}
	slices.SortStableFunc(steps, func(a, b UpgradeStep) int { return cmp.Compare(a.Key, b.Key) })
	return steps
}

// changeText words a changed resource; a route names both addresses.
func changeText(old, now compile.Resource) string {
	if now.Kind == "route" {
		var a, b struct {
			PathPrefix string `json:"pathPrefix"`
		}
		if json.Unmarshal(old.Spec, &a) == nil && json.Unmarshal(now.Spec, &b) == nil && a.PathPrefix != "" && b.PathPrefix != "" {
			return fmt.Sprintf("Move the address %s to %s", a.PathPrefix, b.PathPrefix)
		}
	}
	return "Update " + now.Kind + " " + now.Key
}

func upgradeText(up UpgradePlan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Upgrade the draft stack from %s to %s.\n", up.From, up.To)
	if up.Empty {
		b.WriteString("No block changes: upgrading only moves the pin.\n")
		return b.String()
	}
	for _, s := range up.Steps {
		fmt.Fprintf(&b, "  [%s] %s\n", s.Safety, s.Description)
	}
	return b.String()
}

// Upgrade moves the draft to the newest stack and runs a pass that applies the
// plan UpgradePlan shows. With a Recorder the passes compile with the newest
// stack from now on, and the first one that applies records it as its
// generation and moves the pin; until then the status shows the upgrade as
// pending and still offered, and asking again retries it. Without a Recorder
// the pin moves first, through the pin store. A destructive step pauses that
// pass for the usual confirmation, and a failed pass retries as any does. It returns ErrNoUpgrade when there is
// nothing to upgrade, and the pin store's error (leaving the pin) when the new
// pin cannot be written.
func (l *Loop) Upgrade(ctx context.Context) error {
	l.cycleMu.Lock()
	defer l.cycleMu.Unlock()
	pinned, err := l.pinnedStack(ctx)
	if err != nil {
		return err
	}
	if !l.upgradable(pinned.Version) {
		return ErrNoUpgrade
	}
	rev, err := l.head(ctx)
	if err != nil {
		return fmt.Errorf("loop: read the model: %w", err)
	}
	if l.cfg.Record != nil {
		// The pass that applies on the new stack records it (see Recorder)
		// and only then moves the pin. Until then the request lives here
		// only: the status shows it as pending, and a restart before it
		// applies leaves the draft on the old stack with the upgrade offered.
		l.mu.Lock()
		l.target = l.cfg.Stack.Version
		l.mu.Unlock()
	} else {
		if l.cfg.Pin != nil {
			if err := l.cfg.Pin.SetPin(ctx, l.cfg.Stack.Version, rev); err != nil {
				return fmt.Errorf("loop: record the stack version: %w", err)
			}
		}
		l.mu.Lock()
		l.pin, l.pinSaved = l.cfg.Stack.Version, true
		l.mu.Unlock()
	}
	if l.pass(ctx) {
		select {
		case l.rearm <- struct{}{}:
		default:
		}
	}
	return nil
}
