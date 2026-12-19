//go:build js

package main

import (
	"math"
	"strconv"
	"strings"
	"syscall/js"

	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/hook"
	"github.com/lawzava/schematic/ui/proj"
)

// saving adds the "Saving..." note to a label row.
func (in *inspector) saving(row js.Value, c *ctlRef) {
	c.status = in.sc.el("span", "sc-saving", "aria-live", "polite")
	row.Call("appendChild", c.status)
}

// promptBox asks how to handle a conflict or an unconfirmed save.
func (in *inspector) promptBox(wrap js.Value, c *ctlRef, key string) {
	s := in.sc
	c.prompt = s.el("div", "sc-prompt", "role", "alert")
	c.prompt.Set("hidden", true)
	c.promptMsg = s.el("div", "")
	apply := s.text("button", "sc-btn primary", "Apply mine", "type", "button", "id", ctlID("apply", key))
	c.apply = apply
	discard := s.text("button", "sc-btn", "Discard mine", "type", "button", "id", ctlID("discard", key))
	s.listen(apply, "click", func(js.Value) { in.applyHeld(key) })
	s.listen(discard, "click", func(js.Value) { in.discardHeld(key) })
	row := s.el("div", "sc-add-row")
	appendAll(row, apply, discard)
	appendAll(c.prompt, c.promptMsg, row)
	wrap.Call("appendChild", c.prompt)
}

// sanitize makes a string fit for an element ID.
func sanitize(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			sb.WriteRune(r)
		default:
			sb.WriteByte('-')
		}
	}
	return sb.String()
}

func ctlID(prefix, key string) string { return "sc-" + prefix + "-" + sanitize(key) }

// textareaKeys are free-text string properties that get a text area.
var textareaKeys = map[string]bool{"source": true, "seedHints": true, "body": true, "expression": true, "description": true}

// rebuild draws the whole sheet content for the block.
func (in *inspector) rebuild(b form.Block, tree *form.Node, fromServer bool, children []form.LogicChild) {
	focus := in.focusState()
	scroll := 0.0
	if in.sc != nil && in.builtFor == b.ID {
		scroll = in.body.Get("scrollTop").Float()
	} else {
		focus = focusInfo{} // another block: nothing to carry over
	}
	old := in.sc
	in.sc = newScope(in.loop)
	in.builtFor = b.ID
	in.ctl = map[string]*ctlRef{}
	in.fields = map[string]fieldRef{}
	in.fixed = map[string]js.Value{}
	in.up = uploadCtl{}
	in.syncStarter = nil

	frag := document.Call("createDocumentFragment")
	if b.Parent != "" {
		back := in.sc.text("button", "sc-btn sc-logic-link", "← Back to logic", "type", "button", "id", "sc-logic-back", "data-key", "logic:back")
		in.fixed["logic:back"] = back
		in.sc.listen(back, "click", func(js.Value) { in.navigate(b.Parent) })
		appendAll(frag, back, in.configSection(tree, fromServer), in.nameSection(), in.intentSection())
	} else {
		if b.Kind == "logic" {
			appendAll(frag, in.starterSection(b.ID), in.logicSection(children))
		} else if b.Kind == "data" {
			frag.Call("appendChild", in.rowsSection(b))
		}
		appendAll(frag, in.nameSection(), in.intentSection(), in.configSection(tree, fromServer))
	}
	frag.Call("appendChild", in.notesSection(b))
	in.runs.attach(frag, b)
	in.body.Call("replaceChildren", frag)
	if old != nil {
		old.close()
	}
	in.body.Set("scrollTop", scroll)
	in.restoreFocus(focus)
}

func (in *inspector) logicSection(children []form.LogicChild) js.Value {
	sec := in.section("Triggers and steps")
	if len(children) == 0 {
		sec.Call("appendChild", in.sc.text("div", "sc-empty", "No triggers or steps yet."))
	}
	for _, c := range children {
		label := c.Label
		kind := proj.KindLabel(c.Kind)
		if c.Route != "" {
			label = c.Route
			if c.Label != label && c.Label != c.Slug {
				kind += " · " + c.Label
			}
		}
		if c.Slug != "" && c.Slug != label {
			kind += " · " + c.Slug
		}
		key := "logic:child:" + c.ID
		btn := in.sc.el("button", "sc-btn sc-logic-link", "type", "button", "data-child", c.ID, "data-key", key)
		in.fixed[key] = btn
		appendAll(btn, in.sc.text("span", "", label), in.sc.text("span", "sc-help", kind))
		in.sc.listen(btn, "click", func(js.Value) { in.navigate(c.ID) })
		sec.Call("appendChild", btn)
	}
	return sec
}

