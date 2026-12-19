package scene

import "testing"

// Review of #101 round 2, finding 3: the prompt input did not count as
// editing, so a snapshot that added blocks between keystrokes armed a reveal
// and the camera moved while the founder typed. A prompt draft holds reveals
// back; a submitted prompt's results are still revealed.
func TestTypingHoldsRevealsWhileAPromptIsDrafted(t *testing.T) {
	var ty Typing
	if ty.Busy() {
		t.Fatal("busy before any focus")
	}
	ty.Focus(false, true) // the prompt input gets the focus
	if ty.Busy() {
		t.Fatal("focus alone in the prompt holds reveals")
	}
	ty.PromptInput()
	if !ty.Busy() {
		t.Fatal("not busy while a prompt draft has changed since the last submit")
	}
	ty.Submit()
	if ty.Busy() {
		t.Fatal("busy after submit: the prompt's results would not be revealed")
	}
	ty.PromptInput()
	ty.Focus(false, false) // the prompt loses the focus, draft kept
	if ty.Busy() {
		t.Fatal("busy with no focus in a field")
	}
	ty.Focus(false, true) // back in the prompt with the unsent draft
	if !ty.Busy() {
		t.Fatal("not busy back in a prompt with an unsent draft")
	}
	ty.Focus(true, false) // another field
	if !ty.Busy() {
		t.Fatal("not busy while editing a field")
	}
}

// Review of #101 round 3, finding 2: when a run succeeds, code clears an
// input that holds only the sent prompt, with no input event (text typed
// during the run stays). The empty prompt is no draft, so reveals resume
// while it keeps the focus.
func TestTypingClearedPromptIsNoDraft(t *testing.T) {
	var ty Typing
	ty.Focus(false, true)
	ty.PromptInput()
	ty.Submit()
	ty.PromptInput() // edited during the run, back to the sent prompt
	ty.Cleared()     // the run succeeded and cleared the input
	if ty.Busy() {
		t.Fatal("busy in an empty prompt after the code cleared it")
	}
}
