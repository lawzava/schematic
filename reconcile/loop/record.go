package loop

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile"
)

// Draft generations (docs/block-catalog-and-model.md section 6.3). Every pass
// that applied tells the caller what it applied; the caller records a draft
// generation when the applied model differs from the current one, so a burst
// of edits that one pass applies becomes one generation. A failed or waiting
// pass records nothing: the status shows it.

// Recorder records the draft passes that applied. The caller owns the model, so
// it decides whether a pass is a new generation (its semantic hash or stack
// differs from the current draft generation's) and writes it.
type Recorder interface {
	// Applied is called after a pass applied and published revision
	// a.Revision. The record keeps the pin too: once Applied returns nil,
	// Pin.Pinned reports a.StackVersion, so the loop writes no separate pin.
	// An error fails the pass, which retries.
	Applied(ctx context.Context, a AppliedPass) error
}

// AppliedPass is one pass that applied.
type AppliedPass struct {
	// Revision is the model revision the pass compiled and applied.
	Revision int64
	// StackVersion is the stack the pass compiled with (the pin).
	StackVersion string
	// Plan words every step the pass applied, one "  [safety] description"
	// line each, grouped by block.
	Plan string
	// Result says in words what the apply did.
	Result string
}

// passPlan is the plan text and result of a pass that applied every plan.
// described holds the wording of the destructive steps; other steps are
// worded by their action and key. A block is named by its slug when the model
// still has it. from, when set and not stack, is the stack an upgrade moved
// away from (the applied stack).
func passPlan(snap compile.Snapshot, from, stack string, plans []adapterPlan, described map[string]string) (plan, result string) {
	rev := snap.Revision
	names := map[string]string{}
	for _, n := range snap.Nodes {
		names[n.ID] = n.Slug
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Draft applies revision %d with stack %s.\n", rev, stack)
	if from != "" && from != stack {
		fmt.Fprintf(&b, "Upgrade the stack from %s to %s.\n", from, stack)
	}
	type line struct{ block, text string }
	var lines []line
	for _, ap := range plans {
		for _, s := range ap.plan.Steps {
			desc := s.Action + " " + s.Key
			if s.Safety == reconcile.Destructive {
				desc = cmp.Or(described[s.Key+"\x00"+s.Action], desc)
			}
			lines = append(lines, line{blockOwner(s.Key), fmt.Sprintf("  [%s] %s", s.Safety, desc)})
		}
	}
	if len(lines) == 0 {
		b.WriteString("No block changes.\n")
		return b.String(), "Nothing to change; the generation was recorded."
	}
	last := "\x00"
	for _, l := range lines {
		if l.block != last {
			fmt.Fprintf(&b, "\nBlock %s\n", cmp.Or(names[l.block], l.block))
			last = l.block
		}
		b.WriteString(l.text + "\n")
	}
	return b.String(), fmt.Sprintf("Applied %d step(s).", len(lines))
}

// record reports an applied pass, or stores the pin when no recorder is set.
// A recorded pass's stack is the applied pin from then on, and ends an
// upgrade to it. The caller holds cycleMu.
func (l *Loop) record(ctx context.Context, a AppliedPass) error {
	if l.cfg.Record == nil {
		return l.recordPin(ctx, a.Revision)
	}
	if err := l.cfg.Record.Applied(ctx, a); err != nil {
		return err
	}
	l.pending = nil
	l.mu.Lock()
	l.pin, l.pinSaved = a.StackVersion, true
	if l.target == a.StackVersion {
		l.target = ""
	}
	l.mu.Unlock()
	return nil
}

// recordFailed keeps a pass that applied but was not recorded, for the retry,
// and shows the failure. blocks, when set, are the blocks the pass applied;
// the status keeps them. The caller holds cycleMu.
func (l *Loop) recordFailed(a AppliedPass, err error, blocks map[string]*Block) {
	l.log.Warn("draft loop: record the draft generation", "err", err)
	if l.cfg.Record != nil {
		l.pending = &a
	}
	msg := "Applied, but recording the draft generation failed: " + err.Error()
	if blocks != nil {
		l.set(Failed, a.Revision, "", msg, blocks)
		return
	}
	l.update(func(s *Status) bool {
		s.State, s.Message = Failed, msg
		return true
	})
}

// recordPending records the pass that applied and was not recorded yet, with
// its own plan and result, whatever the model or the head is now. It returns
// the recording error while that fails: no newer pass and no refresh may run
// until it is recorded. The caller holds cycleMu.
func (l *Loop) recordPending(ctx context.Context) error {
	p := l.pending
	if p == nil {
		return nil
	}
	if err := l.record(ctx, *p); err != nil {
		l.recordFailed(*p, err, nil)
		return err
	}
	return nil
}

// retryRecord is how Run retries a pass whose recording failed: it records
// that pass, and when the model and the stack are still the ones it applied,
// there is nothing to plan again. done is false when the caller still has to
// run a pass. The caller holds cycleMu.
func (l *Loop) retryRecord(ctx context.Context) (retry, done bool) {
	p := l.pending
	if p == nil {
		return false, false
	}
	if l.recordPending(ctx) != nil {
		return true, true
	}
	head, err := l.head(ctx)
	l.mu.Lock()
	stack := cmp.Or(l.target, l.pin)
	l.mu.Unlock()
	if err != nil || head != p.Revision || stack != p.StackVersion {
		return false, false // a newer model or stack: plan it
	}
	l.update(func(s *Status) bool {
		s.State, s.Message = Applied, ""
		return true
	})
	return false, true
}
