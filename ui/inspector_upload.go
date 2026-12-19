//go:build js

package main

import (
	"fmt"
	"syscall/js"

	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/uploadmodel"
)

// The zip upload of a frontend's source (issue #64). The file goes to
// POST /api/projects/{p}/artifacts as the raw body; the server answers its
// SHA-256 ID, and the source is then set to {"type":"zip","upload":<id>}
// through the inspector's write queue, as this tab's user, with the same
// conflict check as a typed edit. The upload is offered for every source and
// replaces it; the source field's text area stays the way to type one.

// keySource is the control key of a frontend's source field.
const keySource = "config:" + uploadmodel.SourcePath

// whatUpload names the upload's edit in notices and marks it among the edits.
const whatUpload = "the uploaded zip"

// uploadState is one block's upload: on its way, or how the last one ended.
// Whether one is in flight is inspector.uploads, which eviction never drops.
type uploadState struct {
	gen     uint64            // the upload this state belongs to
	start   uploadmodel.Start // the source field when it began
	msg     string            // while on its way, or the reason it failed
	err     bool
	done    uploadmodel.Answer // the last stored upload
	notUsed bool               // newer input in the field won over it
}

// uploadCtl is the DOM of the upload control on screen.
type uploadCtl struct {
	btn, msg js.Value
}

// takesUpload reports whether a control is the source of a frontend block.
func (in *inspector) takesUpload(n *form.Node) bool {
	b, ok := in.view(in.sel)
	return ok && b.Kind == uploadmodel.Kind && n.Path == uploadmodel.SourcePath && !n.Inline && n.Form == ""
}

// uploadControl is the "Upload zip" button, its hidden file input and the line
// that says what the upload did. The button opens the file picker inside the
// click, which browsers require. It is offered for every source: an upload
// replaces the source with the zip.
func (in *inspector) uploadControl() js.Value {
	s := in.sc
	row := s.el("div", "sc-upload", "id", "sc-upload")
	file := s.el("input", "", "type", "file", "id", "sc-upload-file", "accept", uploadmodel.Accept, "tabindex", "-1", "aria-hidden", "true")
	btn := s.text("button", "sc-btn", "Upload zip", "type", "button", "id", "sc-upload-zip", "aria-describedby", "sc-upload-status")
	msg := s.el("div", "sc-help", "id", "sc-upload-status", "role", "status", "aria-live", "polite")
	appendAll(row, btn, file, msg)
	s.listenNow(btn, "click", func(js.Value) { file.Call("click") })
	s.listen(file, "change", func(js.Value) { in.startUpload(file) })
	in.up = uploadCtl{btn: btn, msg: msg}
	return row
}

// syncUpload shows the state of the block's upload.
func (in *inspector) syncUpload(b form.Block) {
	if in.up.btn.IsUndefined() {
		return
	}
	st, busy := in.st.upload, in.uploads.Busy(b.ID)
	in.up.btn.Set("disabled", busy)
	in.up.btn.Set("textContent", map[bool]string{false: "Upload zip", true: "Uploading..."}[busy])
	msg, class := st.msg, "sc-help"
	r := in.recOf(b.ID, keySource)
	switch {
	case msg != "":
	case st.done.ID == "":
		msg = uploadmodel.Status(b.Config)
	case st.notUsed:
		msg = uploadmodel.NotUsed(st.done)
	default:
		edit := uploadmodel.EditNone
		if r != nil && r.what == whatUpload {
			edit = uploadmodel.EditPending
			if r.state == recHeld {
				edit = uploadmodel.EditHeld
			}
		}
		msg = uploadmodel.Line(st.done, b.Config, edit)
	}
	if st.err {
		class += " err"
	}
	in.up.msg.Set("textContent", msg)
	in.up.msg.Set("className", class)
}

