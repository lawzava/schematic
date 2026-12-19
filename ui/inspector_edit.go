//go:build js

package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"syscall/js"
	"time"

	"github.com/lawzava/schematic/ui/form"
)

// How the inspector writes. Every semantic edit of a block goes through one
// queue with the block as its scope, so a block has at most one write in
// flight, and the next waits for a snapshot that shows the last one. Nothing
// is shown before the server accepted it: a control keeps the text typed, says
// "Saving...", and follows the snapshot again once a snapshot at or past the
// ack revision is in. What is sent is built from the latest snapshot at the
// moment the edit is released, as a minimal patch, with the latest revision as
// its base; and an edit whose value changed on the server since the person
// began (its start) is held and asked about, not sent.

func (s *blockState) clearDirty(key string) {
	delete(s.dirty, key)
	if t := s.timers[key]; t != nil {
		t.Stop()
		delete(s.timers, key)
	}
}

// closeAdd closes an add form and clears everything held under its keys.
func (s *blockState) closeAdd(anchor string) {
	delete(s.adds, anchor)
	p := addPrefix(anchor)
	form.DropPrefix(s.dirty, p)
	form.DropPrefix(s.problems, p)
	form.DropPrefix(s.start, p)
}

// isOwnButton reports keys whose text is sent by their own button, not by
// leaving the control.
func isOwnButton(key string) bool {
	return key == keyNoteNew || strings.HasPrefix(key, keyMapKey) || strings.HasPrefix(key, keyMapVal) || strings.HasPrefix(key, "add:")
}

// recOf is the newest write of a control that is not in a snapshot yet.
func (in *inspector) recOf(node, key string) *editRec {
	for i := len(in.recs) - 1; i >= 0; i-- {
		if r := in.recs[i]; r.node == node && r.key == key {
			return r
		}
	}
	return nil
}

// startOf is the server value of a control now, to compare with later.
func (in *inspector) startOf(key string) string {
	b, ok := in.model.Nodes[in.sel]
	if !ok {
		return ""
	}
	switch key {
	case keyIntent:
		return b.Intent
	case keyName:
		return b.DisplayName
	case keySlug:
		return b.Slug
	}
	if ref, ok := in.fields[key]; ok {
		return form.StartOf(b.Config, ref.path)
	}
	return ""
}

// onInput records text typed into a control and schedules its commit. The
// first keystroke also records the server value the person began from.
func (in *inspector) onInput(key, text string) {
	st := in.st
	st.dirty[key] = text
	if isOwnButton(key) {
		return
	}
	if r := in.recOf(in.sel, key); r != nil && r.state == recHeld {
		// New typing replaces a held draft, including when it isn't valid yet.
		if r.unconfirmed && !r.waitingForReply() {
			in.confirmLostReply(r) // transfer its guard before dropping the prompt
		} else if !st.sent[key].Unconfirmed {
			st.start[key] = r.start
		}
		in.dropRec(r)
		in.syncRecs()
	}
	_, awaiting := st.sent[key]
	if _, ok := st.start[key]; !ok && !awaiting && in.recOf(in.sel, key) == nil {
		// What the control showed, not what the server has now: a snapshot may
		// have brought a newer value that the control, being typed in, did not take.
		st.start[key] = st.shown.Start(key, in.startOf(key))
	}
	if t := st.timers[key]; t != nil {
		t.Stop()
	}
	st.timers[key] = time.AfterFunc(commitDelay, func() {
		in.loop.post(func() {
			if in.st == st {
				in.commitText(key)
			}
		})
	})
}

// flushDirty commits everything typed and not committed yet in the block on
// screen.
func (in *inspector) flushDirty() {
	var keys []string
	for k := range in.st.dirty {
		if !isOwnButton(k) {
			keys = append(keys, k)
		}
	}
	for _, k := range keys {
		in.commitText(k)
	}
}

