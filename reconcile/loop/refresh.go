package loop

import (
	"context"
	"fmt"
)

// Refresh replaces the draft's data and plans again on top of it (M5.4,
// docs/block-catalog-and-model.md section 8). It holds the pass lock, so no
// pass or confirmation runs meanwhile, and runs swap and then one pass inside
// Config.DataBarrier, so nothing uses the draft data from the swap until the
// draft plan has applied to the new data. A destructive step of that plan
// waits for the usual confirmation.
//
// swap reports whether it replaced the data. When it did, the pass runs even
// if swap also returned an error (for example a sync after the replacement),
// and that error is returned. When it did not, no pass runs and its error is
// returned as it is. A failed pass is reported in the status and retried like
// any other.
//
// A pass that applied and is not recorded yet is recorded first. While that
// fails, nothing is swapped and the recording error is returned: a pass after
// the swap would wait for that recording too, and leave the copy unplanned.
func (l *Loop) Refresh(ctx context.Context, swap func(ctx context.Context) (replaced bool, err error)) error {
	l.cycleMu.Lock()
	defer l.cycleMu.Unlock()
	if err := l.recordPending(ctx); err != nil {
		return fmt.Errorf("loop: record the last draft pass before the refresh: %w", err)
	}
	var swapErr error
	retry := false
	run := func() error {
		var replaced bool
		replaced, swapErr = swap(ctx)
		if replaced {
			retry = l.pass(ctx)
		}
		return nil
	}
	if l.cfg.DataBarrier != nil {
		if err := l.cfg.DataBarrier(ctx, run); err != nil {
			return fmt.Errorf("loop: pause the draft data: %w", err)
		}
	} else {
		_ = run()
	}
	if retry {
		select {
		case l.rearm <- struct{}{}:
		default:
		}
	}
	return swapErr
}
