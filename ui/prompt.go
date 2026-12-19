//go:build js

package main

import (
	"fmt"
	"strings"
	"syscall/js"

	"github.com/lawzava/schematic/ui/chromemodel"
	"github.com/lawzava/schematic/ui/promptmodel"
	"github.com/lawzava/schematic/ui/scene"
)

// promptCSS styles the prompt bar and its result panel.
// It is added after the chrome and inspector styles: on a phone the
// bar sits above the toolbar, so the sheets and panels make room for it. The
// bar carries the build label, which would otherwise sit under it. Beside an
// open sheet the bar and its result narrow only where the chrome layout says
// they fit (data-sc-beside, chromemodel's Crowded rule); elsewhere the sheet
// stops above the bar and never shares space with the result. On a phone the
// panels start below the measured top edge (--sc-sheet-top, which clears the
// notices); :root outranks the panels' own ID rules.
const promptCSS = `
:root { --sc-pbar: 96px; --sc-room: 100dvh; }
.sc-prompt-bar { position:fixed; z-index:17; box-sizing:border-box; display:flex; flex-wrap:wrap; align-items:center; gap:4px 8px; padding:6px 8px; border:2px solid #2b2b2b; border-radius:12px; background:#faf7f0; color:#2b2b2b; font:15px system-ui,sans-serif; box-shadow:3px 4px 0 #2b2b2b55;
 left:var(--sc-pleft,176px); right:12px; margin:0 auto; width:min(720px,calc(100vw - var(--sc-pleft,176px) - 12px)); bottom:calc(12px + env(safe-area-inset-bottom)); }
.sc-prompt-bar[hidden], .sc-prompt-bar > [hidden] { display:none; }
.sc-prompt-scope { flex:1 0 100%; order:-1; display:flex; justify-content:space-between; gap:8px; font-size:12px; line-height:1.3; color:#5b5648; }
.sc-prompt-scope-text { min-width:0; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
.sc-prompt-build { flex:none; font:11px/1.3 ui-monospace,monospace; }
[data-sc-prompt] .sc-version { display:none; }
.sc-prompt-bar input[type=text] { flex:1 1 140px; min-width:0; min-height:44px; box-sizing:border-box; padding:8px 10px; border:2px solid #2b2b2b; border-radius:8px; background:#fff; color:#2b2b2b; font:16px/1.3 system-ui,sans-serif; }
.sc-prompt-bar input:focus { outline:3px solid #1d4ed8; outline-offset:1px; }
.sc-prompt-bar .sc-btn { flex:none; }
.sc-prompt-result { position:fixed; z-index:19; box-sizing:border-box; display:flex; flex-direction:column; gap:8px; overflow:auto; padding:12px; scroll-padding:64px 12px 12px; border:2px solid #2b2b2b; border-radius:12px; background:#faf7f0; color:#2b2b2b; font:15px/1.4 system-ui,sans-serif; box-shadow:3px 4px 0 #2b2b2b55;
 left:var(--sc-pleft,176px); right:12px; margin:0 auto; width:min(720px,calc(100vw - var(--sc-pleft,176px) - 12px)); bottom:var(--sc-pbar); max-height:min(46dvh,420px,var(--sc-room)); }
.sc-prompt-result[hidden] { display:none; }
.sc-prompt-head { display:flex; align-items:flex-start; justify-content:space-between; gap:8px; position:sticky; top:-12px; z-index:1; margin:-12px -12px 0; padding:12px 12px 4px; background:#faf7f0; }
.sc-prompt-headline { font-weight:600; overflow-wrap:anywhere; padding-top:10px; }
.sc-prompt-text { margin:0; color:#5b5648; font-size:14px; overflow-wrap:anywhere; white-space:pre-wrap; }
.sc-prompt-text p { margin:0 0 4px; }
.sc-prompt-result .sc-prompt-text ul, .sc-prompt-result .sc-prompt-text ol { display:block; margin:0 0 4px; padding-left:20px; gap:0; }
.sc-prompt-result .sc-prompt-text ul { list-style:disc; }
.sc-prompt-result .sc-prompt-text ol { list-style:decimal; }
.sc-prompt-result code { font:13px/1.3 ui-monospace,monospace; padding:0 3px; border-radius:4px; background:#ece6d6; color:#2b2b2b; }
.sc-prompt-result strong { color:#2b2b2b; }
.sc-prompt-result h3 { margin:4px 0 0; font-size:13px; letter-spacing:.06em; text-transform:uppercase; color:#5b5648; }
.sc-prompt-result ul { list-style:none; margin:0; padding:0; display:flex; flex-direction:column; gap:6px; }
.sc-applied { padding:6px 10px; border:1.5px solid #cfc8b4; border-radius:8px; background:#fff; }
.sc-applied-sum { display:block; font-weight:600; font-size:14px; overflow-wrap:anywhere; }
.sc-why-line { display:block; font-size:13px; color:#5b21b6; overflow-wrap:anywhere; }
.sc-proposal { display:flex; flex-direction:column; gap:6px; padding:8px 10px; border:2px solid #7c3aed; border-radius:8px; background:#f5f3ff; }
.sc-proposal-fields li { font-size:13px; overflow-wrap:anywhere; }
.sc-proposal-fields b { font-family:ui-monospace,monospace; font-weight:600; }
.sc-proposal-err { font-size:13px; color:#b91c1c; }
.sc-prompt-note { margin:0; font-size:13px; color:#5b5648; overflow-wrap:anywhere; }
.sc-prompt-result .sc-row { justify-content:flex-start; }
@media(max-width:600px) {
 .sc-prompt-bar { left:4px; right:4px; width:auto; bottom:max(calc(var(--sc-kb,0px) + 72px),calc(72px + env(safe-area-inset-bottom))); padding:4px 6px; }
 .sc-prompt-result { left:4px; right:4px; width:auto; bottom:var(--sc-pbar); max-height:min(44dvh,var(--sc-room)); }
 .sc-sheet { left:4px; right:4px; bottom:var(--sc-pbar); max-height:min(var(--sc-sheet-max),var(--sc-room)); border-width:2px; border-radius:14px; }
 :root #sc-timeline, :root #sc-palette, :root #sc-captures, :root #sc-envvals { top:calc(var(--sc-sheet-top) + env(safe-area-inset-top)); bottom:var(--sc-pbar); }
}
@media(min-width:601px) {
 .sc-chrome-panel { bottom:var(--sc-pbar); }
 .sc-sheet { bottom:var(--sc-pbar); }
}
[data-sc-beside=true] body:has(.sc-sheet.open) .sc-prompt-bar, [data-sc-beside=true] body:has(.sc-sheet.open) .sc-prompt-result { right:404px; width:min(720px,calc(100vw - var(--sc-pleft,176px) - 404px)); }
`

