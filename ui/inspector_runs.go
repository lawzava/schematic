//go:build js

package main

import (
	"strconv"
	"sync"
	"syscall/js"
	"time"

	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/runsmodel"
)

// runsCSS styles the inspector's Runs section and its run list.
const runsCSS = `
.sc-runs-head { display: flex; align-items: center; gap: 8px; margin: 18px 0 6px; }
.sc-runs-head h3 { flex: 1; margin: 0 !important; }
.sc-runs-env { display: flex; margin: 0 0 6px; }
.sc-runs-env[hidden] { display: none; }
.sc-runs-env .sc-btn { flex: 1 1 0; min-height: 44px; }
.sc-runs-env .sc-btn:first-child { border-radius: 8px 0 0 8px; }
.sc-runs-env .sc-btn:last-child { border-radius: 0 8px 8px 0; border-left-width: 0; }
.sc-runs-list { list-style: none; margin: 0; padding: 0; }
.sc-run { margin: 8px 0; padding: 8px 10px; border: 2px solid #2b2b2b; border-radius: 8px; background: #fff; }
.sc-run[data-state=failed] { border-color: #b91c1c; background: #fef2f2; }
.sc-run[data-state=skipped] { border-color: #cfc8b4; background: #f3efe2; color: #5b5648; }
.sc-run-head { display: flex; align-items: baseline; flex-wrap: wrap; gap: 4px 10px; font-size: 13px; color: #5b5648; }
.sc-run-status { font-weight: 700; font-size: 14px; color: #14532d; }
.sc-run[data-state=failed] .sc-run-status { color: #b91c1c; }
.sc-run[data-state=skipped] .sc-run-status { color: #5b5648; }
.sc-run-step { margin-top: 6px; font-size: 13px; font-weight: 600; color: #7f1d1d; overflow-wrap: anywhere; }
.sc-run-error { margin: 4px 0 0; padding: 6px 8px; border-radius: 6px; background: #fff; border: 1px solid #fca5a5; color: #2b2b2b;
  font: 13px/1.4 ui-monospace, monospace; white-space: pre-wrap; overflow-wrap: anywhere; user-select: text; -webkit-user-select: text; cursor: text; }
`

// runsLimit is how many recent runs the inspector lists.
const runsLimit = 20

// runsTick is how often the relative start times are redrawn while the list
// is on screen. It fetches nothing: new runs arrive through the "runs" event.
const runsTick = 30 * time.Second

// runsPanel shows logic runs (issue #114): the Runs section of a logic
// block's inspector, with a Draft / Prod switch once prod exists, and,
// through marker, the canvas mark of a block whose last run failed in either
// environment. New runs are announced by the "runs" event of the stream; a
// reopened stream refetches, since events may have been missed.
type runsPanel struct {
	a  *canvasApp
	in *inspector

	mu     sync.Mutex // guards the latest outcomes, which the frame loop reads
	latest map[string]*latestFeed

	// The rest belongs to the UI loop.
	sec, list, empty, status, refresh, envs js.Value
	envBtns                                 map[string]js.Value
	sw                                      runsmodel.Switch
	block                                   string
	runs                                    []runsmodel.Run
	loaded                                  bool
	fetching, again                         bool
	ticking                                 bool
}

// latestFeed holds the latest outcomes of one environment and the state of
// its fetch: one request at a time, one asked for meanwhile follows it.
type latestFeed struct {
	l           runsmodel.Latest
	busy, again bool
}