// focusInfo is the control that has the keyboard focus, with what is in it.
type focusInfo struct {
	key        string
	start, end int
	value      string
	hasValue   bool // a text control: its draft is carried over to the new one
	checkbox   bool // a checkbox: its checked state is carried over instead
	checked    bool
}

func (in *inspector) focusState() focusInfo {
	a := document.Get("activeElement")
	if a.IsNull() || a.IsUndefined() || !in.body.Call("contains", a).Bool() {
		return focusInfo{}
	}
	k := a.Call("getAttribute", "data-key")
	if k.IsNull() {
		return focusInfo{}
	}
	fi := focusInfo{key: k.String(), start: -1}
	if ss := a.Get("selectionStart"); ss.Type() == js.TypeNumber {
		fi.start, fi.end = ss.Int(), a.Get("selectionEnd").Int()
	}
	if a.Get("type").String() == "checkbox" {
		fi.checkbox, fi.checked = true, a.Get("checked").Bool()
	} else if a.Get("value").Type() == js.TypeString {
		fi.value, fi.hasValue = a.Get("value").String(), true
	}
	return fi
}

// restoreFocus focuses the new control for the one that had the focus. Its
// text is put back first: the old control held what the person was typing, and
// the sync that follows leaves a focused control alone.
func (in *inspector) restoreFocus(fi focusInfo) {
	if fi.key == "" {
		return
	}
	var target js.Value
	if f, ok := in.fixed[fi.key]; ok {
		target = f
	} else if c := in.ctl[fi.key]; c != nil {
		target = c.main
	}
	if target.IsUndefined() || target.IsNull() {
		return
	}
	if fi.hasValue {
		target.Set("value", fi.value)
	}
	if fi.checkbox {
		target.Set("checked", fi.checked)
	}
	target.Call("focus", map[string]any{"preventScroll": true})
	if fi.start >= 0 && target.Get("setSelectionRange").Type() == js.TypeFunction {
		target.Call("setSelectionRange", fi.start, fi.end)
	}
}

func (in *inspector) section(title string) js.Value {
	sec := in.sc.el("section", "sc-sec", "aria-label", title)
	sec.Call("appendChild", in.sc.text("h3", "", title))
	return sec
}

// field wires a text control to its key: typing records, leaving the control
// commits.
func (in *inspector) wireText(main js.Value, key string) {
	var events form.TextEvents
	in.sc.listen(main, "input", func(js.Value) {
		value := main.Get("value").String()
		events.Input(value)
		in.onInput(key, value)
	})
	in.sc.listen(main, "change", func(js.Value) {
		if value := main.Get("value").String(); events.Change(value) {
			in.onInput(key, value)
		}
		in.commitText(key)
	})
}

// fixedText is one of the always-present text controls: name, slug, intent.
func (in *inspector) fixedText(key, label, id string, multiline bool, help string) js.Value {
	s := in.sc
	wrap := s.el("div", "sc-field")
	row := s.el("div", "sc-flabel")
	appendAll(row, s.text("label", "", label, "for", id))
	var main js.Value
	if multiline {
		main = s.el("textarea", "", "id", id, "data-key", key, "rows", "4", "autocapitalize", "sentences", "enterkeyhint", "enter")
	} else {
		main = s.el("input", "", "id", id, "data-key", key, "type", "text", "autocomplete", "off", "autocapitalize", "none",
			"spellcheck", "false", "enterkeyhint", "done")
	}
	problem := s.el("div", "sc-problem", "role", "alert")
	appendAll(wrap, row, main)
	if help != "" {
		wrap.Call("appendChild", s.text("div", "sc-help", help))
	}
	wrap.Call("appendChild", problem)
	c := &ctlRef{main: main, problem: problem}
	in.saving(row, c)
	in.promptBox(wrap, c, key)
	in.fixed[key] = main
	in.ctl[key] = c
	in.wireText(main, key)
	return wrap
}

func (in *inspector) nameSection() js.Value {
	sec := in.section("Name")
	appendAll(sec,
		in.fixedText(keyName, "Name", "sc-name", false, ""),
		in.fixedText(keySlug, "Slug", "sc-slug", false, "Lowercase letters, digits, - and _."))
	return sec
}

func (in *inspector) intentSection() js.Value {
	sec := in.section("Intent")
	f := in.fixedText(keyIntent, "What is this block for?", "sc-intent", true, "")
	f.Call("querySelector", "textarea").Call("setAttribute", "placeholder", "Why it exists and what it should do. People and agents read this.")
	sec.Call("appendChild", f)
	return sec
}

