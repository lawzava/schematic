//go:build js

// Command ui is the schematic canvas: Gio compiled to WASM draws the
// project's blocks and edges from the server's snapshot, kept live through
// the event stream. DOM elements driven from Go handle the build label, the
// look toggle and the feedback dialog.
//
// Build: go run gioui.org/cmd/gogio@v0.10.3 -target js -o <dir> ./ui
package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"gioui.org/app"
	"gioui.org/font/gofont"
	"gioui.org/font/opentype"
	"gioui.org/io/event"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/op/clip"
	"gioui.org/text"

	"github.com/lawzava/schematic/ui/camera"
	"github.com/lawzava/schematic/ui/chromemodel"
	"github.com/lawzava/schematic/ui/hook"
	"github.com/lawzava/schematic/ui/planmodel"
	"github.com/lawzava/schematic/ui/proj"
	"github.com/lawzava/schematic/ui/scene"
	"github.com/lawzava/schematic/ui/shot"
)

// Ship the Latin subset and its license together in the WASM.
//
//go:embed fonts/Gaegu.ttf fonts/OFL.txt
var lettering embed.FS

type shotResult struct {
	url string
	err error
}

type canvasApp struct {
	win    *app.Window
	hook   *hook.Hook
	live   *live
	th     *text.Shaper
	insp   *inspector
	chrome *appChrome
	plan   *planUI           // set when the chrome is mounted; read by the frame loop through its own lock
	tools  chromemodel.Tools // guarded by mu

	ready      atomic.Bool // the window delivered its first frame event
	clean      atomic.Bool // clean look instead of hand-drawn
	penTool    atomic.Bool
	eraserTool atomic.Bool
	bridge     *pointerBridge
	ink        inkCanvas // guarded by mu, like the scene

	mu        sync.Mutex // guards sc, needFit, status and the fields below
	sc        *scene.Scene
	needFit   bool   // fit the camera to the blocks once, when the first ones arrive
	status    string // shown while the canvas has no blocks
	emptyHint string // only when the welcome is hidden; errors take precedence
	// canvas is the part of the viewport the chrome leaves free (screen dp),
	// as the chrome measured it (issue #72).
	canvas camera.Rect
	// haveSnap is true once a snapshot is on the canvas. follow fits the
	// first blocks while the chrome settles, and later keeps blocks a
	// snapshot adds (a prompt, an agent) in view for a moment.
	haveSnap bool
	follow   scene.Follow

	// activity counts the person's input outside the scene: canvas presses
	// with any tool, focus moving into a field, typing. It is bumped in the
	// DOM event handler itself, so the follow ends before the next frame.
	// typing holds reveals back while the person edits a field or drafts a
	// prompt; typingMu guards it, apart from mu, for the DOM handlers.
	activity atomic.Int64
	typingMu sync.Mutex
	typing   scene.Typing

	shotReq chan chan shotResult
}

func main() {
	waitForAccess()
	a := &canvasApp{
		sc:      &scene.Scene{Cam: camera.New()},
		hook:    hook.New(),
		win:     new(app.Window),
		needFit: true,
		status:  "Loading...",
		shotReq: make(chan chan shotResult, 1),
	}
	a.live = newLive(a, a.hook)
	a.insp = newInspector(a.hook, a.live, a.deselect)
	a.live.onApplied = func(body []byte) { a.insp.modelApplied(body); a.chrome.modelApplied(body) }
	a.insp.reveal = a.reveal
	a.insp.cam = func() camera.Camera { a.mu.Lock(); defer a.mu.Unlock(); return a.sc.Cam }
	a.insp.camBack = func(before, after camera.Camera) {
		a.mu.Lock()
		now := a.sc.Cam
		a.sc.Cam = camera.AfterSheetClosed(true, before, after, now)
		moved := a.sc.Cam != now
		a.mu.Unlock()
		if moved {
			a.invalidate()
		}
	}
	a.bridge = installBridge(a)
	publish(a.hook)

	fb := &feedbackUI{hook: a.hook, capture: a.capture}
	setVersion := installChrome(fb)
	a.insp.mount()
	a.insp.runs = newRunsPanel(a, a.insp)
	a.live.onRuns = a.insp.runs.onEvent
	a.chrome = mountAppChrome(a, fb)
	a.live.onChromeEvent = a.chrome.event
	a.live.onChromeState = a.chrome.liveState
	go a.loadVersion(setVersion)
	a.win.Option(app.Title("schematic"))
	a.live.start()

	go func() {
		if err := a.run(); err != nil {
			a.hook.AddError("window: " + err.Error())
			publish(a.hook)
			consoleError("schematic window closed:", err.Error())
			os.Exit(1)
		}
		os.Exit(0)
	}()
	app.Main()
}