// promptUI is the prompt bar and result panel. Both belong to the UI loop.
type promptUI struct {
	c          *appChrome
	s          *scope
	run        promptmodel.Run
	props      promptmodel.Proposals
	propErr    map[string]string
	busy       map[string]bool
	open       bool
	configured bool

	bar, scopeEl, scopeText, buildText, input, send, chip, result js.Value
	resultScope                                                   *scope
	lastScope, lastSig, lastPbar, lastRoom, lastPlaceholder       string
	// seenProps are the proposals already rendered once; a new one is
	// scrolled fully into view (judge finding J3).
	seenProps map[string]bool
	// scrollTo is the new proposal kept in view while its run goes on.
	scrollTo string
}

func newPromptUI(c *appChrome) *promptUI {
	return &promptUI{c: c, s: c.s, propErr: map[string]string{}, busy: map[string]bool{}}
}

func (p *promptUI) mount() {
	s := p.s
	document.Get("head").Call("appendChild", s.text("style", "", promptCSS))
	p.bar = s.el("form", "sc-prompt-bar", "id", "sc-prompt-bar", "aria-label", "Prompt", "role", "search")
	p.scopeEl = s.el("div", "sc-prompt-scope", "id", "sc-prompt-scope")
	p.scopeText = s.text("span", "sc-prompt-scope-text", "Whole project")
	// The build label sits at the bottom left, where the bar would cover it
	// (issue #90); the bar shows it instead while it is on screen.
	p.buildText = s.el("span", "sc-prompt-build", "id", "sc-prompt-build")
	appendAll(p.scopeEl, p.scopeText, p.buildText)
	p.input = s.el("input", "", "type", "text", "id", "sc-prompt-input", "autocomplete", "off", "enterkeyhint", "send",
		"placeholder", promptmodel.Placeholder(global.Get("innerWidth").Float()), "aria-label", "Prompt")
	p.send = s.text("button", "sc-btn primary", "Send", "id", "sc-prompt-send", "type", "submit")
	p.chip = p.c.button("sc-proposals-chip", "", func() { p.open = !p.open; p.render() })
	p.chip.Set("hidden", true)
	appendAll(p.bar, p.scopeEl, p.input, p.send, p.chip)
	document.Get("body").Call("appendChild", p.bar)
	p.bar.Set("hidden", true) // until the server says it can take prompts

	p.result = s.el("aside", "sc-prompt-result", "id", "sc-prompt-result", "aria-label", "Prompt result")
	p.result.Set("hidden", true)
	document.Get("body").Call("appendChild", p.result)

	s.listenNow(p.bar, "submit", func(e js.Value) { e.Call("preventDefault") })
	s.listen(p.bar, "submit", func(js.Value) { p.submit() })
	s.listen(p.input, "input", func(js.Value) { p.syncSend() })
	s.listen(p.result, "keydown", func(e js.Value) {
		if e.Get("key").String() == "Escape" {
			p.open = false
			p.render()
			p.input.Call("focus")
		}
	})
	p.syncSend()
	go p.checkPrompts()
}