func (in *inspector) configSection(tree *form.Node, fromServer bool) js.Value {
	sec := in.section("Configuration")
	switch {
	case in.mode == kindsIdle || in.mode == kindsLoading:
		sec.Call("appendChild", in.sc.text("div", "sc-help", "Loading fields..."))
		return sec
	case !fromServer:
		sec.Call("appendChild", in.sc.text("div", "sc-help",
			"The server has no field definitions for this kind, so the fields follow the saved values."))
	}
	if len(tree.Children) == 0 {
		sec.Call("appendChild", in.sc.text("div", "sc-empty", "This block has no settings."))
		return sec
	}
	for _, c := range tree.Children {
		in.renderNode(sec, c, "")
	}
	return sec
}

func (in *inspector) renderNode(parent js.Value, n *form.Node, ctx string) {
	s := in.sc
	switch n.Type {
	case form.NGroup:
		fs := s.el("fieldset", "sc-group")
		fs.Call("appendChild", s.text("legend", "", n.Label))
		for _, c := range n.Children {
			in.renderNode(fs, c, ctx)
		}
		parent.Call("appendChild", fs)
	case form.NScalar:
		parent.Call("appendChild", in.scalarField(n, ctx))
	case form.NList:
		parent.Call("appendChild", in.listField(n))
	case form.NMap:
		parent.Call("appendChild", in.mapField(n))
	}
}

// sourceControls adds the source chip and the reset button to a label row.
func (in *inspector) sourceControls(row js.Value, c *ctlRef, n *form.Node) {
	if !n.ShowSource {
		return
	}
	s := in.sc
	c.chip = s.el("span", "sc-chip", "id", ctlID("src", n.Key))
	if n.Inherited || n.ChipOnly {
		row.Call("appendChild", c.chip) // a field in a list item: nothing to reset here
		return
	}
	c.reset = s.text("button", "sc-btn sc-reset", "Reset", "type", "button", "id", ctlID("reset", n.Key),
		"aria-label", "Reset "+n.Label+" to its default")
	c.reset.Set("hidden", true)
	c.why = s.el("span", "sc-why", "id", ctlID("why", n.Key))
	c.why.Set("hidden", true)
	appendAll(row, c.chip, c.reset, c.why)
	key := n.Key
	s.listen(c.reset, "click", func(js.Value) { in.resetField(key) })
}

func (in *inspector) scalarField(n *form.Node, ctx string) js.Value {
	s := in.sc
	f := n.Field
	id := ctlID("f", n.Key)
	aria := n.Label
	if ctx != "" {
		aria += ", " + ctx
	}
	wrap := s.el("div", "sc-field")
	row := s.el("div", "sc-flabel")
	c := &ctlRef{node: n}
	in.ctl[n.Key] = c
	in.fields[n.Key] = fieldRef{f: f, path: n.Path, form: n.Form}
	key := n.Key

	var main, control js.Value
	switch f.Kind {
	case form.Boolean:
		row.Call("appendChild", s.text("span", "sc-flabel-text", n.Label))
		main = s.el("input", "", "type", "checkbox", "id", id, "data-key", key, "aria-label", aria)
		control = s.el("label", "sc-check", "for", id, "id", ctlID("chk", n.Key))
		appendAll(control, main, s.text("span", "", "Enabled"))
		s.listen(main, "change", func(js.Value) {
			v := "false"
			if main.Get("checked").Bool() {
				v = "true"
			}
			in.onInput(key, v)
			in.commitText(key)
		})
	case form.Enum:
		row.Call("appendChild", s.text("label", "", n.Label, "for", id))
		main = s.el("select", "", "id", id, "data-key", key, "aria-label", aria)
		c.blank = s.text("option", "", "Not set")
		c.blank.Set("value", "")
		main.Call("appendChild", c.blank)
		for _, o := range f.Options {
			opt := s.text("option", "", o)
			opt.Set("value", o)
			main.Call("appendChild", opt)
		}
		control = main
		s.listen(main, "change", func(js.Value) {
			in.onInput(key, main.Get("value").String())
			in.commitText(key)
		})
	default:
		row.Call("appendChild", s.text("label", "", n.Label, "for", id))
		if f.Kind == form.JSON || (f.Kind == form.String && f.MinLen == 0 && textareaKeys[f.Key]) {
			class := ""
			if f.Kind == form.JSON {
				class = "mono"
			}
			main = s.el("textarea", class, "id", id, "data-key", key, "rows", "3", "aria-label", aria, "spellcheck", "false",
				"autocapitalize", "none", "autocomplete", "off")
		} else {
			main = s.el("input", "", "id", id, "data-key", key, "type", "text", "aria-label", aria, "autocomplete", "off",
				"autocapitalize", "none", "spellcheck", "false", "enterkeyhint", "done")
			// A credential field holds the name of an environment value or secret
			// (M4.6): offer the names the Environment panel lists, and never ask
			// for the value here.
			if strings.HasPrefix(n.Path, "/credentials/") {
				main.Call("setAttribute", "list", envNamesList)
				main.Call("setAttribute", "placeholder", "Name from Environment")
			}
			switch f.Kind {
			case form.Integer:
				main.Call("setAttribute", "inputmode", "numeric")
			case form.Number:
				main.Call("setAttribute", "inputmode", "decimal")
			}
		}
		control = main
		in.wireText(main, key)
	}
	c.main = main
	in.sourceControls(row, c, n)
	if !n.Inline {
		in.saving(row, c)
	}
	c.problem = s.el("div", "sc-problem", "role", "alert")
	appendAll(wrap, row, control)
	// The schema's description is a hint under the control, like the slug's.
	if f.Description != "" {
		help := ctlID("help", n.Key)
		wrap.Call("appendChild", s.text("div", "sc-help", f.Description, "id", help))
		main.Call("setAttribute", "aria-describedby", help)
	}
	wrap.Call("appendChild", c.problem)
	if in.takesUpload(n) {
		wrap.Call("appendChild", in.uploadControl())
	}
	if !n.Inline {
		in.promptBox(wrap, c, key)
	}
	return wrap
}

