//go:build js

package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"syscall/js"

	"github.com/lawzava/schematic/feedback"
	"github.com/lawzava/schematic/ui/chromemodel"
	"github.com/lawzava/schematic/ui/hook"
	"github.com/lawzava/schematic/ui/submit"
)

// The chrome around the canvas is plain DOM driven from Go: it gets the
// platform's text input, focus and accessibility for free, which Gio's canvas
// does not give.
const css = `
html, body { margin: 0; height: 100%; overflow: hidden; overscroll-behavior: none; background: #faf7f0; }
canvas { touch-action: none; }
.sc-version { position: fixed; left: calc(8px + env(safe-area-inset-left)); bottom: calc(8px + env(safe-area-inset-bottom));
  z-index: 10; font: 12px/1.2 ui-monospace, monospace; color: #5b5648; background: rgba(250,247,240,.85);
  padding: 3px 6px; border-radius: 4px; pointer-events: none; }
.sc-fab { position: fixed; right: calc(12px + env(safe-area-inset-right)); bottom: calc(12px + env(safe-area-inset-bottom));
  z-index: 10; min-width: 48px; height: 48px; padding: 0 18px; box-sizing: border-box; border-radius: 24px;
  border: 2px solid #2b2b2b; background: #fff; color: #2b2b2b; font: 600 15px system-ui, sans-serif; cursor: pointer;
  touch-action: manipulation; box-shadow: 2px 3px 0 #2b2b2b; }
.sc-overlay { position: fixed; inset: 0; z-index: 20; display: none; align-items: center; justify-content: center;
  background: rgba(43,43,43,.4); padding: 12px; box-sizing: border-box; }
.sc-overlay.open { display: flex; }
.sc-dialog { width: min(100%, 440px); max-height: 100%; overflow: auto; box-sizing: border-box; background: #faf7f0;
  border: 2px solid #2b2b2b; border-radius: 12px; padding: 16px; font: 15px system-ui, sans-serif; color: #2b2b2b; }
.sc-dialog h2 { margin: 0 0 8px; font-size: 17px; }
.sc-dialog textarea { display: block; width: 100%; box-sizing: border-box; min-height: 7em; font: 16px system-ui, sans-serif;
  padding: 8px; border: 2px solid #2b2b2b; border-radius: 8px; background: #fff; resize: vertical; }
.sc-status { min-height: 1.4em; margin: 8px 0; font-size: 13px; color: #5b5648; }
.sc-status.err { color: #b91c1c; }
.sc-preview { display: none; max-width: 100%; max-height: 96px; border: 1px solid #2b2b2b; border-radius: 4px; margin-bottom: 8px; }
.sc-row { display: flex; gap: 8px; justify-content: flex-end; }
.sc-row button { min-height: 44px; min-width: 88px; padding: 0 16px; border-radius: 8px; border: 2px solid #2b2b2b;
  background: #fff; color: #2b2b2b; font: 600 15px system-ui, sans-serif; cursor: pointer; }
.sc-row button.primary { background: #2b2b2b; color: #faf7f0; }
.sc-row button:disabled { opacity: .5; cursor: default; }
`

// installChrome adds the style sheet, the build label and the feedback
// button.
func installChrome(fb *feedbackUI) (setVersion func(string)) {
	style := el("style", "", css)
	document.Get("head").Call("appendChild", style)

	label := el("div", "sc-version", "build ...")
	label.Set("id", "sc-version")
	document.Get("body").Call("appendChild", label)

	fb.mount()
	return func(v string) {
		label.Set("textContent", "build "+chromemodel.ShortVersion(v))
		label.Call("setAttribute", "title", "build "+v)
	}
}

// feedbackUI is the feedback button and dialog.
type feedbackUI struct {
	hook    *hook.Hook
	capture func() (dataURL string, err error)

	overlay, text, status, preview, send, cancel js.Value
	shot                                         string
	shotErr                                      string
	open                                         bool

	// track scopes async results to the dialog session that started them and
	// allows one send at a time, across close and reopen.
	track     submit.Tracker
	epoch     uint64
	capturing bool // the screenshot of this session is not ready yet
	notice    bool // the status line shows "previous report still sending"
}

// updateSend enables Send only when nothing blocks it.
func (f *feedbackUI) updateSend() {
	f.send.Set("disabled", f.capturing || f.track.Sending())
}

