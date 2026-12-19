//go:build js

package main

import (
	"strconv"
	"strings"
	"syscall/js"
	"unicode/utf8"

	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/launchmodel"
)

const keyStarter = "starter:heading"

type starterDraft struct {
	page        launchmodel.Page
	text        string
	unconfirmed string // text sent before the reply was lost, not later typing
}

func (in *inspector) starterSection(parent string) js.Value {
	s, st := in.sc, in.st
	sec := in.section("Page text")
	label := s.el("label", "", "for", "sc-page-text")
	input := s.el("input", "", "id", "sc-page-text", "type", "text", "aria-describedby", "sc-page-status sc-page-error")
	status := s.el("div", "sc-help", "id", "sc-page-status", "role", "status")
	problem := s.el("div", "sc-problem", "id", "sc-page-error", "role", "alert")
	save := s.text("button", "sc-btn primary", "Save to Draft", "type", "button", "id", "sc-page-save")
	discard := s.text("button", "sc-btn", "Discard", "type", "button", "id", "sc-page-discard")
	help := s.el("div", "sc-help")
	appendAll(sec, appendAll(s.el("div", "sc-flabel"), label), input, status, problem,
		appendAll(s.el("div", "sc-add-row"), save, discard), help)

	var displayed launchmodel.Page
	in.syncStarter = func() {
		current := launchmodel.FindPage(in.model, parent)
		r := in.recOf(parent, keyStarter)
		d := st.starter
		// FindPage recognizes only exact starter bodies. Compare the saved
		// text after the same trim as WithPageText, on the same response.
		if d != nil && d.unconfirmed != "" && current.ID == d.page.ID && current.Parent == d.page.Parent &&
			current.Kind == d.page.Kind && current.Text == strings.TrimSpace(d.unconfirmed) {
			if d.text == d.unconfirmed {
				st.starter, d = nil, nil
			} else {
				d.page, d.unconfirmed = current, ""
			}
			delete(st.problems, keyStarter)
			st.notice = "The draft shows the page text you submitted."
		}
		displayed = current
		text := current.Text
		if d != nil {
			displayed, text = d.page, d.text
		} else if r != nil {
			text = r.text
		}
		sec.Set("hidden", displayed.ID == "")
		if displayed.ID == "" {
			return
		}
		if displayed.Kind == "poll" {
			label.Set("textContent", "Poll question")
			help.Set("textContent", "Open Apps → Preview to see your poll.")
		} else {
			label.Set("textContent", "Waitlist heading")
			help.Set("textContent", "Open Apps → Preview. Select Responses on the canvas to read private signups.")
		}
		if input.Get("value").String() != text {
			input.Set("value", text)
		}
		n := utf8.RuneCountInString(text)
		note := "Saved"
		msg := st.problems[keyStarter]
		switch {
		case r != nil:
			note = "Saving…"
		case d != nil:
			note = "Unsaved"
			switch {
			case current != displayed:
				msg = "The page changed. Copy your text, then discard this edit to see the latest version."
			case n > 120 || strings.TrimSpace(text) == "":
				msg = "Enter 1 to 120 characters."
			}
		}
		status.Set("textContent", note+" · "+strconv.Itoa(n)+" / 120 characters")
		problem.Set("textContent", msg)
		input.Set("disabled", r != nil)
		save.Set("disabled", r != nil || d == nil || current != displayed || n > 120 || strings.TrimSpace(text) == "")
		discard.Set("disabled", r != nil || d == nil)
	}
	s.listen(input, "input", func(js.Value) {
		delete(st.problems, keyStarter)
		text := input.Get("value").String()
		if st.starter == nil {
			st.starter = &starterDraft{page: displayed}
		}
		st.starter.text = text
		if !displayed.KeepDraft(text, st.starter.unconfirmed) {
			st.starter = nil
		}
		in.syncStarter()
	})
	s.listen(discard, "click", func(js.Value) {
		st.starter = nil
		delete(st.problems, keyStarter)
		in.syncStarter()
	})
	s.listen(save, "click", func(js.Value) {
		if save.Get("disabled").Bool() || st.starter == nil {
			return
		}
		d := *st.starter
		st.starter.unconfirmed = ""
		delete(st.problems, keyStarter)
		in.enqueue(&editRec{key: keyStarter, text: d.text, mk: func(form.Block) ([]form.Op, string, error) {
			ops, err := d.page.Edit(in.model, d.text)
			return ops, "", err
		}})
		in.update()
	})
	return sec
}
