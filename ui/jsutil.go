//go:build js

package main

import (
	"errors"
	"fmt"
	"strconv"
	"syscall/js"

	"github.com/lawzava/schematic/ui/jsdesc"
)

var (
	global   = js.Global()
	document = global.Get("document")
)

// nowMs is performance.now(): ms since navigation start.
func nowMs() float64 { return global.Get("performance").Call("now").Float() }

func consoleLog(args ...any)   { global.Get("console").Call("log", args...) }
func consoleError(args ...any) { global.Get("console").Call("error", args...) }

// describe renders any JS value (null, undefined, string, Error, object...)
// as text. Every read is guarded: a hostile or odd object (a getter that
// throws, a null-prototype object) must not panic the handler.
func describe(v js.Value) string {
	d := jsdesc.Value{}
	switch v.Type() {
	case js.TypeUndefined:
		d.Kind = jsdesc.Undefined
	case js.TypeNull:
		d.Kind = jsdesc.Null
	case js.TypeBoolean:
		d.Kind, d.Text = jsdesc.Boolean, strconv.FormatBool(v.Bool())
	case js.TypeNumber:
		d.Kind, d.Text = jsdesc.Number, strconv.FormatFloat(v.Float(), 'g', -1, 64)
	case js.TypeString:
		d.Kind, d.Text = jsdesc.String, v.String()
	case js.TypeSymbol:
		d.Kind = jsdesc.Symbol
	case js.TypeFunction:
		d.Kind = jsdesc.Function
	default:
		d.Kind = jsdesc.Object
		d.Name = guardedString(v, "name")
		d.Message = guardedString(v, "message")
		if d.Message == "" {
			d.JSON = guardedJSON(v)
		}
	}
	return jsdesc.Describe(d)
}

// guardedString reads a string property, or "" if it is missing, not a
// string, or reading it throws.
func guardedString(v js.Value, key string) (s string) {
	defer func() {
		if recover() != nil {
			s = ""
		}
	}()
	p := v.Get(key)
	if p.Type() != js.TypeString {
		return ""
	}
	return p.String()
}

// guardedJSON is JSON.stringify(v), or "" if it throws (cycles, BigInt...).
func guardedJSON(v js.Value) (s string) {
	defer func() {
		if recover() != nil {
			s = ""
		}
	}()
	r := global.Get("JSON").Call("stringify", v)
	if r.Type() != js.TypeString {
		return ""
	}
	return r.String()
}

// await blocks until the promise settles. Call it from a goroutine, never
// from inside a js.FuncOf callback.
func await(p js.Value) (js.Value, error) {
	type result struct {
		v   js.Value
		err error
	}
	ch := make(chan result, 1)
	ok := js.FuncOf(func(_ js.Value, a []js.Value) any {
		ch <- result{v: a[0]}
		return nil
	})
	bad := js.FuncOf(func(_ js.Value, a []js.Value) any {
		msg := "rejected"
		if len(a) > 0 {
			msg = describe(a[0])
		}
		ch <- result{err: errors.New(msg)}
		return nil
	})
	defer ok.Release()
	defer bad.Release()
	p.Call("then", ok, bad)
	r := <-ch
	return r.v, r.err
}

// fetchJSON sends body (may be empty) and returns the status and response
// text.
func fetchJSON(method, url, body string) (int, string, error) {
	status, text, err := requestJSON(method, url, body)
	if status == 401 {
		go checkSession()
	}
	return status, text, err
}

// Access requests handle their own 401s: a failed ceremony doesn't
// necessarily mean the current editor session has expired.
func requestJSON(method, url, body string) (int, string, error) {
	opts := map[string]any{"method": method, "cache": "no-store"}
	if body != "" {
		opts["body"] = body
		opts["headers"] = map[string]any{"Content-Type": "application/json"}
	}
	resp, err := await(global.Call("fetch", url, js.ValueOf(opts)))
	if err != nil {
		return 0, "", fmt.Errorf("network error: %w", err)
	}
	text, err := await(resp.Call("text"))
	if err != nil {
		return 0, "", fmt.Errorf("reading response: %w", err)
	}
	return resp.Get("status").Int(), text.String(), nil
}

// el creates an element with the given class and text.
func el(tag, class, text string) js.Value {
	e := document.Call("createElement", tag)
	if class != "" {
		e.Set("className", class)
	}
	if text != "" {
		e.Set("textContent", text)
	}
	return e
}

// on adds an event listener that lives as long as the page.
func on(target js.Value, event string, fn func(e js.Value)) {
	target.Call("addEventListener", event, js.FuncOf(func(_ js.Value, a []js.Value) any {
		fn(a[0])
		return nil
	}))
}
