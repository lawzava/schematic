package main

import (
	"context"
	"errors"

	"github.com/lawzava/schematic/api"
	"github.com/lawzava/schematic/reconcile/promote"
	"github.com/lawzava/schematic/reconcile/sqlite"
)

// Draft data refresh (M5.4): the draft's app database becomes a consistent copy
// of prod's (reconcile/sqlite CopyEnv), with every draft use of it paused (the
// Data API, through which logic and code nodes reach it too), and the draft
// plan then applies on top of the copy. Users databases, environment values
// and secrets are not app data and are never copied. The draft implements
// api.DraftDataSource.

var _ api.DraftDataSource = (*draft)(nil)

// prodMark identifies what prod runs and does: the current generation, the
// latest attempt and the promotion state. A refresh copies only when it is
// the same before and after the copy.
type prodMark struct {
	current, last int64
	have, busy    bool
}

func (d *draft) prodMark(ctx context.Context) (prodMark, error) {
	p := d.prod.Load()
	if p == nil {
		return prodMark{}, nil
	}
	st, err := p.svc.Status(ctx)
	if err != nil {
		return prodMark{}, err
	}
	m := prodMark{busy: st.State == promote.Applying || st.State == promote.Restoring}
	if st.Current != nil {
		m.current, m.have = st.Current.Seq, true
	}
	if st.Last != nil {
		m.last = st.Last.ID
	}
	return m, nil
}

// ProdGeneration is the generation prod runs; ok is false before the first
// promote.
func (d *draft) ProdGeneration(ctx context.Context) (int64, bool, error) {
	m, err := d.prodMark(ctx)
	return m.current, m.have, err
}

// RefreshDraftData replaces the draft data with a copy of prod generation seq
// and re-plans the draft on top of it. The generation must still be the one
// prod runs when the copy is complete, and no promotion may run meanwhile.
func (d *draft) RefreshDraftData(ctx context.Context, seq int64) error {
	if !d.refreshing.TryLock() {
		return api.ErrRefreshBusy
	}
	defer d.refreshing.Unlock()
	if p := d.prod.Load(); p != nil {
		select {
		case <-p.ready:
		default:
			return api.ErrRefreshBusy // prod is still restoring after a start
		}
	}
	before, err := d.prodMark(ctx)
	switch {
	case err != nil:
		return err
	case !before.have:
		return api.ErrNoProdData
	case before.busy:
		return api.ErrRefreshBusy
	case before.current != seq:
		return api.ErrRefreshStale
	}
	err = d.loop.Refresh(ctx, func(ctx context.Context) (bool, error) {
		// The Data API is paused: close its handle so nothing keeps the old
		// file open, then swap in the copy.
		if err := d.files.Release(envDraft); err != nil {
			return false, err
		}
		err := d.sqlite.CopyEnv(ctx, envProd, envDraft, func() error {
			// Accepted: a promotion may start right after this check. The copy
			// is already a complete generation-N state and the check held when
			// it was taken, so the result equals a refresh that finished a
			// moment earlier.
			after, err := d.prodMark(ctx)
			if err != nil {
				return err
			}
			if after.busy {
				return api.ErrRefreshBusy
			}
			if after != before {
				return api.ErrRefreshStale
			}
			return nil
		})
		// A failed sync after the swap still leaves the copy in place, so the
		// draft re-plans on it and the error is reported.
		return err == nil || errors.Is(err, sqlite.ErrReplaced), err
	})
	if errors.Is(err, sqlite.ErrNoSource) {
		return api.ErrNoProdData
	}
	if err == nil {
		d.log.Info("draft data refreshed from prod", "generation", seq)
	}
	return err
}