func newRunsPanel(a *canvasApp, in *inspector) *runsPanel {
	p := &runsPanel{a: a, in: in, envBtns: map[string]js.Value{},
		latest: map[string]*latestFeed{runsmodel.EnvDraft: {}, runsmodel.EnvProd: {}}}
	document.Get("head").Call("appendChild", el("style", "", runsCSS))
	s := in.hdr // the section is kept for the page's life and moved between rebuilds
	p.sec = s.el("section", "sc-sec", "aria-label", "Runs", "id", "sc-runs")
	head := s.el("div", "sc-runs-head")
	p.refresh = s.text("button", "sc-btn", "Refresh", "id", "sc-runs-refresh", "type", "button", "aria-label", "Refresh runs")
	appendAll(head, s.text("h3", "", "Runs"), p.refresh)
	// The switch is shown once prod exists (setProd).
	p.envs = s.el("div", "sc-runs-env", "role", "group", "aria-label", "Environment of the runs", "id", "sc-runs-env")
	p.envs.Set("hidden", true)
	for _, env := range []string{runsmodel.EnvDraft, runsmodel.EnvProd} {
		word := "Draft"
		if env == runsmodel.EnvProd {
			word = "Prod"
		}
		b := s.text("button", "sc-btn", word, "id", "sc-runs-env-"+env, "type", "button", "aria-pressed", strconv.FormatBool(env == runsmodel.EnvDraft))
		s.listen(b, "click", func(js.Value) {
			if p.sw.Select(env) {
				p.envChanged()
			}
		})
		p.envBtns[env] = b
		p.envs.Call("appendChild", b)
	}
	p.status = s.el("div", "sc-help", "role", "status", "id", "sc-runs-status")
	p.list = s.el("ol", "sc-runs-list", "id", "sc-runs-list", "aria-label", "Recent runs, last finished first")
	p.empty = s.text("div", "sc-empty", runsmodel.EmptyText(runsmodel.EnvDraft), "id", "sc-runs-empty")
	appendAll(p.sec, head, p.envs, p.status, p.list, p.empty)
	s.listen(p.refresh, "click", func(js.Value) { p.fetch() })
	s.listen(document, "visibilitychange", func(js.Value) {
		if p.visible() {
			p.fetch()
			p.tick()
		}
	})
	return p
}

// attach puts the section at the end of the inspector content of a logic
// block. Called by the inspector's rebuild, on the UI loop.
func (p *runsPanel) attach(frag js.Value, b form.Block) {
	if p == nil || b.Kind != "logic" {
		return
	}
	if b.ID != p.block {
		p.block, p.runs, p.loaded = b.ID, nil, false
		p.render()
	}
	frag.Call("appendChild", p.sec)
	p.fetch()
	p.tick()
}

// visible reports whether the section is on screen: in the open inspector of
// its block, in a tab that is not hidden.
func (p *runsPanel) visible() bool {
	return p.block != "" && p.in.shown && p.in.sel == p.block && p.sec.Get("isConnected").Truthy() &&
		document.Get("visibilityState").String() == "visible"
}

// setProd says whether prod exists, from the promote status. On the UI loop.
func (p *runsPanel) setProd(exists bool) {
	if p == nil {
		return
	}
	changed := p.sw.SetProd(exists)
	p.envs.Set("hidden", !p.sw.Shown())
	if changed {
		p.envChanged()
		return
	}
	p.in.publishControls()
}

// envChanged shows the list of the environment the switch selects.
func (p *runsPanel) envChanged() {
	env := p.sw.Env()
	for e, b := range p.envBtns {
		b.Call("setAttribute", "aria-pressed", strconv.FormatBool(e == env))
	}
	p.empty.Set("textContent", runsmodel.EmptyText(env))
	p.runs, p.loaded = nil, false
	p.status.Set("textContent", "")
	p.render()
	if p.visible() {
		p.fetch()
	}
}

// fetch loads the runs of the block shown in the environment selected. One
// request at a time; a request asked for meanwhile follows it.
func (p *runsPanel) fetch() {
	if p.block == "" {
		return
	}
	if p.fetching {
		p.again = true
		return
	}
	p.fetching = true
	p.refresh.Set("disabled", true)
	block, env := p.block, p.sw.Env()
	path := p.a.live.apiPath(runsmodel.ListPath(env, block, runsLimit))
	go func() {
		status, text, err := fetchJSON("GET", path, "")
		p.in.loop.post(func() {
			p.fetching = false
			p.refresh.Set("disabled", false)
			if block == p.block && env == p.sw.Env() {
				var runs []runsmodel.Run
				var perr error
				if err == nil && status == 200 {
					runs, perr = runsmodel.ParseList([]byte(text))
				}
				switch {
				case err != nil || status >= 500:
					p.status.Set("textContent", "Cannot load the runs. Refresh to try again.")
				case status != 200:
					p.status.Set("textContent", "This server keeps no runs.")
				case perr != nil:
					consoleError("runs:", perr.Error())
					p.status.Set("textContent", "The server sent unreadable runs.")
				default:
					p.runs, p.loaded = runs, true
					p.status.Set("textContent", runsmodel.StatusText(env, clockTime(time.Now())))
				}
				p.render()
			}
			if p.again || block != p.block || env != p.sw.Env() {
				p.again = false
				p.fetch()
			}
		})
	}()
}