// author queues a text edit of a control. Its start is what the person began
// from: the one recorded at the first keystroke; or, when it replaces an edit
// not sent yet or still held, that edit's start; or, when it goes on after an
// accepted write of their own, the value that write made.
func (in *inspector) author(r *editRec, b form.Block) {
	st := in.st
	prev := in.recOf(in.sel, r.key)
	switch {
	case prev != nil && (prev.state == recQueued || prev.state == recHeld):
		r.start = prev.start
		in.dropRec(prev)
	case prev != nil:
		r.start = prev.after
	default:
		if s, ok := st.start[r.key]; ok {
			r.start = s
		} else {
			if _, awaiting := st.sent[r.key]; awaiting {
				in.noteShown(r.key, true) // commit can precede the control's sync
			}
			r.start = st.shown.Start(r.key, r.cur(b))
		}
	}
	delete(st.start, r.key)
	st.notice = "" // a new change: the old notice has been seen
	r.label, r.typed, r.where = "Saving...", true, blockLabel(b)
	if st.sent[r.key].Unconfirmed {
		// The draft supersedes a lost write, but the model still predates
		// it. Keep even a revert until the person can retry against fresh data.
		in.track(in.sel, r)
		r.state, r.unconfirmed = recHeld, true
		in.syncRecs()
		return
	}
	in.enqueue(r)
}

// A draft held behind an unconfirmed predecessor has no send revision yet.
func (r *editRec) waitingForReply() bool {
	return r != nil && r.state == recHeld && r.unconfirmed && r.ackRev == 0
}

// commitText validates what was typed into a control and queues the change.
func (in *inspector) commitText(key string) {
	st := in.st
	if st.sent[key].Unconfirmed {
		in.noteShown(key, true) // commit may precede the control's sync
	}
	text, ok := st.dirty[key]
	if !ok && !st.sent[key].Unconfirmed && in.recOf(in.sel, key).waitingForReply() {
		in.applyHeld(key) // change after a debounce held the draft
		return
	}
	if !ok || isOwnButton(key) {
		return
	}
	if t := st.timers[key]; t != nil {
		t.Stop()
		delete(st.timers, key)
	}
	b, ok := in.view(in.sel)
	if !ok {
		st.clearDirty(key)
		return
	}
	switch {
	case key == keyIntent:
		in.commitFixed(b, key, text, text, func(b form.Block) string { return b.Intent },
			func(b form.Block) []form.Op { return []form.Op{form.SetIntent(b.ID, text)} })
	case key == keyName:
		name := strings.TrimSpace(text)
		if name == "" {
			in.setProblem(key, "Enter a name.")
			return
		}
		in.commitFixed(b, key, text, name, func(b form.Block) string { return b.DisplayName },
			func(b form.Block) []form.Op { return []form.Op{form.Rename(b.ID, b.Slug, name)} })
	case key == keySlug:
		slug := strings.TrimSpace(text)
		if !form.SlugOK(slug) {
			in.setProblem(key, "Use lowercase letters, digits, - and _, starting with a letter or digit.")
			return
		}
		in.commitFixed(b, key, text, slug, func(b form.Block) string { return b.Slug },
			func(b form.Block) []form.Op { return []form.Op{form.Rename(b.ID, slug, b.DisplayName)} })
	case strings.HasPrefix(key, "config:"):
		in.commitConfig(b, key, text)
	}
}

// commitFixed queues an edit of intent, name or slug. The change is made from
// the latest snapshot: renaming the name does not carry a stale slug.
func (in *inspector) commitFixed(b form.Block, key, typed, value string, cur func(form.Block) string, ops func(form.Block) []form.Op) {
	if value == cur(b) && in.recOf(in.sel, key) == nil && !in.st.sent[key].Unconfirmed {
		in.st.clearDirty(key)
		delete(in.st.start, key)
		in.setProblem(key, "")
		return
	}
	in.setProblem(key, "")
	in.author(&editRec{key: key, coalesce: true, text: typed, cur: cur, now: cur, what: form.Title(key),
		mk: func(b form.Block) ([]form.Op, string, error) { return ops(b), value, nil }}, b)
	in.st.clearDirty(key)
}