// toggleClean flips the look and reports whether clean is now on.
func (a *canvasApp) toggleClean() bool {
	on := !a.clean.Load()
	a.clean.Store(on)
	a.hook.SetClean(on)
	publish(a.hook)
	a.invalidate()
	return on
}

// deselect clears the canvas selection (the inspector's close button).
func (a *canvasApp) deselect() {
	a.mu.Lock()
	a.sc.Select("")
	a.mu.Unlock()
	a.invalidate()
}

// reveal pans the canvas so that the block lies inside the screen rectangle
// (CSS px, which are dp): the inspector asks for it on a narrow screen, where
// its sheet covers the lower part of the canvas.
func (a *canvasApp) reveal(id string, x0, y0, x1, y1 float64) {
	a.mu.Lock()
	view := chromemodel.RevealView(camera.Rect{X0: x0, Y0: y0, X1: x1, Y1: y1}, a.canvas)
	moved := a.sc.Reveal(id, view, 12)
	a.mu.Unlock()
	if moved {
		a.invalidate()
	}
}

// invalidate asks for a new frame, once the window can take the request.
func (a *canvasApp) invalidate() {
	if a.ready.Load() {
		a.win.Invalidate()
	}
}

// applyModel puts a new snapshot on the canvas. It is called from the
// network goroutine.
func (a *canvasApp) applyModel(build func() (proj.Snapshot, []*scene.Block, []scene.Edge, bool)) {
	a.mu.Lock()
	snap, blocks, edges, ok := build()
	if !ok {
		a.mu.Unlock()
		return
	}
	added := a.sc.Replace(blocks, edges)
	switch {
	case a.needFit && len(a.sc.Blocks) > 0:
		// The first blocks: fit them, and fit again while the chrome settles.
		a.needFit = false
		a.follow.Fit(a.sc, time.Now(), fitSettle, int(a.activity.Load()))
	case a.haveSnap && len(added) > 0 && !a.typingBusy():
		a.follow.Show(a.sc, added, time.Now(), showFor, int(a.activity.Load()))
	}
	first := !a.haveSnap
	a.haveSnap = true
	a.replaceInk(snap)
	a.status = ""
	a.mu.Unlock()
	if first && snap.Name != "" {
		a.win.Option(app.Title(snap.Name + " · Schematic"))
	}
	a.hook.SetModel(snap.Revision, snap.Seq, len(blocks), len(edges))
	publish(a.hook)
	a.invalidate()
	a.live.kick() // also releases strokes queued before the first snapshot
}

// showFor is how long blocks a snapshot added are kept in view: long enough
// for the prompt result or a sheet that opens with them to take its space.
const showFor = 2 * time.Second

// fitSettle is how long the first fit follows the chrome as it settles: the
// prompt bar appears only once /api/llm/settings answers (review of #101).
const fitSettle = 5 * time.Second

// canvasMargin keeps fitted and revealed blocks clear of the chrome, in dp.
const canvasMargin = 12

// noteActivity records input by the person outside the scene. The DOM
// handlers call it directly, so the follow ends before the next frame.
func (a *canvasApp) noteActivity() { a.activity.Add(1) }

