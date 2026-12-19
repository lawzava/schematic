//go:build js

package main

import (
	"sync"
	"sync/atomic"
	"syscall/js"

	"github.com/lawzava/schematic/ui/hook"
	"github.com/lawzava/schematic/ui/inkmodel"
	"github.com/lawzava/schematic/ui/scene"
)

// pointerBridge records samples per browser pointer ID and queues them for
// the Go frame loop. Browser IDs are never confused with Gio's Touch IDs.
type pointerBridge struct {
	mu       sync.Mutex
	queue    inkmodel.Queue
	pointers map[int]js.Value // canvas capturing each active pointer
}

var publishedInkCount atomic.Int64

func (b *pointerBridge) take() []penSample {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.queue.Take()
}

// installBridge listens in capture phase because Gio creates its canvas
// after main starts. Pointer Events drive pen AND finger/mouse gestures;
// the Gio input loop consumes wheel events only, avoiding duplicate input.
func installBridge(a *canvasApp) *pointerBridge {
	b := &pointerBridge{pointers: map[int]js.Value{}}
	watchActivity(a)
	ptr := js.FuncOf(func(_ js.Value, args []js.Value) any {
		e := args[0]
		id := e.Get("pointerId").Int()
		kind := e.Get("type").String()
		b.mu.Lock()
		cnv, active := b.pointers[id]
		if !active {
			target := e.Get("target")
			if target.IsNull() || target.Get("tagName").String() != "CANVAS" {
				b.mu.Unlock()
				return nil
			}
			cnv = target
		}
		pointerType := e.Get("pointerType").String()
		pressure := e.Get("pressure").Float()
		admitted := false
		// Hover updates the test hook, but never enters the contact input queue.
		if active || kind == "pointerdown" {
			rect := cnv.Call("getBoundingClientRect")
			admitted = b.queue.Push(penSample{
				Kind: kind, ID: id, PointerType: pointerType, Buttons: e.Get("buttons").Int(),
				X: e.Get("clientX").Float() - rect.Get("left").Float(), Y: e.Get("clientY").Float() - rect.Get("top").Float(),
				Width: rect.Get("width").Float(), Height: rect.Get("height").Float(),
				Point: inkmodel.Point{Pressure: pressure, TiltX: e.Get("tiltX").Float(), TiltY: e.Get("tiltY").Float()},
			})
		}
		if kind == "pointerdown" && admitted {
			b.pointers[id] = cnv
		}
		switch kind {
		case "pointerup", "pointercancel", "lostpointercapture":
			delete(b.pointers, id)
		}
		b.mu.Unlock()
		a.hook.NotePointer(pointerType, pressure)
		// Synthetic PointerEvents have no active browser pointer to capture.
		if kind == "pointerdown" && admitted && e.Get("isTrusted").Bool() && cnv.Get("setPointerCapture").Type() == js.TypeFunction {
			cnv.Call("setPointerCapture", id)
		}
		a.invalidate()
		return nil
	})
	opts := map[string]any{"capture": true, "passive": true}
	for _, ev := range []string{"pointerdown", "pointermove", "pointerup", "pointercancel", "lostpointercapture"} {
		global.Call("addEventListener", ev, ptr, js.ValueOf(opts))
	}
	on(global, "blur", func(js.Value) {
		b.mu.Lock()
		b.queue.Push(penSample{Kind: "blur"})
		clear(b.pointers)
		b.mu.Unlock()
		a.invalidate()
	})
	on(global, "error", func(e js.Value) {
		msg := e.Get("message").String()
		if msg == "" || msg == "<undefined>" {
			msg = "script error"
		}
		a.hook.AddError(msg)
	})
	on(global, "unhandledrejection", func(e js.Value) {
		a.hook.AddError("unhandled rejection: " + describe(e.Get("reason")))
	})
	return b
}

// publish extends the existing test snapshot without coupling the shared hook
// package to canvas ink. inkCount counts persisted rows in the shown snapshot.
func publish(h *hook.Hook) {
	snapshot := global.Get("JSON").Call("parse", string(h.JSON()))
	snapshot.Set("inkCount", publishedInkCount.Load())
	global.Set("__schematic", snapshot)
}

// watchActivity follows the person's input across the whole page for the
// camera follow (review of #101): any trusted press, key or edit counts as
// activity, and the focus and prompt edits feed the Typing state that holds
// reveals back. The handlers run inside the event callback, not on a loop,
// so a reveal is cancelled before the next frame renders.
func watchActivity(a *canvasApp) {
	opts := js.ValueOf(map[string]any{"capture": true, "passive": true})
	act := js.FuncOf(func(_ js.Value, args []js.Value) any {
		e := args[0]
		if !e.Get("isTrusted").Bool() {
			return nil
		}
		a.noteActivity()
		if e.Get("type").String() == "input" && isPromptInput(e.Get("target")) {
			a.noteTyping(func(t *scene.Typing) { t.PromptInput() })
		}
		return nil
	})
	for _, ev := range []string{"pointerdown", "keydown", "input"} {
		document.Call("addEventListener", ev, act, opts)
	}
	focus := js.FuncOf(func(_ js.Value, args []js.Value) any {
		e := args[0]
		el := e.Get("target")
		if e.Get("type").String() == "focusout" {
			el = e.Get("relatedTarget")
		}
		field, prompt := editableField(el), isPromptInput(el)
		a.noteTyping(func(t *scene.Typing) { t.Focus(field, prompt) })
		return nil
	})
	document.Call("addEventListener", "focusin", focus, opts)
	document.Call("addEventListener", "focusout", focus, opts)
}

// isPromptInput reports whether el is the prompt bar's text input.
func isPromptInput(el js.Value) bool {
	return !el.IsNull() && !el.IsUndefined() && el.Get("id").String() == "sc-prompt-input"
}

// editableField reports whether el takes typed input and is not the prompt
// input, which Typing tracks on its own.
func editableField(el js.Value) bool {
	if el.IsNull() || el.IsUndefined() || isPromptInput(el) {
		return false
	}
	switch el.Get("tagName").String() {
	case "INPUT", "TEXTAREA", "SELECT":
		return true
	}
	return el.Get("isContentEditable").Truthy()
}