func (in *inspector) commitConfig(b form.Block, key, text string) {
	ref, ok := in.fields[key]
	if !ok {
		in.st.clearDirty(key)
		return
	}
	val, set, err := form.Coerce(ref.f, text)
	if err != nil {
		in.setProblem(key, err.Error())
		return
	}
	if b.Kind == "trigger.schedule" && ref.path == "/cron" {
		if msg := form.ScheduleProblem(text); msg != "" {
			in.setProblem(key, msg)
			return
		}
	}
	// A default the column cannot take is refused at the field, and nothing
	// is sent: the block never reads as if it was saved.
	if msg := form.DefaultProblem(b.Config, ref.path, val); msg != "" {
		in.setProblem(key, msg)
		return
	}
	val = form.ColumnDefault(b.Config, ref.path, val) // sent as the server stores it
	cur, present := form.Lookup(b.Config, ref.path)
	if ((!set && !present) || (set && present && string(cur) == string(val))) && in.recOf(in.sel, key) == nil && !in.st.sent[key].Unconfirmed {
		in.st.clearDirty(key)
		delete(in.st.start, key)
		in.setProblem(key, "")
		return
	}
	in.setProblem(key, "")
	leaf := form.Leaf{Path: ref.path, Val: val, Remove: !set}
	in.author(&editRec{key: key, coalesce: true, text: text, what: ref.f.Title, anchor: form.Anchor(b.Config, ref.path),
		cur: func(b form.Block) string { return form.StartOf(b.Config, ref.path) },
		now: func(b form.Block) string { return form.NowText(ref.f, b.Config, ref.path) },
		mk: func(b form.Block) ([]form.Op, string, error) {
			patch, _, err := leaf.Patch(b.Config, true) // the start was checked on release
			if err != nil {
				return nil, "", err
			}
			merged, err := form.MergePatch(b.Config, patch)
			if err != nil {
				return nil, "", err
			}
			return []form.Op{form.Configure(b.ID, patch)}, form.StartOf(merged, ref.path), nil
		}}, b)
	in.st.clearDirty(key)
}

// ---- structure: remove, map entries ----------------------------------------------

func (in *inspector) structural(r *editRec) {
	in.setProblem(r.key, "")
	in.enqueue(r)
	in.update()
}

func (in *inspector) removeItem(listKey string, index int) {
	ref, ok := in.fields[listKey]
	b, bok := in.view(in.sel)
	if !ok || !bok {
		return
	}
	itemPath := form.Join(ref.path, strconv.Itoa(index))
	in.structural(&editRec{key: "item:" + itemPath, label: "Removing...", noPrompt: true,
		start: form.StartOf(b.Config, itemPath),
		cur:   func(b form.Block) string { return form.StartOf(b.Config, itemPath) },
		mk: func(b form.Block) ([]form.Op, string, error) {
			_, patch, err := form.ArrayRemove(b.Config, ref.path, index)
			return []form.Op{form.Configure(b.ID, patch)}, "", err
		}})
}

func (in *inspector) addEntry(mapKey string) {
	ref, ok := in.fields[mapKey]
	if !ok {
		return
	}
	st := in.st
	k := strings.TrimSpace(st.dirty[keyMapKey+ref.path])
	v := st.dirty[keyMapVal+ref.path]
	if k == "" {
		in.setProblem(mapKey, "Enter a name for the entry.")
		return
	}
	val, set, err := form.Coerce(ref.f.Items, v)
	if err == nil && !set {
		err = errors.New("Enter a value.")
	}
	if err != nil {
		in.setProblem(mapKey, err.Error())
		return
	}
	st.clearDirty(keyMapKey + ref.path)
	st.clearDirty(keyMapVal + ref.path)
	// The map is found again by its parent's stable id when the entry is
	// released: the list may have changed around it while the entry waited.
	cur, _ := in.view(in.sel)
	anchor := form.Anchor(cur.Config, ref.path)
	in.structural(&editRec{key: mapKey, label: "Saving...", anchor: anchor, what: "the new entry “" + k + "”", where: blockLabel(cur),
		mk: func(b form.Block) ([]form.Op, string, error) {
			path, ok := form.ResolveAnchor(b.Config, anchor)
			if !ok {
				return nil, "", errGone
			}
			_, patch, err := form.PatchFor(b.Config, form.Join(path, k), val, false)
			return []form.Op{form.Configure(b.ID, patch)}, "", err
		}})
}

const toastFor = 8 * time.Second

// toast shows a short message on the page, whether or not the inspector is
// open, and takes it down after a few seconds. The test hook keeps the last
// one as lastNotice.
func (in *inspector) toast(msg string) {
	in.toastEl.Set("textContent", msg)
	in.toastEl.Set("hidden", false)
	in.hook.SetNotice(msg)
	publish(in.hook)
	if in.toastTimer != nil {
		in.toastTimer.Stop()
	}
	in.toastTimer = time.AfterFunc(toastFor, func() {
		in.loop.post(func() { in.toastEl.Set("hidden", true) })
	})
}

