// Package submit decides which asynchronous results of the feedback dialog
// may still touch it. Opening the dialog starts a session (an epoch). A
// capture or a send remembers the epoch it started in; when it finishes, only
// a result from the current session may update the dialog. At most one send
// is in flight at any time, even across close and reopen.
package submit

// Tracker is not goroutine-safe: syscall/js runs Go code cooperatively on one
// thread and the dialog calls it only from there.
type Tracker struct {
	epoch   uint64
	sending bool
}

// Show starts a new dialog session and returns its epoch. It does not touch
// an in-flight send.
func (t *Tracker) Show() uint64 {
	t.epoch++
	return t.epoch
}

// Current reports whether e is the latest session.
func (t *Tracker) Current(e uint64) bool { return e == t.epoch }

// Sending reports whether a send is in flight.
func (t *Tracker) Sending() bool { return t.sending }

// Begin claims the send slot for session e. It fails when a send is already
// in flight or e is a closed session.
func (t *Tracker) Begin(e uint64) bool {
	if t.sending || e != t.epoch {
		return false
	}
	t.sending = true
	return true
}

// Done frees the send slot and reports whether the result belongs to the
// current session and may update the dialog.
func (t *Tracker) Done(e uint64) (apply bool) {
	t.sending = false
	return e == t.epoch
}