// render draws the run list from the runs held.
func (p *runsPanel) render() {
	now := time.Now()
	frag := document.Call("createDocumentFragment")
	s := p.in.hdr
	for _, r := range p.runs {
		row := runsmodel.View(r, now)
		li := s.el("li", "sc-run", "data-state", row.State, "data-run", row.ID)
		head := s.el("div", "sc-run-head")
		at := row.Started.Format(time.RFC3339Nano)
		appendAll(head,
			s.text("span", "sc-run-status", row.Status),
			s.text("span", "", row.Trigger),
			s.text("span", "", row.When),
			s.text("time", "", "started "+localTime(at), "datetime", at),
			s.text("span", "", row.Duration))
		li.Call("appendChild", head)
		if row.Step != "" {
			li.Call("appendChild", s.text("div", "sc-run-step", "Failed at step "+row.Step))
		}
		if row.Error != "" {
			li.Call("appendChild", s.text("pre", "sc-run-error", row.Error))
		}
		frag.Call("appendChild", li)
	}
	p.list.Call("replaceChildren", frag)
	p.empty.Set("hidden", !p.loaded || len(p.runs) > 0)
	if !p.loaded && p.status.Get("textContent").String() == "" {
		p.status.Set("textContent", "Loading runs...")
	}
	p.in.publishControls()
}

// tick redraws the relative times while the list is on screen.
func (p *runsPanel) tick() {
	if p.ticking {
		return
	}
	p.ticking = true
	time.AfterFunc(runsTick, func() {
		p.in.loop.post(func() {
			p.ticking = false
			if p.visible() {
				p.render()
				p.tick()
			}
		})
	})
}

// onEvent receives a "runs" event's data, or "" when the stream (re)opened
// and events may have been missed. Any goroutine.
func (p *runsPanel) onEvent(data string) {
	if data == "" {
		go p.fetchLatest(runsmodel.EnvDraft)
		go p.fetchLatest(runsmodel.EnvProd)
		p.in.loop.post(func() {
			if p.visible() {
				p.fetch()
			}
		})
		return
	}
	n, err := runsmodel.ParseNotice(data)
	if err != nil {
		consoleError("runs event:", err.Error())
		return
	}
	go p.fetchLatest(n.Env)
	p.in.loop.post(func() {
		if p.visible() && n.Concerns(p.sw.Env(), p.block) {
			p.fetch()
		}
	})
}

// fetchLatest loads the latest outcome of every block in env for the canvas
// marks. Before the first promote prod answers an empty list. Any goroutine.
func (p *runsPanel) fetchLatest(env string) {
	p.mu.Lock()
	f := p.latest[env]
	if f.busy {
		f.again = true
		p.mu.Unlock()
		return
	}
	f.busy = true
	p.mu.Unlock()
	for {
		status, text, err := fetchJSON("GET", p.a.live.apiPath(runsmodel.LatestPath(env)), "")
		var l runsmodel.Latest
		if err == nil && status == 200 {
			var perr error
			if l, perr = runsmodel.ParseLatest([]byte(text)); perr != nil {
				consoleError("runs/latest:", perr.Error())
			}
		}
		p.mu.Lock()
		if l != nil {
			f.l = l
		}
		again := f.again
		f.again = false
		f.busy = again
		p.mu.Unlock()
		if l != nil {
			p.a.invalidate()
		}
		if !again {
			return
		}
	}
}

// marker is the label of the block's canvas mark, "" when its last runs did
// not fail; a failed prod run wins (runsmodel.Marker). Any goroutine.
func (p *runsPanel) marker(id string) string {
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return runsmodel.Marker(p.latest[runsmodel.EnvDraft].l, p.latest[runsmodel.EnvProd].l, id)
}

// localTime is an ISO time in the viewer's locale and time zone, with seconds.
func localTime(iso string) string {
	d := global.Get("Date").New(iso)
	return d.Call("toLocaleString", js.Undefined(), map[string]any{"dateStyle": "short", "timeStyle": "medium"}).String()
}

// clockTime is the viewer's local clock time of t.
func clockTime(t time.Time) string {
	d := global.Get("Date").New(float64(t.UnixMilli()))
	return d.Call("toLocaleTimeString", js.Undefined(), map[string]any{"timeStyle": "medium"}).String()
}