// errGone says that what an edit was for is no longer in the snapshot.
var errGone = errors.New("gone")

func blockLabel(b form.Block) string {
	if b.DisplayName != "" {
		return b.DisplayName
	}
	return b.Slug
}

// targetGone reports whether what a recorded edit was made for is gone from
// the model: its block, or the list item it was in.
func targetGone(r *editRec, m form.Model) bool {
	n, ok := m.Editor(r.root, r.node)
	if !ok {
		return true
	}
	if r.anchor != "" {
		_, ok := form.ResolveAnchor(n.Config, r.anchor)
		return !ok
	}
	return false
}

// dropGone drops an edit whose target was removed, and says so in one line in
// the inspector of its block.
func (in *inspector) dropGone(r *editRec) {
	in.dropRec(r)
	st := in.state(r.node)
	where := "the item it belongs to"
	_, blockThere := in.model.Editor(r.root, r.node)
	if !blockThere {
		where = r.where
	}
	what := r.what
	if what == "" {
		what = "a field"
	}
	st.notice = form.DroppedNotice(what, where)
	if form.NeedsToast(!blockThere, in.sel, r.node) {
		in.toast(st.notice) // the sheet's line would not be seen
	}
	st.force[r.key] = true
	delete(st.start, r.key)
}

func (in *inspector) removeEntry(mapKey, entryPath string) {
	b, ok := in.view(in.sel)
	if !ok {
		return
	}
	in.structural(&editRec{key: mapKey, label: "Removing...", noPrompt: true,
		start: form.StartOf(b.Config, entryPath),
		cur:   func(b form.Block) string { return form.StartOf(b.Config, entryPath) },
		mk: func(b form.Block) ([]form.Op, string, error) {
			_, patch, err := form.PatchFor(b.Config, entryPath, nil, true)
			return []form.Op{form.Configure(b.ID, patch)}, "", err
		}})
}

// ---- the inline add form -----------------------------------------------------

// addItem opens the inline form that adds an item to a list. The form belongs
// to the list's parent by its stable id (the anchor), so it stays with that
// parent when items are added or removed around it.
func (in *inspector) addItem(listKey string) {
	ref, ok := in.fields[listKey]
	anchor := in.anchors[listKey]
	if !ok || ref.form != "" || anchor == "" || in.st.adds[anchor] != nil {
		return
	}
	in.st.adds[anchor] = &addForm{item: ref.f.Items, skeleton: form.Skeleton(ref.f.Items, newStableID)}
	in.update()
}

func (in *inspector) cancelAdd(anchor string) {
	if af := in.st.adds[anchor]; af != nil && !af.saving {
		in.st.closeAdd(anchor)
		in.update()
	}
}

// controlText is what a control holds now.
func controlText(e js.Value, f *form.Field) string {
	if f.Kind == form.Boolean {
		return strconv.FormatBool(e.Get("checked").Bool())
	}
	return e.Get("value").String()
}

