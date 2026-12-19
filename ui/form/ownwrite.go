package form

// OwnWrite tracks an accepted write or, for a lost reply, the one revision
// at which the write could have landed.
type OwnWrite struct {
	Value       string
	Rev         int64
	Unconfirmed bool
}

// Check consumes the first snapshot at or past Rev. For a lost reply we
// need an exact revision match: a later matching value may be someone else's.
func (w OwnWrite) Check(snapshotValue string, snapshotRev int64) (adopt, expire bool) {
	if snapshotRev < w.Rev {
		return false, false
	}
	return snapshotValue == w.Value && (!w.Unconfirmed || snapshotRev == w.Rev), true
}

// AtAck decides what to do when the server accepts the write, given the
// snapshot already applied. If that snapshot is older than the accepted
// revision, store the entry and let Check decide later. If it is exactly the
// accepted revision and shows the value, adopt it now. If it is newer, a later
// write may have superseded the person's own: store nothing and adopt nothing,
// so at worst the next edit prompts; it never overwrites silently.
func (w OwnWrite) AtAck(currentRev int64, currentValue string) (store, adoptNow bool) {
	switch {
	case currentRev < w.Rev:
		return true, false
	case currentRev == w.Rev:
		return false, currentValue == w.Value
	default:
		return false, false
	}
}