func (in *inspector) listField(n *form.Node) js.Value {
	s := in.sc
	wrap := s.el("div", "sc-field sc-list")
	row := s.el("div", "sc-flabel")
	row.Call("appendChild", s.text("span", "sc-flabel-text", n.Label))
	c := &ctlRef{node: n}
	in.ctl[n.Key] = c
	in.fields[n.Key] = fieldRef{f: n.Field, path: n.Path, form: n.Form}
	in.sourceControls(row, c, n)
	if !n.Inline {
		in.saving(row, c)
	}
	wrap.Call("appendChild", row)
	key := n.Key
	seen, ok := in.st.lists[n.Key]
	if !ok {
		seen = -1
	}
	for _, it := range n.Children {
		wrap.Call("appendChild", in.itemCard(n, it, seen))
	}
	in.st.lists[n.Key] = len(n.Children)
	c.problem = s.el("div", "sc-problem", "role", "alert")
	if n.Sub != nil {
		wrap.Call("appendChild", in.addCard(n, c))
	} else {
		add := s.text("button", "sc-btn", n.AddLabel, "type", "button", "id", ctlID("add", n.Key))
		s.listen(add, "click", func(js.Value) { in.addItem(key) })
		wrap.Call("appendChild", add)
		if n.Inline {
			add.Set("disabled", true)
			wrap.Call("appendChild", s.text("div", "sc-help", saveParentFirst))
		}
	}
	wrap.Call("appendChild", c.problem)
	return wrap
}

const saveParentFirst = "Save the parent first."

// addCard is the inline form that adds an item to a list. It is a card of its
// own, outside the config: Save sends one append, Cancel closes it.
func (in *inspector) addCard(n *form.Node, c *ctlRef) js.Value {
	s := in.sc
	key := in.anchors[n.Key] // the form belongs to the list's parent, by its id
	card := s.el("div", "sc-item sc-addform", "id", ctlID("addform", n.Key), "role", "group",
		"aria-label", n.AddLabel)
	card.Call("appendChild", s.text("div", "sc-addform-title", n.AddLabel))
	body := s.el("div", "sc-itembody")
	for _, ch := range n.Sub.Children {
		in.renderNode(body, ch, "")
	}
	c.addErr = s.el("div", "sc-problem", "role", "alert")
	c.save = s.text("button", "sc-btn primary", "Save", "type", "button", "id", ctlID("save", n.Key))
	s.listen(c.save, "click", func(js.Value) { in.saveAdd(key) })
	c.cancel = s.text("button", "sc-btn", "Cancel", "type", "button", "id", ctlID("cancel", n.Key))
	s.listen(c.cancel, "click", func(js.Value) { in.cancelAdd(key) })
	row := s.el("div", "sc-add-row")
	appendAll(row, c.save, c.cancel)
	appendAll(body, c.addErr, row)
	card.Call("appendChild", body)
	return card
}

