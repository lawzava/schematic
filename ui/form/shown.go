package form

// Shown remembers, per control, the server value the control last showed. An
// edit's start is that, and not the latest server value: a snapshot can bring a
// newer value while the person is in the control and the control keeps what it
// showed, and an edit begun there must be asked about when it is sent.
type Shown map[string]string

// AwaitReply keeps the original conflict guard until the next snapshot.
// Leave newer typing unpinned so it follows adoption of the submitted value.
func (s Shown) AwaitReply(key, before, after string, rev int64, start map[string]string, sent map[string]OwnWrite) {
	s[key] = before
	delete(start, key)
	sent[key] = OwnWrite{Value: after, Rev: rev + 1, Unconfirmed: true}
}

// Recover advances the base for subsequent typing only if the snapshot
// shows what the edit with the lost reply intended to write.
func (s Shown) Recover(key, start, sent, current string) (string, bool) {
	if !s.Adopt(key, current, sent) {
		return start, false
	}
	return current, true
}

// TextEvents distinguishes a change-only edit from the change event that
// follows ordinary typing, possibly after its debounce has already fired.
type TextEvents struct {
	last  string
	input bool
}

func (e *TextEvents) Input(value string) { e.last, e.input = value, true }

func (e *TextEvents) Change(value string) bool {
	record := !e.input || e.last != value
	*e = TextEvents{}
	return record
}

// Sync records the server value of a control at a snapshot. applied says the
// control was set from it; a control that kept its text (the person is in it,
// or it holds an edit) keeps its older value.
func (s Shown) Sync(key, value string, applied bool) {
	if _, seen := s[key]; applied || !seen {
		s[key] = value
	}
}

// Adopt records that a snapshot shows exactly what the person's own accepted
// write sent. The person is the author of that value, so the control counts as
// showing it even while they are still typing in it, and an edit that goes on
// from it is not a change made elsewhere. A snapshot value that is not what was
// sent is somebody else's and is not adopted.
func (s Shown) Adopt(key, snapshotValue, sent string) bool {
	if snapshotValue != sent {
		return false
	}
	s[key] = snapshotValue
	return true
}

// NeedsToast says whether a dropped change must be announced by a toast of its
// own: when its block is gone, or is not the one the inspector shows, the
// sheet's line is not there to be read.
func NeedsToast(blockGone bool, shownBlock, block string) bool {
	return blockGone || shownBlock != block
}

// Start is the value the control showed, or fallback for a control never seen.
func (s Shown) Start(key, fallback string) string {
	if v, ok := s[key]; ok {
		return v
	}
	return fallback
}

// Forget drops what is known about a control.
func (s Shown) Forget(key string) { delete(s, key) }

// DroppedNotice is the one line shown when an unsaved change is dropped because
// what it was for was removed.
func DroppedNotice(what, where string) string {
	return "An unsaved change to " + what + " was dropped because " + where + " was removed."
}