// saveAdd sends the add form as one append, built from what its controls hold
// now. It stays open with "Saving..." until the write is accepted; on failure
// it stays open with the reason.
func (in *inspector) saveAdd(anchor string) {
	af := in.st.adds[anchor]
	if af == nil || af.saving {
		return
	}
	var fields []form.AddField
	keys := map[string]string{} // path -> control key
	for key, ref := range in.fields {
		if ref.form != anchor {
			continue
		}
		if c := in.ctl[key]; c != nil && !c.main.IsUndefined() {
			fields = append(fields, form.AddField{F: ref.f, Path: ref.path, Text: controlText(c.main, ref.f)})
			keys[ref.path] = key
		}
	}
	for _, f := range fields {
		in.setProblem(keys[f.Path], "")
	}
	value, err := form.CollectAdd(af.item, af.skeleton, fields)
	var fe *form.FieldError
	if errors.As(err, &fe) {
		in.setProblem(keys[fe.Path], fe.Err.Error())
		af.err = "Fix the field marked below, then save."
		in.update()
		return
	}
	if err != nil {
		af.err = err.Error()
		in.update()
		return
	}
	if missing := form.Missing(af.item, value); len(missing) > 0 {
		var names []string
		for _, m := range missing {
			if toks := form.Tokens(m); len(toks) > 0 {
				names = append(names, form.Title(toks[len(toks)-1]))
			} else {
				names = append(names, "a value")
			}
		}
		af.err = "Fill in " + strings.Join(names, ", ") + " first."
		in.update()
		return
	}
	if b, ok := in.view(in.sel); ok {
		if list, ok := form.ResolveAnchor(b.Config, anchor); ok {
			if msg := form.NewColumnDefaultProblem(list, value); msg != "" {
				in.setProblem(keys["/default"], msg)
				af.err = "Fix the field marked below, then save."
				in.update()
				return
			}
		}
	}
	af.saving, af.err = true, ""
	in.enqueue(&editRec{key: "add:" + anchor, add: anchor, label: "Saving...",
		mk: func(b form.Block) ([]form.Op, string, error) {
			path, ok := form.ResolveAnchor(b.Config, anchor)
			if !ok {
				return nil, "", errors.New("The item this belongs to is gone.")
			}
			_, patch, err := form.ArrayAppend(b.Config, path, value)
			return []form.Op{form.Configure(b.ID, patch)}, "", err
		}})
	in.update()
}

// ---- held edits ---------------------------------------------------------------

func (in *inspector) confirmLostReply(r *editRec) bool {
	b, ok := in.model.Editor(r.root, r.node)
	st := in.state(r.node)
	if !ok || st.edits[r.key] != r.id || targetGone(r, in.model) {
		return false
	}
	current := r.cur(b)
	start, confirmed := r.start, false
	if in.model.Revision == r.ackRev {
		start, confirmed = st.shown.Recover(r.key, r.start, r.after, current)
	}
	if _, dirty := st.dirty[r.key]; dirty {
		if in.model.Revision < r.ackRev && current == r.start {
			st.shown.AwaitReply(r.key, r.start, r.after, in.model.Revision, st.start, st.sent)
		} else {
			st.start[r.key] = start
		}
	}
	if confirmed {
		in.dropRec(r)
		st.notice = "The draft shows your change to " + r.what + "."
	}
	return confirmed
}

// applyHeld retries an unconfirmed edit or explicitly overrides a conflict.
func (in *inspector) applyHeld(key string) {
	r := in.recOf(in.sel, key)
	if r == nil || r.state != recHeld {
		return
	}
	if _, dirty := in.st.dirty[key]; dirty {
		return // a newer, possibly invalid draft now owns this field
	}
	if r.waitingForReply() {
		// Not sent yet. Resolve the predecessor, not this draft.
		in.noteShown(key, true)
		if in.st.sent[key].Unconfirmed {
			delete(in.st.sent, key)
		}
	} else if r.unconfirmed && in.confirmLostReply(r) {
		in.update()
		return
	}
	// A retry is not permission to replace a different server value.
	r.apply, r.state = !r.unconfirmed, recQueued
	r.unconfirmed = false
	in.q.Push(form.Edit{Key: queueKey(r.node, r.key), Scope: []string{r.node}, Coalesce: r.coalesce, Tag: strconv.FormatUint(r.id, 10)})
	in.pump()
	in.update()
}

// discardHeld drops an edit the person chose not to apply: the control shows
// the server value again.
func (in *inspector) discardHeld(key string) {
	if r := in.recOf(in.sel, key); r != nil && r.state == recHeld {
		in.dropRec(r)
		if in.st.sent[key].Unconfirmed {
			delete(in.st.sent, key)
		}
		in.st.force[key] = true
		in.update()
	}
}

// ---- reset, notes -------------------------------------------------------------

func (in *inspector) resetField(key string) {
	c := in.ctl[key]
	_, ok := in.view(in.sel)
	if c == nil || c.node == nil || !ok || !c.node.Pinned || in.st.resetting[key] {
		return
	}
	path := c.node.ResetPath
	in.st.resetting[key] = true
	in.setProblem(key, "")
	in.enqueue(&editRec{key: key, label: "Resetting...",
		mk: func(b form.Block) ([]form.Op, string, error) { return []form.Op{form.FieldReset(b.ID, path)}, "", nil }})
	in.update()
}