func (in *inspector) itemCard(list, it *form.Node, seen int) js.Value {
	s := in.sc
	open, known := in.st.open[it.Key]
	if !known {
		open = itemStartsOpen(list, it, seen)
	}
	d := s.el("details", "sc-item", "id", ctlID("item", it.Key))
	if open {
		d.Set("open", true)
	}
	sum := s.el("summary", "sc-summary", "id", ctlID("sum", it.Key))
	label := s.text("span", "", it.Label)
	c := &ctlRef{node: it, main: d, sum: s.text("span", "sc-item-sum", it.Summary)}
	in.ctl[it.Key] = c
	appendAll(sum, label, c.sum)
	in.saving(sum, c)
	d.Call("appendChild", sum)
	s.listen(d, "toggle", func(js.Value) { in.st.open[it.Key] = d.Get("open").Bool() })
	body := s.el("div", "sc-itembody")
	for _, ch := range it.Children {
		if ch.Type == form.NScalar && ch.Field.Kind != form.Boolean && len(it.Children) == 1 {
			ch.Label = "Value"
		}
		in.renderNode(body, ch, it.Label)
	}
	listKey, idx := list.Key, it.Index
	rm := s.text("button", "sc-btn danger", "Remove "+strings.ToLower(it.Label), "type", "button", "id", ctlID("rm", it.Key))
	s.listen(rm, "click", func(js.Value) { in.removeItem(listKey, idx) })
	body.Call("appendChild", rm)
	d.Call("appendChild", body)
	return d
}

func (in *inspector) mapField(n *form.Node) js.Value {
	s := in.sc
	wrap := s.el("div", "sc-field sc-map")
	row := s.el("div", "sc-flabel")
	row.Call("appendChild", s.text("span", "sc-flabel-text", n.Label))
	c := &ctlRef{node: n}
	in.ctl[n.Key] = c
	in.fields[n.Key] = fieldRef{f: n.Field, path: n.Path, form: n.Form}
	in.saving(row, c)
	wrap.Call("appendChild", row)
	mapKey := n.Key
	for _, e := range n.Children {
		entry := s.el("div", "sc-entry")
		main := s.el("div", "sc-entry-main")
		main.Call("appendChild", in.scalarField(e, n.Label))
		entryPath := e.Path
		rm := s.text("button", "sc-btn danger", "Remove", "type", "button", "id", ctlID("rm", e.Key),
			"aria-label", "Remove "+e.Label)
		s.listen(rm, "click", func(js.Value) { in.removeEntry(mapKey, entryPath) })
		appendAll(entry, main, rm)
		wrap.Call("appendChild", entry)
	}
	kk, vk := keyMapKey+n.Path, keyMapVal+n.Path
	addRow := s.el("div", "sc-add-row")
	k := s.el("input", "", "type", "text", "id", ctlID("mapkey", n.Key), "data-key", kk, "placeholder", "Name",
		"aria-label", "New "+strings.ToLower(n.Label)+" entry name", "autocomplete", "off", "autocapitalize", "none", "spellcheck", "false")
	v := s.el("input", "", "type", "text", "id", ctlID("mapval", n.Key), "data-key", vk, "placeholder", "Value",
		"aria-label", "New "+strings.ToLower(n.Label)+" entry value", "autocomplete", "off", "autocapitalize", "none", "spellcheck", "false")
	k.Set("value", in.st.dirty[kk])
	v.Set("value", in.st.dirty[vk])
	in.fixed[kk], in.fixed[vk] = k, v
	s.listen(k, "input", func(js.Value) { in.onInput(kk, k.Get("value").String()) })
	s.listen(v, "input", func(js.Value) { in.onInput(vk, v.Get("value").String()) })
	add := s.text("button", "sc-btn", n.AddLabel, "type", "button", "id", ctlID("add", n.Key))
	s.listen(add, "click", func(js.Value) { in.addEntry(mapKey) })
	appendAll(addRow, k, v, add)
	c.problem = s.el("div", "sc-problem", "role", "alert")
	appendAll(wrap, addRow, c.problem)
	if n.Inline {
		k.Set("disabled", true)
		v.Set("disabled", true)
		add.Set("disabled", true)
		wrap.Call("appendChild", s.text("div", "sc-help", saveParentFirst))
	}
	return wrap
}

// ---- notes -----------------------------------------------------------------

