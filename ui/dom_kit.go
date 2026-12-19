//go:build js

package main

import (
	"sync/atomic"
	"syscall/js"
	"time"
)

// This file is the thin DOM bridge: element creation, attributes, events and
// cleanup over syscall/js, with no framework. dom.go keeps the page chrome
// (build label, feedback dialog); the inspector builds on this.

// uiLoop runs UI work one function at a time on one goroutine, so DOM code
// and the state beside it need no locks. Event callbacks, network results and
// the frame loop post to it instead of touching the DOM themselves.
type uiLoop struct {
	ch      chan func()
	onPanic func(msg string)
}

func newUILoop(onPanic func(string)) *uiLoop {
	l := &uiLoop{ch: make(chan func(), 256), onPanic: onPanic}
	go l.run()
	return l
}

// post queues f. It never blocks the caller.
func (l *uiLoop) post(f func()) {
	select {
	case l.ch <- f:
	default:
		go func() { l.ch <- f }()
	}
}

func (l *uiLoop) run() {
	for f := range l.ch {
		l.safely(f)
	}
}

func (l *uiLoop) safely(f func()) {
	defer func() {
		if r := recover(); r != nil && l.onPanic != nil {
			l.onPanic("ui: " + describeAny(r))
		}
	}()
	f()
}

func describeAny(v any) string {
	if e, ok := v.(error); ok {
		return e.Error()
	}
	if s, ok := v.(string); ok {
		return s
	}
	return "panic"
}

// scope owns the callbacks of one piece of DOM. Closing it stops the
// callbacks at once and releases them a moment later, after the browser has
// delivered any event it had already queued for the removed elements (calling
// a released function would throw).
type scope struct {
	loop      *uiLoop
	funcs     []js.Func
	observers []js.Value
	dead      atomic.Bool
}

func newScope(l *uiLoop) *scope { return &scope{loop: l} }

// listen runs fn on the UI loop for each event of the given type.
func (s *scope) listen(target js.Value, event string, fn func(e js.Value)) {
	f := js.FuncOf(func(_ js.Value, a []js.Value) any {
		if s.dead.Load() {
			return nil
		}
		e := a[0]
		s.loop.post(func() {
			if !s.dead.Load() {
				fn(e)
			}
		})
		return nil
	})
	s.funcs = append(s.funcs, f)
	target.Call("addEventListener", event, f)
}

// listenNow runs fn inside the event callback, for what must happen before the
// browser acts on the event (preventDefault). fn must not block.
func (s *scope) listenNow(target js.Value, event string, fn func(e js.Value)) {
	f := js.FuncOf(func(_ js.Value, a []js.Value) any {
		if !s.dead.Load() {
			fn(a[0])
		}
		return nil
	})
	s.funcs = append(s.funcs, f)
	target.Call("addEventListener", event, f)
}

// observeSize runs fn on the UI loop once observation starts and whenever one
// of targets changes size. Browsers without ResizeObserver get no calls.
func (s *scope) observeSize(fn func(), targets ...js.Value) {
	ctor := global.Get("ResizeObserver")
	if ctor.IsUndefined() {
		return
	}
	// fn resizes and moves what is observed. Run inside the observer's
	// callback (a posted function runs before control returns to the
	// browser), that is a resize loop, and the browser reports "ResizeObserver
	// loop completed with undelivered notifications". The next animation frame
	// runs it after the observer's delivery; one frame takes a burst.
	var queued atomic.Bool
	frame := js.FuncOf(func(js.Value, []js.Value) any {
		queued.Store(false)
		if !s.dead.Load() {
			s.loop.post(func() {
				if !s.dead.Load() {
					fn()
				}
			})
		}
		return nil
	})
	f := js.FuncOf(func(js.Value, []js.Value) any {
		if !s.dead.Load() && !queued.Swap(true) {
			global.Call("requestAnimationFrame", frame)
		}
		return nil
	})
	s.funcs = append(s.funcs, f, frame)
	o := ctor.New(f)
	s.observers = append(s.observers, o)
	for _, t := range targets {
		if !t.IsNull() && !t.IsUndefined() {
			o.Call("observe", t)
		}
	}
}

func (s *scope) close() {
	if s.dead.Swap(true) {
		return
	}
	for _, o := range s.observers {
		o.Call("disconnect")
	}
	s.observers = nil
	funcs := s.funcs
	s.funcs = nil
	go func() {
		time.Sleep(time.Second)
		for _, f := range funcs {
			f.Release()
		}
	}()
}

// el creates an element. attrs are name, value pairs.
func (s *scope) el(tag, class string, attrs ...string) js.Value {
	e := document.Call("createElement", tag)
	if class != "" {
		e.Set("className", class)
	}
	for i := 0; i+1 < len(attrs); i += 2 {
		e.Call("setAttribute", attrs[i], attrs[i+1])
	}
	return e
}

// text creates an element with text content.
func (s *scope) text(tag, class, text string, attrs ...string) js.Value {
	e := s.el(tag, class, attrs...)
	e.Set("textContent", text)
	return e
}

func appendAll(parent js.Value, kids ...js.Value) js.Value {
	for _, k := range kids {
		parent.Call("appendChild", k)
	}
	return parent
}

// isActive reports whether e has the keyboard focus.
func isActive(e js.Value) bool {
	a := document.Get("activeElement")
	return !a.IsNull() && !a.IsUndefined() && a.Equal(e)
}

// rect is the CSS px rectangle of e relative to the viewport.
func rect(e js.Value) (x, y, w, h float64) {
	r := e.Call("getBoundingClientRect")
	return r.Get("left").Float(), r.Get("top").Float(), r.Get("width").Float(), r.Get("height").Float()
}

// setRootVar sets a CSS custom property on the document element.
func setRootVar(name, value string) {
	document.Get("documentElement").Get("style").Call("setProperty", name, value)
}