// startUpload sends the chosen file, and records the source field as it is
// now: what the upload replaces. The block is the one on screen now; the
// answer applies to it even if another is selected by then.
func (in *inspector) startUpload(input js.Value) {
	files := input.Get("files")
	if files.IsUndefined() || files.IsNull() || files.Length() == 0 {
		return
	}
	file := files.Index(0)
	input.Set("value", "") // choosing the same file again is a new upload
	node, st := in.sel, in.st
	b, ok := in.view(node)
	if !ok {
		return
	}
	gen, ok := in.uploads.Start(node)
	if !ok {
		return // one is on its way
	}
	typed, hasTyped := st.dirty[keySource]
	start := uploadmodel.Begin(b.Config, typed, hasTyped, st.edits[keySource])
	start.Source = st.shown.Start(keySource, start.Source) // what the field showed
	// As for a typed edit (author): an own write on its way is the value the
	// upload replaces; an older edit not sent yet is replaced with it.
	if r := in.recOf(node, keySource); r != nil {
		switch r.state {
		case recQueued, recHeld:
			start.Source = r.start
		default:
			if r.after != "" {
				start.Source = r.after
			}
		}
	}
	st.upload = uploadState{gen: gen, start: start,
		msg: uploadmodel.Uploading(file.Get("name").String(), int64(file.Get("size").Float()))}
	in.update()
	url, session := in.live.apiPath(uploadmodel.URLSuffix), in.live.session
	go func() {
		status, text, err := postFile(url, session, file)
		if err != nil {
			consoleError("upload:", err.Error())
			status = 0
		}
		in.loop.post(func() { in.finishUpload(node, gen, status, text) })
	}()
}

// finishUpload records the answer of upload gen and, on success, sets the
// block's source unless newer input in the field wins. A completion that is
// not the upload in flight (superseded) changes nothing.
func (in *inspector) finishUpload(node string, gen uint64, status int, text string) {
	if !in.uploads.Finish(node, gen) {
		return
	}
	defer func() {
		in.evict()
		if in.haveModel {
			in.update()
		}
	}()
	st := in.state(node)
	if st.upload.gen != gen {
		return // the state was lost; the uploads tracker keeps that from happening
	}
	a, err := uploadmodel.ParseAnswer(status, text)
	if err != nil {
		st.upload = uploadState{msg: err.Error(), err: true}
		return
	}
	start := st.upload.start
	typed, hasTyped := st.dirty[keySource]
	st.upload = uploadState{done: a}
	if uploadmodel.Settle(start, uploadmodel.Field{Typed: typed, HasTyped: hasTyped, LastEdit: st.edits[keySource]}) == uploadmodel.Keep {
		st.upload.notUsed = true
		return
	}
	in.useUpload(node, start, a.ID)
}

// useUpload queues the change that points the block's source at the artifact.
// It starts from the source the upload began from: if that changed meanwhile
// (another tab, an agent), the queue holds it and the field asks "Apply mine"
// or "Discard mine", as for a typed edit. It shares the source field's key, so
// the field says "Saving..." and shows a refusal. Text typed before the upload
// began, and an older edit not sent yet, yield to it.
func (in *inspector) useUpload(node string, start uploadmodel.Start, id string) {
	st := in.state(node)
	if r := in.recOf(node, keySource); r != nil && r.id == start.LastEdit && (r.state == recQueued || r.state == recHeld) {
		in.dropRec(r)
	}
	st.clearDirty(keySource)
	delete(st.start, keySource)
	st.force[keySource] = true // the field shows the server value again
	value := uploadmodel.Source(id)
	field := &form.Field{Key: "source", Kind: form.JSON}
	in.enqueueFor(node, &editRec{key: keySource, coalesce: true, label: "Saving...", what: whatUpload,
		start: start.Source,
		cur:   func(b form.Block) string { return form.StartOf(b.Config, uploadmodel.SourcePath) },
		now:   func(b form.Block) string { return form.NowText(field, b.Config, uploadmodel.SourcePath) },
		mk: func(b form.Block) ([]form.Op, string, error) {
			_, patch, err := form.PatchFor(b.Config, uploadmodel.SourcePath, value, false)
			if err != nil {
				return nil, "", err
			}
			merged, err := form.MergePatch(b.Config, patch)
			if err != nil {
				return nil, "", err
			}
			return []form.Op{form.Configure(b.ID, patch)}, form.StartOf(merged, uploadmodel.SourcePath), nil
		}})
}

// postFile sends a File as the raw request body, as this tab's user.
func postFile(url, session string, file js.Value) (int, string, error) {
	opts := map[string]any{
		"method": "POST", "cache": "no-store", "body": file,
		"headers": map[string]any{
			"Content-Type":                 "application/zip",
			uploadmodel.HeaderActorType:    "user",
			uploadmodel.HeaderActorSession: session,
		},
	}
	resp, err := await(global.Call("fetch", url, js.ValueOf(opts)))
	if err != nil {
		return 0, "", fmt.Errorf("network error: %w", err)
	}
	if resp.Get("status").Int() == 401 {
		go checkSession()
	}
	text, err := await(resp.Call("text"))
	if err != nil {
		return 0, "", fmt.Errorf("reading response: %w", err)
	}
	return resp.Get("status").Int(), text.String(), nil
}