// Servers without prompt support return 404. Keep proposal review
// available even when the operator hasn't enabled new prompts.
func (p *promptUI) checkPrompts() {
	status, body, err := fetchJSON("GET", "/api/llm/settings", "")
	if err != nil || status != 200 {
		return
	}
	p.c.a.insp.loop.post(func() {
		p.configured = promptmodel.Configured(body)
		p.syncSend()
		p.render()
	})
	p.refreshProposals()
}

// layout publishes how much room the bar takes at the bottom of the screen, so
// the sheets, panels and the result stay clear of it whatever its height (a
// phone wraps its proposals chip onto a second row).
func (p *promptUI) layout() {
	if ph := promptmodel.Placeholder(global.Get("innerWidth").Float()); ph != p.lastPlaceholder {
		p.lastPlaceholder = ph
		p.input.Call("setAttribute", "placeholder", ph)
	}
	if v := document.Call("getElementById", "sc-version").Get("textContent"); v.Type() == js.TypeString && v.String() != p.buildText.Get("textContent").String() {
		p.buildText.Set("textContent", v.String())
	}
	width, height := global.Get("innerWidth").Float(), global.Get("innerHeight").Float()
	fallback := 16.0
	if width <= 600 {
		fallback = 80 + keyboardInset() // above the phone toolbar and the keyboard
	}
	var tops []float64
	if !p.bar.Get("hidden").Bool() {
		_, y, _, _ := rect(p.bar)
		tops = append(tops, y)
	} else if label := document.Call("getElementById", "sc-version"); width > 600 && !label.IsNull() {
		// Without the bar the build label is the footer at the bottom left.
		if _, y, _, h := rect(label); h > 0 {
			tops = append(tops, y)
		}
	}
	pbar := chromemodel.FooterRoom(height, fallback, tops...)
	v := fmt.Sprintf("%.0fpx", pbar)
	if v != p.lastPbar {
		p.lastPbar = v
		setRootVar("--sc-pbar", v)
	}
	// The result and the phone sheet fit between the top edge (header or
	// notice) and the footer, both measured in the layout viewport: the bar
	// already sits above the keyboard, so the keyboard is not subtracted again.
	room := fmt.Sprintf("%.0fpx", chromemodel.Room(p.c.topEdge, height-pbar+8))
	if room != p.lastRoom {
		p.lastRoom = room
		setRootVar("--sc-room", room)
	}
}