func (in *inspector) notesSection(b form.Block) js.Value {
	s := in.sc
	sec := in.section("Notes")
	notes := in.model.Notes[b.ID]
	if len(notes) == 0 {
		sec.Call("appendChild", s.text("div", "sc-empty", "No notes yet."))
	} else {
		ul := s.el("ul", "sc-notes", "aria-label", "Notes thread")
		for _, n := range notes {
			ul.Call("appendChild", in.noteItem(n))
		}
		sec.Call("appendChild", ul)
	}

	comp := s.el("div", "sc-composer")
	ta := s.el("textarea", "", "id", "sc-note-new", "data-key", keyNoteNew, "rows", "3", "aria-label", "New note",
		"placeholder", "Add a note for people and agents", "autocapitalize", "sentences", "enterkeyhint", "enter")
	ta.Set("value", in.st.dirty[keyNoteNew])
	in.fixed[keyNoteNew] = ta
	s.listen(ta, "input", func(js.Value) { in.onInput(keyNoteNew, ta.Get("value").String()) })
	s.listen(ta, "keydown", func(e js.Value) {
		if e.Get("key").String() == "Enter" && (e.Get("ctrlKey").Bool() || e.Get("metaKey").Bool()) {
			in.onInput(keyNoteNew, ta.Get("value").String())
			in.addNote()
		}
	})
	in.noteBt = s.text("button", "sc-btn primary", "Add note", "type", "button", "id", "sc-note-add")
	s.listen(in.noteBt, "click", func(js.Value) {
		in.onInput(keyNoteNew, ta.Get("value").String())
		in.addNote()
	})
	problem := s.el("div", "sc-problem", "role", "alert")
	in.ctl[keyNoteNew] = &ctlRef{main: ta, problem: problem}
	appendAll(comp, ta, problem, in.noteBt)
	sec.Call("appendChild", comp)
	return sec
}

func (in *inspector) noteItem(n form.Note) js.Value {
	s := in.sc
	cls := "sc-note"
	if n.Resolved {
		cls += " resolved"
	}
	li := s.el("li", cls, "id", ctlID("note", n.ID))
	head := s.el("div", "sc-note-head")
	chipType := n.Actor.Type
	if chipType == "" {
		chipType = "system"
	}
	head.Call("appendChild", s.text("span", "sc-chip sc-src-"+sanitize(chipType), chipType, "aria-label", "Written by "+chipType))
	head.Call("appendChild", s.text("span", "", in.actorName(n.Actor)))
	head.Call("appendChild", s.text("time", "", formatTime(n.CreatedAt), "datetime", n.CreatedAt))
	li.Call("appendChild", head)
	li.Call("appendChild", s.text("p", "sc-note-body", n.Body))
	foot := s.el("div", "sc-note-foot")
	key := "note:" + n.ID
	c := &ctlRef{}
	if n.Resolved {
		foot.Call("appendChild", s.text("span", "sc-note-state", "Resolved"))
	} else {
		id := n.ID
		c.main = s.text("button", "sc-btn", "Resolve", "type", "button", "id", ctlID("resolve", n.ID),
			"aria-label", "Resolve note: "+snippet(n.Body))
		s.listen(c.main, "click", func(js.Value) { in.resolveNote(id) })
		foot.Call("appendChild", c.main)
	}
	c.problem = s.el("div", "sc-problem", "role", "alert")
	in.ctl[key] = c
	appendAll(li, foot, c.problem)
	return li
}

func snippet(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return proj.Snippet(s, 40)
}

func (in *inspector) actorName(a form.Actor) string {
	switch a.Type {
	case "user":
		if a.Session != "" && a.Session == in.live.session {
			return "You"
		}
		return "A person"
	case "agent":
		name := a.ID
		if name == "" {
			name = "agent"
		}
		if a.Session != "" {
			name += " (" + a.Session + ")"
		}
		return name
	case "llm":
		return "Assistant"
	}
	return "System"
}

func formatTime(iso string) string {
	d := global.Get("Date").New(iso)
	if math.IsNaN(d.Call("getTime").Float()) {
		return iso
	}
	return d.Call("toLocaleString", js.Undefined(), map[string]any{"dateStyle": "short", "timeStyle": "short"}).String()
}

// ---- in-place updates ------------------------------------------------------

// setIfIdle sets a text control's value unless the person is typing in it.
func setIfIdle(e js.Value, v string) {
	if e.IsUndefined() || e.IsNull() || isActive(e) {
		return
	}
	if e.Get("value").String() != v {
		e.Set("value", v)
	}
}

func (in *inspector) typedOr(key, v string) string {
	if t, ok := in.st.dirty[key]; ok {
		return t
	}
	if r := in.recOf(in.sel, key); r != nil && r.typed {
		return r.text // committed, not in a snapshot yet
	}
	return v
}

