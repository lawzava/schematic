//go:build js

package main

import "syscall/js"

const toggleCSS = `
.sc-toggle { position: fixed; right: calc(12px + env(safe-area-inset-right)); top: calc(12px + env(safe-area-inset-top));
  z-index: 10; min-width: 44px; min-height: 44px; padding: 0 14px; box-sizing: border-box; border-radius: 22px;
  border: 2px solid #2b2b2b; background: #fff; color: #2b2b2b; font: 600 14px system-ui, sans-serif; cursor: pointer;
  touch-action: manipulation; }
.sc-toggle[aria-pressed="true"] { background: #2b2b2b; color: #faf7f0; }
`

// installToggle adds the clean/hand-drawn button, a 44 CSS px target. onClick
// runs on each press and returns whether the clean look is now on.
func installToggle(onClick func() bool) {
	style := el("style", "", toggleCSS)
	document.Get("head").Call("appendChild", style)

	b := el("button", "sc-toggle", "Clean")
	b.Set("id", "sc-clean-toggle")
	b.Call("setAttribute", "type", "button")
	b.Call("setAttribute", "aria-pressed", "false")
	b.Call("setAttribute", "aria-label", "Clean look")
	b.Call("setAttribute", "title", "Switch between the hand-drawn and the clean look")
	document.Get("body").Call("appendChild", b)
	on(b, "click", func(js.Value) {
		if onClick() {
			b.Call("setAttribute", "aria-pressed", "true")
		} else {
			b.Call("setAttribute", "aria-pressed", "false")
		}
	})
}