// selection returns the selected block and its label ("" when none).
func (p *promptUI) selection() (id, label string) {
	a := p.c.a
	a.mu.Lock()
	defer a.mu.Unlock()
	id = a.sc.Selected
	if b := a.sc.Block(id); b != nil {
		return id, b.Label
	}
	return "", ""
}

// syncScope keeps the line above the input in step with the selection.
// It runs on every frame, so it only touches the DOM on change.
func (p *promptUI) syncScope() {
	p.layout()
	id, label := p.selection()
	var labels []string
	if id != "" {
		labels = []string{label}
	}
	text := promptmodel.Scope(labels)
	if text == p.lastScope {
		return
	}
	p.lastScope = text
	p.scopeText.Set("textContent", text)
}

// A touch dismissal shouldn't open a virtual keyboard. Keyboard activation
// and desktop clicks still return to the prompt for the next question.
func (p *promptUI) returnFocus(e js.Value) {
	if e.Get("type").String() == "click" && e.Get("detail").Int() > 0 {
		pointer := e.Get("pointerType")
		if pointer.String() == "touch" || (pointer.IsUndefined() && global.Call("matchMedia", "(pointer: coarse)").Get("matches").Bool()) {
			p.input.Call("blur")
			return
		}
	}
	p.input.Call("focus")
}

func (p *promptUI) syncSend() {
	empty := strings.TrimSpace(p.input.Get("value").String()) == ""
	p.send.Set("disabled", !p.configured || empty || p.run.Status == promptmodel.Running)
}

func (p *promptUI) submit() {
	text := strings.TrimSpace(p.input.Get("value").String())
	if !p.configured || text == "" || p.run.Status == promptmodel.Running {
		return
	}
	id, _ := p.selection()
	var sel []string
	if id != "" {
		sel = []string{id}
	}
	body, err := promptmodel.PromptBody(p.c.a.live.session, text, sel)
	if err != nil {
		return
	}
	p.run.Begin(text)
	// The results of this prompt are revealed again (review of #101).
	p.c.a.noteTyping(func(t *scene.Typing) { t.Submit() })
	p.open = true
	p.c.hideCrowdedInspector()
	p.syncSend()
	p.render()
	url := p.c.a.live.apiPath("/prompt")
	go func() {
		status, resp, ferr := fetchJSON("POST", url, string(body))
		if ferr != nil {
			status = 0
		}
		p.c.a.insp.loop.post(func() {
			p.run.Response(status, resp)
			// A prompt typed during the run stays, and stays a draft.
			if status == 200 && promptmodel.ClearsInput(p.input.Get("value").String(), text) {
				p.input.Set("value", "")
				p.c.a.noteTyping(func(t *scene.Typing) { t.Cleared() })
			}
			p.syncSend()
			p.render()
		})
		p.refreshProposals()
		p.c.a.live.refresh() // show what the run changed even if an event was missed
	}()
}

// onEvent receives a "prompt" event of the stream. Any goroutine.
func (p *promptUI) onEvent(data string) {
	p.c.a.insp.loop.post(func() {
		resolved, err := p.run.Event([]byte(data))
		if err != nil {
			consoleError(err.Error())
			return
		}
		if resolved != "" {
			p.props.Remove(resolved)
			p.run.DropProposal(resolved)
			delete(p.propErr, resolved)
		} else if strings.Contains(data, `"type":"proposal"`) {
			go p.refreshProposals()
		}
		if strings.Contains(data, `"type":"start"`) && !p.run.Mine {
			p.open = true
			p.c.hideCrowdedInspector()
		}
		p.syncSend()
		p.render()
	})
}

