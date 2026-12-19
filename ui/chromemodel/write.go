package chromemodel

import (
	"errors"
	"sync/atomic"
)

type WriteContext struct {
	Session, Key string
	Revision     int64
	Ready        bool
}

// Writer reserves one chrome write until its UI completion has been applied.
// The context is read in Send, after dispatch, rather than captured at click.
type Writer struct{ sending atomic.Bool }

func (w *Writer) Begin() bool   { return w.sending.CompareAndSwap(false, true) }
func (w *Writer) Sending() bool { return w.sending.Load() }
func (w *Writer) Done()         { w.sending.Store(false) }

func (w *Writer) Send(context func() WriteContext, build func(WriteContext) ([]byte, error), send func([]byte) (int, string, error)) (int, string, error) {
	if !w.Sending() {
		return 0, "", errors.New("chrome write has no reservation")
	}
	ctx := context()
	if !ctx.Ready {
		return 0, "", errors.New("wait for the project to connect, then try again")
	}
	body, err := build(ctx)
	if err != nil {
		return 0, "", err
	}
	return send(body)
}