// syncRecs shows what each control is waiting for: "Saving...", or the question
// of a held edit.
func (in *inspector) syncRecs() {
	for key, c := range in.ctl {
		r := in.recOf(in.sel, key)
		if !c.status.IsUndefined() {
			label := ""
			if r != nil && r.state != recHeld {
				label = r.label
			}
			c.status.Set("textContent", label)
		}
		if !c.prompt.IsUndefined() {
			held := r != nil && r.state == recHeld
			c.prompt.Set("hidden", !held)
			if held {
				if r.unconfirmed {
					c.promptMsg.Set("textContent", "Save not confirmed. Reconnect, then retry or discard this draft.")
					c.apply.Set("textContent", "Retry save")
				} else {
					c.promptMsg.Set("textContent", "Changed elsewhere to “"+r.nowText+"”. Apply yours anyway?")
					c.apply.Set("textContent", "Apply mine")
				}
			}
		}
	}
}

// sync refreshes values, chips, problems and button states without rebuilding.
func (in *inspector) sync(b form.Block, tree *form.Node) {
	for i := len(in.recs) - 1; i >= 0; i-- {
		r := in.recs[i]
		if r.node == in.sel && r.unconfirmed && r.state == recHeld && !r.waitingForReply() {
			in.confirmLostReply(r)
		}
	}
	if in.syncStarter != nil {
		in.syncStarter()
	}
	title := b.DisplayName
	if title == "" {
		title = b.Slug
	}
	in.titleEl.Set("textContent", title)
	in.noticeEl.Set("textContent", in.st.notice)
	in.noticeEl.Set("hidden", in.st.notice == "")
	in.subEl.Set("textContent", proj.KindLabel(b.Kind)+" · "+b.Slug)

	for key, v := range map[string]string{keyName: b.DisplayName, keySlug: b.Slug, keyIntent: b.Intent} {
		e := in.fixed[key]
		if !e.IsUndefined() {
			in.noteShown(key, isActive(e) && !in.st.force[key])
		}
		if in.st.force[key] && !e.IsUndefined() {
			e.Set("value", in.typedOr(key, v))
			continue
		}
		setIfIdle(e, in.typedOr(key, v))
	}

	tree.Walk(func(n *form.Node) {
		c := in.ctl[n.Key]
		if c == nil {
			return
		}
		c.node = n
		switch n.Type {
		case form.NScalar:
			in.syncScalar(c, n)
			in.syncSource(c, n)
		case form.NList:
			in.syncSource(c, n)
			in.syncAdd(c, n)
		case form.NItem:
			c.sum.Set("textContent", n.Summary)
		}
	})

	for _, n := range in.model.Notes[b.ID] {
		if c := in.ctl["note:"+n.ID]; c != nil && !c.main.IsUndefined() {
			busy := in.st.resolving[n.ID]
			c.main.Set("disabled", busy)
			c.main.Set("textContent", map[bool]string{false: "Resolve", true: "Resolving..."}[busy])
		}
	}
	if !in.noteBt.IsUndefined() {
		in.noteBt.Set("disabled", in.st.noteBusy)
		in.noteBt.Set("textContent", map[bool]string{false: "Add note", true: "Adding..."}[in.st.noteBusy])
	}
	for key, c := range in.ctl {
		if !c.problem.IsUndefined() {
			c.problem.Set("textContent", in.st.problems[key])
		}
	}
	in.syncRecs()
	in.syncUpload(b)
}

// noteShown records the server value a control shows. A control the person is
// in, or that holds typed or committed text, keeps what it showed.
func (in *inspector) noteShown(key string, active bool) {
	if w, ok := in.st.sent[key]; ok {
		adopt, expire := w.Check(in.startOf(key), in.model.Revision)
		if expire {
			delete(in.st.sent, key) // the snapshot has reached the accepted revision
		}
		if adopt && in.st.shown.Adopt(key, in.startOf(key), w.Value) {
			if r := in.recOf(in.sel, key); w.Unconfirmed && r.waitingForReply() {
				r.start = w.Value // a newer draft held before the refresh
			}
			return // the snapshot shows the person's own write, even though they are still in the control
		}
	}
	_, typing := in.st.dirty[key]
	in.st.shown.Sync(key, in.startOf(key), !active && !typing && in.recOf(in.sel, key) == nil)
}

func (in *inspector) syncScalar(c *ctlRef, n *form.Node) {
	if !n.Inline {
		in.noteShown(n.Key, isActive(c.main) && !in.st.force[n.Key])
	}
	if isActive(c.main) && !in.st.force[n.Key] {
		return
	}
	switch n.Field.Kind {
	case form.Boolean:
		c.main.Set("checked", n.Checked)
	default:
		if n.Field.Kind == form.Enum && !c.blank.IsUndefined() {
			label := "Not set"
			if n.Placeholder != "" {
				label = "Default (" + n.Placeholder + ")"
			}
			c.blank.Set("textContent", label)
		}
		if c.main.Get("value").String() != n.Value {
			c.main.Set("value", n.Value)
		}
		if n.Field.Kind != form.Enum {
			ph := n.Placeholder
			if ph == "" && strings.HasPrefix(n.Path, "/credentials/") {
				ph = "Name from Environment" // a credential holds a name (M4.6)
			}
			c.main.Call("setAttribute", "placeholder", ph)
		}
	}
}

