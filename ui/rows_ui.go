//go:build js

package main

import (
	"encoding/json"
	"sort"
	"strconv"
	"syscall/js"

	"github.com/lawzava/schematic/ui/form"
)

func (in *inspector) rowsSection(b form.Block) js.Value {
	s := in.sc
	sec := in.section("View rows · read only")
	tables := rowTables(b.Config)
	if len(tables) == 0 {
		return appendAll(sec, s.text("div", "sc-help", "Add a table to see its rows here."))
	}
	env := s.el("select", "", "id", "sc-rows-env", "aria-label", "Environment")
	appendAll(env, s.text("option", "", "Draft · test data", "value", "draft"),
		s.text("option", "", "Live", "value", "prod"))
	table := s.el("select", "", "id", "sc-rows-table", "aria-label", "Table")
	for _, t := range tables {
		table.Call("appendChild", s.text("option", "", t.Name, "value", t.ID))
	}
	view := s.text("button", "sc-btn primary", "View rows", "id", "sc-rows-view", "type", "button")
	prev := s.text("button", "sc-btn", "Previous", "id", "sc-rows-prev", "type", "button")
	next := s.text("button", "sc-btn", "Next", "id", "sc-rows-next", "type", "button")
	prev.Set("hidden", true)
	next.Set("hidden", true)
	status := s.el("div", "sc-help", "id", "sc-rows-status", "role", "status")
	list := s.el("div", "", "id", "sc-rows-list")
	appendAll(sec, appendAll(s.el("div", "sc-row-select"), env, table),
		appendAll(s.el("div", "sc-add-row"), view, prev, next), status, list)

	var request uint64
	cursors := []json.RawMessage{nil}
	var more json.RawMessage
	load := func() {
		request++
		generation := request
		page := len(cursors)
		path := rowsURL(env.Get("value").String(), b.ID, table.Get("value").String(), cursors[page-1])
		list.Call("replaceChildren")
		list.Set("scrollTop", 0)
		more = nil
		next.Set("hidden", true)
		prev.Set("hidden", page == 1)
		prev.Set("disabled", true)
		view.Set("disabled", true)
		status.Set("textContent", "Loading rows…")
		go func() {
			code, body, err := fetchJSON("GET", path, "")
			var data rowPage
			if err == nil && code == 200 {
				data, err = decodeRows(body)
			}
			in.loop.post(func() {
				if s.dead.Load() || request != generation {
					return // another block, table, environment or page is on screen
				}
				view.Set("disabled", false)
				prev.Set("disabled", false)
				if err != nil || code != 200 {
					msg := "Could not load rows. Check your connection and retry."
					if code == 404 {
						msg = "This table isn’t available here yet. Check the environment or retry after the app updates."
					}
					status.Set("textContent", msg)
					view.Set("textContent", "Retry")
					return
				}
				view.Set("textContent", "Refresh")
				more = data.Next
				next.Set("hidden", more == nil)
				if len(data.Rows) == 0 {
					status.Set("textContent", "No rows here yet. Submit a response, then refresh.")
					return
				}
				status.Set("textContent", "Page "+strconv.Itoa(page)+" · Rows: "+strconv.Itoa(len(data.Rows)))
				frag := document.Call("createDocumentFragment")
				for _, row := range data.Rows {
					names := make([]string, 0, len(row))
					for name := range row {
						names = append(names, name)
					}
					sort.Strings(names)
					record := s.el("dl", "")
					for _, name := range names {
						appendAll(record, s.text("dt", "", name), s.text("dd", "", cellText(row[name]), "dir", "auto"))
					}
					frag.Call("appendChild", record)
				}
				list.Call("replaceChildren", frag)
			})
		}()
	}
	reset := func(js.Value) {
		cursors = []json.RawMessage{nil}
		load()
	}
	s.listen(table, "change", reset)
	s.listen(env, "change", reset)
	s.listen(view, "click", func(js.Value) { load() })
	s.listen(prev, "click", func(js.Value) {
		if len(cursors) > 1 {
			cursors = cursors[:len(cursors)-1]
			load()
		}
	})
	s.listen(next, "click", func(js.Value) {
		if more != nil {
			cursors = append(cursors, more)
			load()
		}
	})
	return sec
}