func (p *promptUI) refreshProposals() {
	if p.c.a.live.projectID() == "" {
		return
	}
	status, body, err := fetchJSON("GET", p.c.a.live.apiPath("/proposals"), "")
	if err != nil || status != 200 {
		return
	}
	p.c.a.insp.loop.post(func() {
		if err := p.props.Replace([]byte(body)); err != nil {
			consoleError(err.Error())
			return
		}
		if len(p.props.List) > 0 && p.run.Status == promptmodel.Idle {
			p.open = true
		}
		p.render()
	})
}

// maxDiffLines bounds the changed leaves a proposal card lists per field.
const maxDiffLines = 8

// richText appends the model's text to root as paragraphs and lists of
// spans. Every piece is a text node or an element whose textContent is set:
// model text never becomes markup.
func richText(s *scope, root js.Value, text string) {
	for _, b := range promptmodel.Rich(text) {
		switch b.Kind {
		case "ul", "ol":
			list := s.el(b.Kind, "")
			for _, l := range b.Lines {
				li := s.el("li", "")
				appendSpans(s, li, l)
				list.Call("appendChild", li)
			}
			root.Call("appendChild", list)
		default:
			para := s.el("p", "")
			for i, l := range b.Lines {
				if i > 0 {
					para.Call("appendChild", s.el("br", ""))
				}
				appendSpans(s, para, l)
			}
			root.Call("appendChild", para)
		}
	}
}

func appendSpans(s *scope, parent js.Value, spans []promptmodel.Span) {
	for _, sp := range spans {
		switch {
		case sp.Code:
			parent.Call("appendChild", s.text("code", "", sp.Text))
		case sp.Bold:
			parent.Call("appendChild", s.text("strong", "", sp.Text))
		default:
			parent.Call("appendChild", document.Call("createTextNode", sp.Text))
		}
	}
}

// whyLine is the "Why: …" line of a change or proposal, its bold and code
// rendered.
func whyLine(s *scope, rationale string) js.Value {
	line := s.text("span", "sc-why-line", "Why: ")
	appendSpans(s, line, promptmodel.Inline(rationale))
	return line
}

func sourcePhrase(src string) string {
	switch src {
	case "user":
		return "your choice"
	case "agent":
		return "an agent's choice"
	}
	return src
}