func (in *inspector) addNote() {
	st := in.st
	body := strings.TrimSpace(st.dirty[keyNoteNew])
	if body == "" {
		in.setProblem(keyNoteNew, "Write a note first.")
		return
	}
	if st.noteBusy {
		return
	}
	st.noteBusy = true
	in.setProblem(keyNoteNew, "")
	node := in.sel
	in.enqueue(&editRec{key: keyNoteNew, text: st.dirty[keyNoteNew],
		mk: func(form.Block) ([]form.Op, string, error) { return []form.Op{form.NoteAdd(node, body)}, "", nil }})
	in.update()
}

func (in *inspector) resolveNote(id string) {
	key := "note:" + id
	if in.st.resolving[id] {
		return
	}
	in.st.resolving[id] = true
	in.setProblem(key, "")
	in.enqueue(&editRec{key: key,
		mk: func(form.Block) ([]form.Op, string, error) { return []form.Op{form.NoteResolve(id)}, "", nil }})
	in.update()
}

func newStableID(prefix string) string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%s%d", prefix, time.Now().UnixNano())
	}
	return prefix + hex.EncodeToString(b[:])
}

// ---- write queue -----------------------------------------------------------

func (in *inspector) enqueue(r *editRec) { in.enqueueFor(in.sel, r) }

// enqueueFor queues an edit of a block that may no longer be on screen, such
// as the source an upload sets once it is stored.
func (in *inspector) enqueueFor(node string, r *editRec) {
	in.track(node, r)
	in.q.Push(form.Edit{Key: queueKey(r.node, r.key), Scope: []string{r.node}, Coalesce: r.coalesce, Tag: strconv.FormatUint(r.id, 10)})
	in.pump()
}

func (in *inspector) track(node string, r *editRec) {
	in.nextRec++
	r.id, r.node, r.state = in.nextRec, node, recQueued
	r.root = node
	if node == in.sel {
		r.root = in.root
	}
	in.state(node).edits[r.key] = r.id
	in.recs = append(in.recs, r)
}

func (in *inspector) recFor(e form.Edit) *editRec {
	for _, r := range in.recs {
		if strconv.FormatUint(r.id, 10) == e.Tag {
			return r
		}
	}
	return nil
}

// pump starts every queued write that nothing is in the way of.
func (in *inspector) pump() {
	for {
		e, ok := in.q.Next()
		if !ok {
			return
		}
		r := in.recFor(e)
		if r == nil {
			in.q.Failed(e)
			continue
		}
		in.launch(e, r)
	}
}

// launch releases an edit: it is checked against, and built from, the latest
// snapshot.
func (in *inspector) launch(e form.Edit, r *editRec) {
	b, ok := in.model.Nodes[r.node]
	if !ok || targetGone(r, in.model) {
		in.q.Failed(e)
		in.dropGone(r)
		in.update()
		return
	}
	if r.cur != nil && !r.apply && r.cur(b) != r.start {
		if r.noPrompt {
			in.finish(e, r, 409, `{"code":"conflict"}`, nil)
			return
		}
		// Someone changed it since the person began. Ask; send nothing.
		in.q.Failed(e)
		r.state, r.nowText = recHeld, r.now(b)
		in.update()
		return
	}
	ops, after, err := r.mk(b)
	if errors.Is(err, errGone) {
		in.q.Failed(e)
		in.dropGone(r)
		in.update()
		return
	}
	if err != nil {
		body, _ := json.Marshal(map[string]string{"code": "invalid", "error": "model: invalid: " + err.Error()})
		in.finish(e, r, 400, string(body), nil)
		return
	}
	r.after, r.state = after, recSending
	base := in.model.Revision // the latest snapshot: what was checked above is what the server has
	r.ackRev = base + 1       // only this revision can confirm a lost reply
	go func() {
		status, text, err := in.live.sendEdit(ops, base)
		in.loop.post(func() { in.finish(e, r, status, text, err) })
	}()
}

