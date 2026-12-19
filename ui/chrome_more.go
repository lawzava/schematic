//go:build js

package main

import "syscall/js"

// A disclosure of ordinary buttons keeps native Tab, Enter and Space.
// Move the same shortcuts into the disclosure when the header gets narrow.
func (c *appChrome) mountMore(actions js.Value, shortcuts []js.Value, tools ...js.Value) {
	s := c.s
	trigger := s.text("button", "sc-btn", "More", "type", "button", "id", "sc-more-toggle", "aria-expanded", "false", "aria-controls", "sc-more")
	panel := s.el("div", "sc-more", "id", "sc-more", "role", "group", "aria-label", "More tools")
	appendAll(panel, tools...)
	appendAll(actions, trigger, panel)
	set := func(open bool) {
		panel.Set("hidden", !open)
		trigger.Call("setAttribute", "aria-expanded", open)
		if open {
			panel.Get("firstElementChild").Call("focus")
		}
		if trigger.Get("isConnected").Bool() {
			s.loop.post(c.publishControls)
		}
	}
	wide := global.Call("matchMedia", "(min-width: 1150px)")
	arrange := func() {
		set(false)
		for _, b := range shortcuts {
			if wide.Get("matches").Bool() {
				actions.Call("insertBefore", b, trigger)
			} else {
				panel.Call("insertBefore", b, tools[0])
			}
		}
	}
	arrange()
	s.listen(wide, "change", func(js.Value) { arrange() })
	s.listenNow(trigger, "click", func(js.Value) { set(panel.Get("hidden").Bool()) })
	s.listenNow(panel, "click", func(e js.Value) {
		if e.Get("target").Call("closest", "button").Truthy() {
			if panel.Call("contains", document.Get("activeElement")).Bool() {
				trigger.Call("focus")
			}
			set(false)
		}
	})
	outside := func(e js.Value) {
		target := e.Get("target")
		if !panel.Get("hidden").Bool() && !trigger.Equal(target) && !panel.Call("contains", target).Bool() {
			set(false)
		}
	}
	s.listenNow(document, "pointerdown", outside)
	s.listenNow(document, "focusin", outside)
	s.listenNow(actions, "keydown", func(e js.Value) {
		key := e.Get("key").String()
		if panel.Get("hidden").Bool() {
			if key == "ArrowDown" && trigger.Equal(e.Get("target")) {
				e.Call("preventDefault")
				set(true)
			}
			return
		}
		item := e.Get("target")
		switch key {
		case "Escape":
			set(false)
			item = trigger
		case "ArrowDown":
			item = item.Get("nextElementSibling")
			if !item.Truthy() || item.Equal(panel) {
				item = panel.Get("firstElementChild")
			}
		case "ArrowUp":
			item = item.Get("previousElementSibling")
			if !item.Truthy() || trigger.Equal(e.Get("target")) {
				item = panel.Get("lastElementChild")
			}
		default:
			return
		}
		e.Call("preventDefault")
		e.Call("stopPropagation")
		item.Call("focus")
	})
}