// render brings the result panel and the proposals chip in line with the state.
func (p *promptUI) render() {
	n := len(p.props.List)
	p.chip.Set("hidden", n == 0)
	p.input.Set("hidden", !p.configured)
	p.send.Set("hidden", !p.configured)
	if visible := promptmodel.ShowBar(p.configured, n); visible == p.bar.Get("hidden").Bool() {
		p.bar.Set("hidden", !visible)
		document.Get("documentElement").Call("toggleAttribute", "data-sc-prompt", visible)
		p.lastScope = ""
		p.syncScope()
		p.c.resize()
	}
	if n > 0 {
		label := fmt.Sprintf("%d proposals", n)
		if n == 1 {
			label = "1 proposal"
		}
		p.chip.Set("textContent", label)
		p.chip.Call("setAttribute", "aria-expanded", p.open)
	}
	// Resolving the last waiting proposal keeps the panel up with what
	// happened (issue #116, F8).
	show := p.open && p.run.HasNews(n)
	if show && p.result.Get("hidden").Bool() {
		// The result never shares space with a left panel, nor with the
		// sheet where they do not fit side by side: opening it closes them.
		p.c.regionOpened(chromemodel.ResultRegion)
	}
	p.result.Set("hidden", !show)
	if !show {
		p.lastSig = ""
		p.c.publishControls()
		return
	}
	sig := fmt.Sprintf("%v|%s|%s|%s|%d|%d|%v|%v", p.run.Status, p.run.Headline(), p.run.IdleHeadline(n), p.run.Text, len(p.run.Applied), len(p.run.Retries), p.props.List, p.propErr) +
		fmt.Sprint(p.busy)
	if sig == p.lastSig {
		return
	}
	p.lastSig = sig
	if p.resultScope != nil {
		p.resultScope.close()
	}
	s := newScope(p.c.a.insp.loop)
	p.resultScope = s
	frag := document.Call("createDocumentFragment")
	run := &p.run

	head := s.el("div", "sc-prompt-head")
	headline := s.text("div", "sc-prompt-headline", run.Headline(), "id", "sc-prompt-headline", "role", "status")
	if run.Status == promptmodel.Idle {
		headline.Set("textContent", run.IdleHeadline(n))
	}
	closeBtn := s.text("button", "sc-btn", "×", "id", "sc-prompt-close", "type", "button", "aria-label", "Close")
	s.listen(closeBtn, "click", func(e js.Value) { p.open = false; p.render(); p.returnFocus(e) })
	appendAll(head, headline, closeBtn)
	frag.Call("appendChild", head)

	if run.Prompt != "" && run.Status != promptmodel.Idle {
		frag.Call("appendChild", s.text("p", "sc-prompt-note", "Prompt: "+run.Prompt))
	}
	if run.Status == promptmodel.Running && run.Text != "" {
		frag.Call("appendChild", s.text("p", "sc-prompt-text", run.Text, "id", "sc-prompt-stream"))
	} else if run.Status != promptmodel.Running && run.Text != "" {
		// The finished text may be Markdown: bold, code and lists become
		// elements with text content only (issue #116).
		// Once a proposal of this run is resolved, its text describes the
		// state when the run ended; the caption says so (judge finding J1).
		if label := run.ReplyLabel(); label != "" {
			frag.Call("appendChild", s.text("p", "sc-prompt-note", label, "id", "sc-prompt-reply-label"))
		}
		reply := s.el("div", "sc-prompt-text", "id", "sc-prompt-reply")
		reply.Get("style").Set("whiteSpace", "normal")
		richText(s, reply, run.Text)
		frag.Call("appendChild", reply)
	}
	if run.Status == promptmodel.Running && len(run.Retries) > 0 {
		frag.Call("appendChild", s.text("p", "sc-prompt-note", "Fixing: "+run.Retries[len(run.Retries)-1]))
	}
	if len(run.Applied) > 0 {
		frag.Call("appendChild", s.text("h3", "", "Applied"))
		ul := s.el("ul", "", "id", "sc-prompt-applied")
		for _, a := range run.Applied {
			li := s.el("li", "sc-applied")
			li.Call("appendChild", s.text("span", "sc-applied-sum", a.Summary))
			if a.Rationale != "" {
				li.Call("appendChild", whyLine(s, a.Rationale))
			}
			ul.Call("appendChild", li)
		}
		frag.Call("appendChild", ul)
	}
	if len(run.Errors) > 0 {
		frag.Call("appendChild", s.text("h3", "", "Refused"))
		frag.Call("appendChild", s.text("p", "sc-prompt-note", "The model asked for these changes, but they were not valid, so nothing of them was applied."))
		ul := s.el("ul", "", "id", "sc-prompt-refused")
		for _, e := range run.Errors {
			ul.Call("appendChild", s.text("li", "sc-prompt-note", e))
		}
		frag.Call("appendChild", ul)
	}
	var firstNew js.Value
	if len(p.props.List) > 0 {
		frag.Call("appendChild", s.text("h3", "", "Proposals"))
		frag.Call("appendChild", s.text("p", "sc-prompt-note", "These fields were set by you or an agent, so the model did not change them. Accept applies the change as you."))
		ul := s.el("ul", "", "id", "sc-proposals")
		for _, pr := range p.props.List {
			card := p.proposalCard(s, pr)
			if !p.seenProps[pr.ID] && p.scrollTo == "" {
				p.scrollTo = pr.ID
			}
			if pr.ID == p.scrollTo {
				firstNew = card
			}
			ul.Call("appendChild", card)
		}
		frag.Call("appendChild", ul)
	}
	p.result.Call("replaceChildren", frag)
	// Only the proposals listed now are remembered: a resolved one never
	// comes back, so the set stays as small as the list.
	seen := make(map[string]bool, len(p.props.List))
	for _, pr := range p.props.List {
		seen[pr.ID] = true
	}
	p.seenProps = seen
	if !firstNew.IsUndefined() {
		// On a phone the panel is short: bring the new card, its Accept and
		// Dismiss row included, fully into view. Text that streams in above
		// it moves it down, so this repeats until the run has ended.
		firstNew.Call("scrollIntoView", map[string]any{"block": "nearest"})
	}
	if firstNew.IsUndefined() || p.run.Status != promptmodel.Running {
		p.scrollTo = ""
	}
	p.c.publishControls()
}