func (f *feedbackUI) mount() {
	body := document.Get("body")

	fab := el("button", "sc-fab", "Feedback")
	fab.Set("id", "sc-feedback")
	fab.Call("setAttribute", "type", "button")
	fab.Call("setAttribute", "aria-label", "Send feedback")
	body.Call("appendChild", fab)

	f.overlay = el("div", "sc-overlay", "")
	dlg := el("div", "sc-dialog", "")
	dlg.Call("setAttribute", "role", "dialog")
	dlg.Call("setAttribute", "aria-modal", "true")
	dlg.Call("setAttribute", "aria-label", "Send feedback")
	f.overlay.Call("appendChild", dlg)

	dlg.Call("appendChild", el("h2", "", "Send feedback"))
	f.text = el("textarea", "", "")
	f.text.Set("id", "sc-feedback-note")
	f.text.Call("setAttribute", "placeholder", "What did you see or expect?")
	f.text.Call("setAttribute", "aria-label", "Feedback note")
	dlg.Call("appendChild", f.text)
	f.status = el("div", "sc-status", "")
	f.status.Call("setAttribute", "role", "status")
	dlg.Call("appendChild", f.status)
	f.preview = el("img", "sc-preview", "")
	f.preview.Call("setAttribute", "alt", "Screenshot preview")
	dlg.Call("appendChild", f.preview)
	row := el("div", "sc-row", "")
	f.cancel = el("button", "", "Cancel")
	f.cancel.Set("id", "sc-feedback-cancel")
	f.cancel.Call("setAttribute", "type", "button")
	f.send = el("button", "primary", "Send")
	f.send.Set("id", "sc-feedback-send")
	f.send.Call("setAttribute", "type", "button")
	row.Call("appendChild", f.cancel)
	row.Call("appendChild", f.send)
	dlg.Call("appendChild", row)
	body.Call("appendChild", f.overlay)

	on(fab, "click", func(js.Value) { f.show() })
	on(f.cancel, "click", func(js.Value) { f.hide() })
	on(f.send, "click", func(js.Value) { go f.submit() })
	// Stop Gio's window-level contextmenu suppression from blocking the
	// paste menu in the text field.
	on(f.overlay, "contextmenu", func(e js.Value) { e.Call("stopPropagation") })
	on(global, "keydown", func(e js.Value) {
		if f.open && e.Get("key").String() == "Escape" {
			f.hide()
		}
	})
}

func (f *feedbackUI) setStatus(msg string, isErr bool) {
	f.status.Set("textContent", msg)
	cls := "sc-status"
	if isErr {
		cls += " err"
	}
	f.status.Set("className", cls)
}

// show opens the dialog and captures the canvas as it looks right now.
func (f *feedbackUI) show() {
	e := f.track.Show()
	f.epoch, f.open, f.capturing, f.notice = e, true, true, false
	f.shot, f.shotErr = "", ""
	f.overlay.Get("classList").Call("add", "open")
	f.text.Set("value", "")
	f.cancel.Set("textContent", "Cancel")
	f.preview.Get("style").Set("display", "none")
	if f.track.Sending() {
		f.notice = true
		f.setStatus("The previous report is still sending...", false)
	} else {
		f.setStatus("Capturing screenshot...", false)
	}
	f.updateSend()
	f.text.Call("focus")
	go func() {
		shot, err := f.capture()
		if !f.track.Current(e) {
			return // the dialog was reopened; this capture is stale
		}
		f.capturing, f.notice = false, false
		f.updateSend()
		if err != nil {
			f.shotErr = err.Error()
			f.setStatus("No screenshot ("+f.shotErr+"). The note is still sent.", false)
			return
		}
		f.shot = shot
		f.preview.Set("src", shot)
		f.preview.Get("style").Set("display", "block")
		f.setStatus("Screenshot attached.", false)
	}()
}

func (f *feedbackUI) hide() {
	f.open = false
	f.overlay.Get("classList").Call("remove", "open")
}

func deviceInfo(h *hook.Hook) feedback.Device {
	nav := global.Get("navigator")
	return feedback.Device{
		UserAgent:      nav.Get("userAgent").String(),
		Viewport:       feedback.Viewport{W: global.Get("innerWidth").Int(), H: global.Get("innerHeight").Int()},
		DPR:            global.Get("devicePixelRatio").Float(),
		MaxTouchPoints: nav.Get("maxTouchPoints").Int(),
		PointerTypes:   h.Snapshot().PointerTypes,
	}
}

func (f *feedbackUI) submit() {
	e := f.epoch
	if !f.open || f.capturing || f.track.Sending() {
		return
	}
	note := strings.TrimSpace(f.text.Get("value").String())
	if note == "" {
		f.setStatus("Write a short note first.", true)
		return
	}
	if !f.track.Begin(e) {
		return
	}
	f.updateSend()
	f.setStatus("Sending...", false)

	sub := feedback.Submission{
		Note:                  note,
		Screenshot:            f.shot,
		ScreenshotUnavailable: f.shot == "",
		State:                 json.RawMessage(f.hook.JSON()),
		Device:                deviceInfo(f.hook),
	}
	body, err := json.Marshal(sub)
	if err != nil {
		f.finish(e, "", "cannot encode report: "+err.Error())
		return
	}
	start := time.Now()
	status, text, err := fetchJSON("POST", "/api/feedback", string(body))
	switch {
	case err != nil:
		f.finish(e, "", err.Error())
	case status != 201:
		f.finish(e, "", fmt.Sprintf("server said %d: %s", status, strings.TrimSpace(text)))
	default:
		var out struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal([]byte(text), &out)
		consoleLog("FEEDBACK_SENT", out.ID, fmt.Sprintf("%dms", time.Since(start).Milliseconds()))
		f.finish(e, out.ID, "")
	}
}

// finish ends the send of session e. Only a result from the current dialog
// session may change the note or the status; a stale one just frees the send
// button.
func (f *feedbackUI) finish(e uint64, id, errMsg string) {
	apply := f.track.Done(e)
	if !apply {
		if f.open {
			f.updateSend()
			if f.notice {
				f.notice = false
				f.setStatus("", false)
			}
		}
		return
	}
	f.updateSend()
	if errMsg != "" {
		f.setStatus("Could not send: "+errMsg, true)
		return
	}
	f.text.Set("value", "")
	f.setStatus("Thanks. Saved as "+id, false)
	f.cancel.Set("textContent", "Close")
}
