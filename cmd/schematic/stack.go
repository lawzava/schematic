package main

import (
	"context"
	"fmt"
	"sync"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile/loop"
)

// withStack sets the newest stack this binary defines. The default is
// compile.Current(); tests use an older one to stand for a previous binary.
func withStack(s compile.Stack) runOption {
	return func(o *runOptions) { o.stack = s }
}

// draftPin records the draft's generations (docs/block-catalog-and-model.md
// section 6.3) and keeps the stack version the draft runs in them (M5.3): the
// pointer of the draft environment names the generation of the last pass that
// applied a changed model, or of the last stack upgrade. Its stack version is
// the pin; prod's pin is its current prod generation.
type draftPin struct {
	store   *model.Store
	project string
	hist    *history // commits each draft generation's text snapshot (M5.6)

	mu sync.Mutex
	// last is the model the loop last read to compile, so the generation of
	// an applied pass holds exactly the model that pass applied.
	last *model.Snapshot
	// kept is the model of a pass whose recording failed, until it is
	// recorded.
	kept *model.Snapshot
}

// snapshot reads the head model for the loop and keeps it for Applied.
func (p *draftPin) snapshot(ctx context.Context) (*model.Snapshot, error) {
	s, err := p.store.Snapshot(ctx, p.project)
	if err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.last = s
	p.mu.Unlock()
	return s, nil
}

// Pinned returns the stack version of the draft's current generation.
func (p *draftPin) Pinned(ctx context.Context) (string, bool, error) {
	g, ok, err := p.store.CurrentGeneration(ctx, p.project, envDraft)
	if err != nil || !ok {
		return "", false, err
	}
	return g.StackVersion, true, nil
}

// SetPin records a draft generation of the head model with the stack version
// and moves the draft pointer to it. The loop calls it only when it has no
// Recorder; the draft has one (Applied), so a stack upgrade is recorded by the
// pass that applies it.
func (p *draftPin) SetPin(ctx context.Context, version string, revision int64) error {
	s, err := p.store.Snapshot(ctx, p.project)
	if err != nil {
		return err
	}
	return p.record(ctx, s, version, fmt.Sprintf("Draft runs stack %s (pinned at revision %d).", version, revision), "Pinned the draft to stack "+version+".")
}

// Applied records a draft generation of the model a pass applied, unless the
// current draft generation already holds that model (its semantic hash) on
// that stack: a pass over an unchanged model, after a restart or a layout
// change, records nothing.
//
// When recording fails, the model is kept until a call for the same revision
// succeeds: the loop retries that pass before any newer one, and by then it
// may have read a newer model (an upgrade plan reads the head too).
func (p *draftPin) Applied(ctx context.Context, a loop.AppliedPass) error {
	s, err := p.appliedModel(ctx, a.Revision)
	if err != nil {
		return err
	}
	if err := p.recordChanged(ctx, s, a); err != nil {
		p.mu.Lock()
		p.kept = s
		p.mu.Unlock()
		return err
	}
	p.mu.Lock()
	if p.kept == s {
		p.kept = nil
	}
	p.mu.Unlock()
	return nil
}

// appliedModel returns the model of revision rev that the loop compiled: the
// one kept from a failed recording, the one last read, or the head.
func (p *draftPin) appliedModel(ctx context.Context, rev int64) (*model.Snapshot, error) {
	p.mu.Lock()
	kept, last := p.kept, p.last
	p.mu.Unlock()
	for _, s := range []*model.Snapshot{kept, last} {
		if s != nil && s.Revision == rev {
			return s, nil
		}
	}
	s, err := p.store.Snapshot(ctx, p.project)
	if err != nil {
		return nil, err
	}
	if s.Revision != rev {
		return nil, fmt.Errorf("the model moved from revision %d to %d before its draft generation was recorded", rev, s.Revision)
	}
	return s, nil
}

// recordChanged records s unless the current draft generation already holds
// that model on that stack.
func (p *draftPin) recordChanged(ctx context.Context, s *model.Snapshot, a loop.AppliedPass) error {
	cur, ok, err := p.store.CurrentGeneration(ctx, p.project, envDraft)
	if err != nil {
		return err
	}
	if ok && cur.SemanticHash == s.Hash() && cur.StackVersion == a.StackVersion {
		return nil
	}
	return p.record(ctx, s, a.StackVersion, a.Plan, a.Result)
}

// record writes an applied draft generation of s and moves the draft pointer
// to it in one transaction, then queues its text snapshot commit.
func (p *draftPin) record(ctx context.Context, s *model.Snapshot, version, plan, result string) error {
	raw, err := s.CanonicalJSON()
	if err != nil {
		return err
	}
	if _, err := p.store.CreateAppliedGeneration(ctx, model.NewGeneration{
		ProjectID: p.project, Env: envDraft, Revision: s.Revision, SemanticHash: s.Hash(), Model: raw,
		StackVersion: version, Plan: plan,
	}, result); err != nil {
		return err
	}
	p.hist.enqueue()
	return nil
}