func (p *promptUI) proposalCard(s *scope, pr promptmodel.Proposal) js.Value {
	card := s.el("li", "sc-proposal", "data-proposal", pr.ID)
	card.Call("appendChild", s.text("span", "sc-applied-sum", pr.Summary))
	if pr.Rationale != "" {
		card.Call("appendChild", whyLine(s, pr.Rationale))
	}
	ul := s.el("ul", "sc-proposal-fields")
	for _, f := range pr.Fields {
		// The leaves that differ, not the whole value twice (issue #116).
		for i, d := range f.Diff(maxDiffLines) {
			li := s.el("li", "")
			line := d.Change
			if d.Name != "" {
				li.Call("appendChild", s.text("b", "", d.Name))
				line = "  " + line
			}
			if who := sourcePhrase(f.Source); who != "" && i == 0 { // an unpinned field has no one's choice to name
				line += "  (" + who + ")"
			}
			li.Call("appendChild", s.text("span", "", line))
			ul.Call("appendChild", li)
		}
	}
	card.Call("appendChild", ul)
	if msg := p.propErr[pr.ID]; msg != "" {
		card.Call("appendChild", s.text("div", "sc-proposal-err", msg, "role", "alert"))
	}
	row := s.el("div", "sc-row")
	busy := p.busy[pr.ID]
	dismiss := s.text("button", "sc-btn", "Dismiss", "id", "sc-proposal-dismiss-"+pr.ID, "type", "button")
	accept := s.text("button", "sc-btn primary", "Accept", "id", "sc-proposal-accept-"+pr.ID, "type", "button")
	dismiss.Set("disabled", busy)
	accept.Set("disabled", busy)
	appendAll(row, dismiss, accept)
	card.Call("appendChild", row)
	id := pr.ID
	s.listen(accept, "click", func(js.Value) { p.resolve(id, "accept") })
	s.listen(dismiss, "click", func(js.Value) { p.resolve(id, "dismiss") })
	return card
}

// resolve accepts or dismisses a proposal. Accepting applies it as the person.
func (p *promptUI) resolve(id, verb string) {
	if p.busy[id] {
		return
	}
	p.busy[id] = true
	delete(p.propErr, id)
	p.render()
	url := p.c.a.live.apiPath("/proposals/" + id + "/" + verb)
	body := string(promptmodel.ActorBody(p.c.a.live.session))
	go func() {
		status, resp, err := fetchJSON("POST", url, body)
		if err != nil {
			status = 0
		}
		p.c.a.insp.loop.post(func() {
			delete(p.busy, id)
			if remove, msg := promptmodel.ResolveResult(status, resp); remove {
				p.props.Remove(id) // also when another tab resolved it first
				if status == 200 {
					p.run.Resolved(id, verb+"ed") // "accepted" or "dismissed", for the headline
				}
				p.run.DropProposal(id)
			} else {
				p.propErr[id] = msg
				if status == 409 {
					go p.refreshProposals() // show the current values
				}
			}
			p.render()
		})
		if status == 200 && verb == "accept" {
			p.c.a.live.refresh()
		}
	}()
}
