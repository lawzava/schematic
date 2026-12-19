package scene

// Typing tracks whether the person is typing, so that blocks a snapshot adds
// are not revealed by moving the camera under their hands (issue #72,
// review of #101). Editing any field other than the prompt input counts. In
// the prompt input only a draft counts: text changed since the last submit,
// so a submitted prompt's results are still revealed.
type Typing struct {
	field  bool // the focus is in a field other than the prompt input
	prompt bool // the focus is in the prompt input
	draft  bool // the prompt text changed since the last submit
}

// Focus records where the focus moved: into a field other than the prompt
// input, into the prompt input, or neither.
func (t *Typing) Focus(field, prompt bool) { t.field, t.prompt = field, prompt }

// PromptInput records that the person changed the prompt text.
func (t *Typing) PromptInput() { t.draft = true }

// Submit records that the prompt was sent.
func (t *Typing) Submit() { t.draft = false }

// Cleared records that code emptied the prompt input, which sends no input
// event: an empty prompt is no draft.
func (t *Typing) Cleared() { t.draft = false }

// Busy reports whether a reveal must wait.
func (t *Typing) Busy() bool { return t.field || t.prompt && t.draft }