// finish applies the answer to a write. It acts on the block the write was
// made for, which may no longer be the one on screen.
func (in *inspector) finish(e form.Edit, r *editRec, status int, text string, err error) {
	defer func() {
		in.pump()
		in.evict()
		if in.haveModel {
			in.update()
		}
	}()
	node, key := splitQueueKey(e.Key)
	if r.root != node && in.recFor(e) != r {
		// A snapshot detached this child during the request. Even if it
		// returns, the answer must not modify the new editor state.
		in.q.Failed(e)
		in.live.refresh()
		return
	}
	st := in.state(node)
	delete(st.resetting, key)
	if err == nil && status == 200 {
		var res struct {
			Revision int64 `json:"revision"`
			Seq      int64 `json:"seq"`
		}
		_ = json.Unmarshal([]byte(text), &res)
		in.q.Done(e, res.Revision)
		r.state, r.ackRev = recAcked, res.Revision
		if r.typed || r.after != "" { // clearing intent is also an acknowledged write
			// Theirs: a snapshot that shows it is not a change made elsewhere.
			// AtAck accounts for snapshots applied before this ack arrived.
			w := form.OwnWrite{Value: r.after, Rev: res.Revision}
			cur := ""
			if node == in.sel {
				cur = in.startOf(r.key)
			}
			store, adoptNow := w.AtAck(in.model.Revision, cur)
			switch {
			case store:
				st.sent[r.key] = w
			case adoptNow && node == in.sel:
				st.shown.Adopt(r.key, cur, w.Value)
			}
		}
		if in.model.Revision >= res.Revision {
			in.dropRec(r) // the snapshot already shows it
		}
		if r.add != "" {
			st.closeAdd(r.add) // saved: the item comes from the snapshot
		}
		delete(st.problems, key)
		if key == keyStarter {
			st.starter = nil
		}
		if key == keyNoteNew {
			st.noteBusy = false
			st.clearDirty(keyNoteNew)
			if node == in.sel {
				in.clearNoteBox()
			}
		}
		if res.Seq == 0 || in.hook.Snapshot().Live != "open" {
			in.live.refresh() // the event may never arrive
		}
		return
	}
	in.q.Failed(e)
	p := form.ParseProblem(status, []byte(text))
	if err != nil {
		p = form.ParseProblem(0, nil)
	}
	consoleError("change:", key, p.Message)
	if p.Unconfirmed() && r.typed {
		if in.confirmLostReply(r) {
			return
		}
		in.live.refresh()
		_, dirty := st.dirty[key]
		if !p.HoldDraft(r.id, st.edits[key], dirty) {
			in.dropRec(r)
			return
		}
		// Keep it out of dirty: blur, closing the sheet and switching
		// blocks all flush dirty fields without asking.
		r.state, r.unconfirmed = recHeld, true
		if node != in.sel || in.dismissed {
			in.toast(r.where + ": Save not confirmed. Reconnect, then reopen the field to retry or discard.")
		}
		return
	}
	if p.Unconfirmed() && (key != keyStarter || node != in.sel || in.dismissed) {
		in.toast(blockLabel(in.model.Nodes[node]) + ": " + p.Message)
	}
	in.dropRec(r)
	if r.add != "" {
		if af := st.adds[r.add]; af != nil {
			af.saving, af.err = false, p.Message // stays open, with the reason
		}
		return
	}
	st.problems[key] = p.Message
	if key == keyStarter {
		if p.Unconfirmed() && st.starter != nil {
			st.starter.unconfirmed = r.text
		}
		if p.Stale() || p.Unconfirmed() {
			in.live.refresh()
		}
		return // keep the draft and its original page, even on a conflict
	}
	if key == keyNoteNew {
		st.noteBusy = false
	}
	if strings.HasPrefix(key, "note:") {
		delete(st.resolving, strings.TrimPrefix(key, "note:"))
	}
	if p.Stale() {
		st.clearDirty(key)
		st.force[key] = true
		in.live.refresh() // show the server's value
	} else if r.text != "" && key != keyNoteNew {
		st.dirty[key] = r.text // keep what was typed, next to the reason
	}
}

func (in *inspector) dropRec(r *editRec) {
	kept := in.recs[:0]
	for _, o := range in.recs {
		if o != r {
			kept = append(kept, o)
		}
	}
	in.recs = kept
}

func (in *inspector) setProblem(key, msg string) {
	if msg == "" {
		delete(in.st.problems, key)
	} else {
		in.st.problems[key] = msg
	}
	if c := in.ctl[key]; c != nil && !c.problem.IsUndefined() {
		c.problem.Set("textContent", msg)
	}
}