// noteTyping updates the typing state from a DOM handler or the prompt.
func (a *canvasApp) noteTyping(fn func(*scene.Typing)) {
	a.typingMu.Lock()
	fn(&a.typing)
	a.typingMu.Unlock()
}

// typingBusy reports whether a reveal must wait for the person to stop typing.
func (a *canvasApp) typingBusy() bool {
	a.typingMu.Lock()
	defer a.typingMu.Unlock()
	return a.typing.Busy()
}

// setCanvas records the free canvas the chrome measured (CSS px). A change
// while the follow is active asks for a frame, so blocks move out from under
// a region that just opened.
func (a *canvasApp) setCanvas(r camera.Rect) {
	a.mu.Lock()
	changed := r != a.canvas
	a.canvas = r
	pending := a.follow.Active()
	a.mu.Unlock()
	a.hook.SetCanvas(r)
	if changed && pending {
		a.invalidate()
	}
}

// view is the free canvas, or the whole w by h screen (dp) before the chrome
// has measured it.
func (a *canvasApp) view(w, h float64) camera.Rect {
	if a.canvas.X1 > a.canvas.X0 && a.canvas.Y1 > a.canvas.Y0 {
		return a.canvas
	}
	return camera.Rect{X1: w, Y1: h}
}

// setStatus sets the message shown while the canvas has no blocks.
func (a *canvasApp) setStatus(msg string) {
	a.mu.Lock()
	a.status = msg
	a.mu.Unlock()
	a.invalidate()
}

// loadVersion shows which build the server reports. The UI is served by the
// same binary (or by -ui-dir next to it), so its version is the server's.
func (a *canvasApp) loadVersion(set func(string)) {
	status, body, err := fetchJSON("GET", "/api/health", "")
	version := "unknown"
	if err == nil && status == 200 {
		var h struct {
			Version string `json:"version"`
		}
		if json.Unmarshal([]byte(body), &h) == nil && h.Version != "" {
			version = h.Version
		}
	}
	set(version)
	a.hook.SetVersion(version)
	publish(a.hook)
}

func (a *canvasApp) run() error {
	data, err := lettering.ReadFile("fonts/Gaegu.ttf")
	if err != nil {
		return err
	}
	faces, err := opentype.ParseCollection(data)
	if err != nil {
		return err
	}
	a.th = text.NewShaper(text.NoSystemFonts(), text.WithCollection(append(gofont.Regular(), faces...)))
	var ops op.Ops
	for {
		switch e := a.win.Event().(type) {
		case app.DestroyEvent:
			return e.Err
		case app.FrameEvent:
			a.ready.Store(true)
			gtx := app.NewContext(&ops, e)
			dropped := a.frame(gtx)
			e.Frame(gtx.Ops)
			a.afterFrame(gtx)
			if dropped {
				a.live.kick()
			}
		}
	}
}