func (in *inspector) syncSource(c *ctlRef, n *form.Node) {
	if !n.ShowSource || c.chip.IsUndefined() {
		return
	}
	label, class, aria := n.Source, "sc-chip sc-src-"+sanitize(n.Source), "Source: "+n.Source
	if n.Source == "" {
		label, class, aria = "unknown", "sc-chip sc-src-unknown", "Source unknown: the server does not report field sources"
	}
	if n.Inherited {
		class += " sc-inherit"
		aria += " (inherited from the list)"
	}
	c.chip.Set("textContent", label)
	c.chip.Set("className", class)
	c.chip.Call("setAttribute", "aria-label", aria)
	if !c.why.IsUndefined() {
		why := n.Source == "llm" && n.Rationale != ""
		c.why.Set("hidden", !why)
		c.why.Set("textContent", "Why: "+n.Rationale)
		c.chip.Call("setAttribute", "title", n.Rationale)
	}
	if !c.reset.IsUndefined() {
		c.reset.Set("hidden", !n.Pinned)
		c.reset.Set("disabled", in.st.resetting[n.Key])
	}
}

// syncAdd shows the state of the add form of a list: its error, and "Saving..."
// while its write is on its way.
func (in *inspector) syncAdd(c *ctlRef, n *form.Node) {
	af := in.st.adds[in.anchors[n.Key]]
	if n.Sub == nil || af == nil || c.save.IsUndefined() {
		return
	}
	c.addErr.Set("textContent", af.err)
	c.save.Set("disabled", af.saving)
	c.cancel.Set("disabled", af.saving)
	c.save.Set("textContent", map[bool]string{false: "Save", true: "Saving..."}[af.saving])
}

// ---- controls hook and soft keyboard ---------------------------------------

func round1(v float64) float64 { return math.Round(v*10) / 10 }

// collectControls lists the DOM controls on screen with their CSS px
// rectangles, for the touch-target check (rubric U2).
func (in *inspector) collectControls() []hook.Control {
	var out []hook.Control
	add := func(e js.Value) (y, h float64, ok bool) {
		id := e.Get("id").String()
		x, y, w, h := rect(e)
		if id == "" || w <= 0 || h <= 0 {
			return 0, 0, false
		}
		out = append(out, hook.Control{ID: id, X: round1(x), Y: round1(y), W: round1(w), H: round1(h)})
		return y, h, true
	}
	for _, id := range []string{"sc-feedback", "sc-clean-toggle"} {
		if e := document.Call("getElementById", id); !e.IsNull() {
			add(e)
		}
	}
	if !in.shown {
		return out
	}
	_, by, _, bh := rect(in.body)
	list := in.sheet.Call("querySelectorAll", "button, input, select, textarea, summary, label.sc-check")
	for i := 0; i < list.Length(); i++ {
		e := list.Index(i)
		inBody := in.body.Call("contains", e).Bool()
		_, y, _, h := rect(e)
		if inBody && (y+h <= by || y >= by+bh) {
			continue // scrolled out of view
		}
		add(e)
	}
	return out
}

// keyboardInset is the height the soft keyboard covers at the bottom of the
// layout viewport, 0 without one.
func keyboardInset() float64 {
	vv := global.Get("visualViewport")
	if vv.IsUndefined() || vv.IsNull() {
		return 0
	}
	kb := global.Get("innerHeight").Float() - vv.Get("height").Float() - vv.Get("offsetTop").Float()
	if kb < 80 { // browser toolbars changing size are not a keyboard
		return 0
	}
	return kb
}

// watchKeyboard keeps the phone sheet above the soft keyboard: browsers that
// keep the layout viewport put the keyboard over fixed elements.
func (in *inspector) watchKeyboard() {
	vv := global.Get("visualViewport")
	if vv.IsUndefined() || vv.IsNull() {
		return
	}
	apply := func(js.Value) {
		setRootVar("--sc-kb", strconv.Itoa(int(keyboardInset()))+"px")
		setRootVar("--sc-vvh", strconv.Itoa(int(vv.Get("height").Float()))+"px")
		in.publishControls()
	}
	in.hdr.listen(vv, "resize", apply)
	in.hdr.listen(vv, "scroll", apply)
}

func (in *inspector) clearNoteBox() {
	if ta, ok := in.fixed[keyNoteNew]; ok {
		ta.Set("value", "")
	}
}