func (a *canvasApp) frame(gtx layout.Context) (dropped bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	ppd := gtx.Metric.PxPerDp
	size := gtx.Constraints.Max
	if size.X > 0 && size.Y > 0 {
		view := a.view(float64(size.X)/float64(ppd), float64(size.Y)/float64(ppd))
		a.follow.Step(a.sc, view, canvasMargin, time.Now(), int(a.activity.Load()))
	}
	a.handlePenInput(float64(ppd), size.X, size.Y)
	a.handleInput(gtx, float64(ppd))

	v := view{cam: a.sc.Cam, ppd: ppd, clean: a.clean.Load()}
	drawBackground(gtx, v)

	area := clip.Rect{Max: size}.Push(gtx.Ops)
	event.Op(gtx.Ops, a)
	area.Pop()

	for _, e := range a.sc.Edges {
		drawEdge(gtx, v, a.sc, e, e.ID != "" && e.ID == a.sc.SelectedEdge)
	}
	var plan planmodel.Status
	havePlan := false
	if a.plan != nil {
		plan, havePlan = a.plan.current()
	}
	for _, b := range a.sc.Blocks {
		var dot *planmodel.Dot
		if havePlan {
			if d, ok := plan.DotFor(b.ID); ok {
				dot = &d
			}
		}
		drawBlock(gtx, a.th, v, b, b.ID == a.sc.Selected, dot)
		if label := a.insp.runs.marker(b.ID); label != "" {
			drawRunFailed(gtx, a.th, v, b, label)
		}
	}
	// Each label keeps off the plates placed before it (issue #117).
	var plates []camera.Rect
	for _, e := range a.sc.LabelOrder() {
		drawEdgeLabel(gtx, a.th, v, a.sc, e, &plates)
	}
	if edge := a.tools.InvalidEdge(); edge != nil && a.sc.Block(edge.From) != nil && a.sc.Block(edge.To) != nil {
		drawEdge(gtx, v, a.sc, *edge, false)
		drawEdgeLabel(gtx, a.th, v, a.sc, *edge, &plates)
	}
	a.drawInk(gtx, v)
	if len(a.sc.Blocks) == 0 {
		msg := a.status
		if msg == "" && len(a.ink.rows)+len(a.ink.local) == 0 {
			msg = a.emptyHint
		}
		drawEmpty(gtx, a.th, msg)
	}
	// Register released drags in this very step, while the canvas lock is held:
	// a snapshot cannot apply between the end of the drag and its pending
	// drop, so it cannot snap the block back.
	drops := a.sc.TakeDrops()
	for _, d := range drops {
		a.live.drop(d)
	}
	queued := a.ink.writes
	a.ink.writes = false
	return len(drops) > 0 || queued
}

func (a *canvasApp) handleInput(gtx layout.Context, ppd float64) {
	for {
		ev, ok := gtx.Event(pointer.Filter{
			Target:  a,
			Kinds:   pointer.Scroll,
			ScrollY: pointer.ScrollRange{Min: -4000, Max: 4000},
		})
		if !ok {
			return
		}
		e, ok := ev.(pointer.Event)
		if !ok {
			continue
		}
		p := camera.Point{X: float64(e.Position.X) / ppd, Y: float64(e.Position.Y) / ppd}
		a.sc.Wheel(p, float64(e.Scroll.Y))
	}
}

// afterFrame runs once the frame is submitted: it records timing, publishes
// the test hook and serves a pending screenshot request.
func (a *canvasApp) afterFrame(gtx layout.Context) {
	if gtx.Constraints.Max.X <= 0 || gtx.Constraints.Max.Y <= 0 {
		return
	}
	ms := nowMs()
	a.mu.Lock()
	first := a.hook.FrameDone(ms, a.sc)
	sel, edge, taps := a.sc.Selected, a.sc.SelectedEdge, a.sc.Taps
	a.mu.Unlock()
	a.insp.noteCanvas(sel, edge)
	a.insp.noteTaps(taps)
	a.chrome.tick()
	if first {
		consoleLog(fmt.Sprintf("FIRST_FRAME_MS %.0f", ms))
	}
	publish(a.hook)

	select {
	case reply := <-a.shotReq:
		reply <- a.grab()
	default:
	}
}

// grab reads the canvas. Gio creates its WebGL context with
// preserveDrawingBuffer, so toDataURL right after a frame is not blank.
func (a *canvasApp) grab() shotResult {
	cnv := document.Call("querySelector", "canvas")
	if cnv.IsNull() {
		return shotResult{err: errors.New("no canvas element")}
	}
	url := cnv.Call("toDataURL", "image/png").String()
	if err := shot.CheckDataURL(url); err != nil {
		return shotResult{err: err}
	}
	return shotResult{url: url}
}

// capture asks the frame loop for a screenshot and waits for it. Call it from
// a goroutine.
func (a *canvasApp) capture() (string, error) {
	reply := make(chan shotResult, 1)
	select {
	case a.shotReq <- reply:
	default:
		return "", errors.New("another capture is running")
	}
	a.win.Invalidate()
	select {
	case r := <-reply:
		return r.url, r.err
	case <-time.After(3 * time.Second):
		return "", errors.New("no frame within 3 s")
	}
}
