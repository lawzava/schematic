//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

const (
	stepTimeout = 45 * time.Second
	pollEvery   = 100 * time.Millisecond

	firstQuestion  = "Pizza on Friday?"
	secondQuestion = "Pizza for lunch on Friday?"
	thirdQuestion  = "Friday lunch: pizza?"
)

// page is the browser. Tests replace it with a model of the editor.
type page interface {
	// do runs one browser action, such as click or fill.
	do(ctx context.Context, args ...string) error
	// eval returns the JSON value of a read-only expression.
	eval(ctx context.Context, expr string) (string, error)
}

// reporter prints one line per step: its name, result and duration.
type reporter struct{ out io.Writer }

func (r reporter) step(ctx context.Context, name string, limit time.Duration, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	start := time.Now()
	err := fn(ctx)
	took := time.Since(start).Seconds()
	if err != nil {
		fmt.Fprintf(r.out, "FAIL %s (%.1fs): %v\n", name, took, err)
		return fmt.Errorf("%s: %w", name, err)
	}
	fmt.Fprintf(r.out, "PASS %s (%.1fs)\n", name, took)
	return nil
}

// The expressions only read the page. Every change goes through a control a
// reader of the README would use.
const (
	exprConnected = `() => { const s = window.__schematic; return !!s && s.firstFrameMs > 0 && s.live === "open" && s.errors.length === 0 && document.querySelector("#sc-environment")?.textContent === "connected" && document.querySelector("#sc-welcome")?.hidden === false }`
	exprSaved     = `() => document.querySelector("#sc-page-status")?.textContent.startsWith("Saved ·") === true && document.querySelector("#sc-page-save").disabled && document.querySelector("#sc-page-error").textContent === "" && document.querySelector("#sc-plan-chip").dataset.state === "applied" && !document.querySelector("#sc-promote").disabled`
	exprReview    = `() => document.querySelector("#sc-promote-title")?.textContent === "Publish your draft?" && document.querySelector("#sc-promote-steps").textContent.trim() !== "" && document.querySelector("#sc-promote-confirm").checkVisibility() && !document.querySelector("#sc-promote-confirm").disabled`
	exprPublished = `() => document.querySelector("#sc-promote-confirm")?.checkVisibility() === true ? "" : document.querySelector("#sc-prod-chip")?.textContent ?? ""`
	exprPoll      = `() => ({host: location.hostname, path: location.pathname, question: document.querySelector("h1")?.textContent ?? "", votes: [...document.querySelectorAll("dl dd")].map(e => e.textContent).join("/")})`
	exprPanel     = `() => { const p = document.querySelector("#sc-apps"), i = document.querySelector("#sc-inspector"); return {apps: !!p && p.checkVisibility(), draft: !!p?.querySelector('a[href$="/draft/poll/vote"]'), prod: !!p?.querySelector('a[href$="/prod/poll/vote"]'), inspector: i?.checkVisibility() === true && window.__schematic.inspectorOpen, title: document.querySelector("#sc-inspector-title")?.textContent ?? ""} }`
	exprRows      = `() => ({status: document.querySelector("#sc-rows-status")?.textContent ?? "", choices: [...document.querySelectorAll("#sc-rows-list dt")].filter(e => e.textContent === "choice").map(e => e.nextElementSibling.textContent).join("/")})`
	// The poll starter draws one edge, from Poll to Votes. The result is the
	// viewport center of each block.
	exprBlocks = `() => { const s = window.__schematic, e = s.edges[0], at = id => { const b = s.blocks.find(b => b.id === id); return b ? [Math.round(s.canvas.x + (b.x + b.w / 2 - s.cameraBounds.x) * s.camera.zoom), Math.round(s.canvas.y + (b.y + b.h / 2 - s.cameraBounds.y) * s.camera.zoom)] : [0, 0] }; return e ? {Poll: at(e.from), Votes: at(e.to)} : {} }`
)

type panelState struct {
	Apps, Draft, Prod, Inspector bool
	Title                        string
}

type pollState struct{ Host, Path, Question, Votes string }

func draftPoll(question, votes string) pollState {
	return pollState{"preview.localhost", "/draft/poll/vote", question, votes}
}

func livePoll(question, votes string) pollState {
	return pollState{"live.localhost", "/prod/poll/vote", question, votes}
}

// differs names the first part that is not as wanted, without its value.
func (p pollState) differs(want pollState) string {
	switch {
	case p.Host != want.Host || p.Path != want.Path:
		return "address"
	case p.Question != want.Question:
		return "question"
	case p.Votes != want.Votes:
		return "votes"
	}
	return ""
}

// until repeats check until it holds. An error can be a page that is still
// loading, so only the step's deadline ends the wait.
func until(ctx context.Context, what string, check func() (bool, error)) error {
	tick := time.NewTicker(pollEvery)
	defer tick.Stop()
	for {
		if ok, err := check(); err == nil && ok {
			return nil
		}
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.Canceled) {
				return errors.New("interrupted while waiting for " + what)
			}
			return errors.New("timed out waiting for " + what)
		case <-tick.C:
		}
	}
}

func read[T any](ctx context.Context, p page, expr string) (T, error) {
	var v T
	out, err := p.eval(ctx, expr)
	if err != nil {
		return v, err
	}
	if json.Unmarshal([]byte(out), &v) != nil {
		return v, errors.New("the browser returned an unexpected value")
	}
	return v, nil
}

func waitTrue(ctx context.Context, p page, what, expr string) error {
	return until(ctx, what, func() (bool, error) { return read[bool](ctx, p, expr) })
}

func all(ctx context.Context, p page, actions ...[]string) error {
	for _, a := range actions {
		if err := p.do(ctx, a...); err != nil {
			return err
		}
	}
	return nil
}

// expectPoll waits until the current page shows want.
func expectPoll(ctx context.Context, p page, want pollState) error {
	part := "page"
	err := until(ctx, "the poll", func() (bool, error) {
		got, err := read[pollState](ctx, p, exprPoll)
		if err != nil {
			return false, err
		}
		part = got.differs(want)
		return part == "", nil
	})
	if err != nil {
		return fmt.Errorf("%w: unexpected %s", err, part)
	}
	return nil
}

// visit opens Apps → Preview or Live in a new tab, runs fn there, closes the
// tab and returns to the editor in tab 0.
func visit(ctx context.Context, p page, env string, fn func() error) error {
	err := until(ctx, "the "+env+" link in Apps", func() (bool, error) {
		st, err := read[panelState](ctx, p, exprPanel)
		if err != nil {
			return false, err
		}
		if !st.Apps {
			return false, p.do(ctx, "click", "#sc-apps-toggle")
		}
		return env == "draft" && st.Draft || env == "prod" && st.Prod, nil
	})
	if err != nil {
		return err
	}
	if err := p.do(ctx, "click", `#sc-apps a[href$="/`+env+`/poll/vote"]`); err != nil {
		return err
	}
	if err := until(ctx, "the new tab", func() (bool, error) { return true, p.do(ctx, "tab-select", "1") }); err != nil {
		return err
	}
	if err := fn(); err != nil {
		return err
	}
	return all(ctx, p, []string{"tab-close", "1"}, []string{"tab-select", "0"})
}

// selectBlock clicks a block on the canvas until its inspector opens.
func selectBlock(ctx context.Context, p page, name string) error {
	return until(ctx, "the "+name+" block", func() (bool, error) {
		st, err := read[panelState](ctx, p, exprPanel)
		if err != nil {
			return false, err
		}
		if st.Inspector && st.Title == name {
			return true, nil
		}
		// An open panel can cover the block.
		if st.Apps {
			return false, p.do(ctx, "click", "#sc-apps-close")
		}
		if st.Inspector {
			return false, p.do(ctx, "click", "#sc-inspector-close")
		}
		at, err := read[map[string][2]int](ctx, p, exprBlocks)
		if err != nil || at[name] == [2]int{} {
			return false, err
		}
		return false, all(ctx, p,
			[]string{"mousemove", fmt.Sprint(at[name][0]), fmt.Sprint(at[name][1])},
			[]string{"mousedown"}, []string{"mouseup"})
	})
}

func saveQuestion(ctx context.Context, p page, question string) error {
	if err := selectBlock(ctx, p, "Poll"); err != nil {
		return err
	}
	if err := all(ctx, p, []string{"fill", "#sc-page-text", question}, []string{"click", "#sc-page-save"}); err != nil {
		return err
	}
	return waitTrue(ctx, p, "the draft to apply", exprSaved)
}

func publish(ctx context.Context, p page, version int) error {
	if err := p.do(ctx, "click", "#sc-promote"); err != nil {
		return err
	}
	if err := waitTrue(ctx, p, "the publish review", exprReview); err != nil {
		return err
	}
	if err := p.do(ctx, "click", "#sc-promote-confirm"); err != nil {
		return err
	}
	return until(ctx, fmt.Sprintf("Live v%d", version), func() (bool, error) {
		chip, err := read[string](ctx, p, exprPublished)
		return chip == fmt.Sprintf("Live · v%d", version), err
	})
}

func liveRows(ctx context.Context, p page) error {
	if err := selectBlock(ctx, p, "Votes"); err != nil {
		return err
	}
	if err := all(ctx, p, []string{"select", "#sc-rows-env", "prod"},
		[]string{"select", "#sc-rows-table", "ballots"}, []string{"click", "#sc-rows-view"}); err != nil {
		return err
	}
	return until(ctx, "one Live row with choice no", func() (bool, error) {
		rows, err := read[struct{ Status, Choices string }](ctx, p, exprRows)
		return strings.HasSuffix(rows.Status, "Rows: 1") && rows.Choices == "no", err
	})
}

// journey follows steps 1 to 5 of "Publish a poll and check the votes".
func journey(ctx context.Context, r reporter, p page) error {
	steps := []struct {
		name string
		fn   func(context.Context) error
	}{
		{"create the poll", func(ctx context.Context) error {
			return all(ctx, p, []string{"select", "#sc-starter", "poll"},
				[]string{"fill", "#sc-question", firstQuestion}, []string{"click", "#sc-create-poll"})
		}},
		{"vote Yes in Preview", func(ctx context.Context) error {
			return visit(ctx, p, "draft", func() error {
				return castVote(ctx, p, "yes", draftPoll(firstQuestion, "0/0"), draftPoll(firstQuestion, "1/0"))
			})
		}},
		{"save the second question", func(ctx context.Context) error { return saveQuestion(ctx, p, secondQuestion) }},
		{"Preview keeps the Yes vote", func(ctx context.Context) error {
			return visit(ctx, p, "draft", func() error { return expectPoll(ctx, p, draftPoll(secondQuestion, "1/0")) })
		}},
		{"publish 1", func(ctx context.Context) error { return publish(ctx, p, 1) }},
		{"Live starts empty, vote No", func(ctx context.Context) error {
			return visit(ctx, p, "prod", func() error {
				return castVote(ctx, p, "no", livePoll(secondQuestion, "0/0"), livePoll(secondQuestion, "0/1"))
			})
		}},
		{"Votes shows one Live No row", func(ctx context.Context) error { return liveRows(ctx, p) }},
		{"save the third question", func(ctx context.Context) error { return saveQuestion(ctx, p, thirdQuestion) }},
		{"Preview shows the third question", func(ctx context.Context) error {
			return visit(ctx, p, "draft", func() error { return expectPoll(ctx, p, draftPoll(thirdQuestion, "1/0")) })
		}},
		{"Live is unchanged before publishing", func(ctx context.Context) error {
			return visit(ctx, p, "prod", func() error { return expectPoll(ctx, p, livePoll(secondQuestion, "0/1")) })
		}},
		{"publish 2", func(ctx context.Context) error { return publish(ctx, p, 2) }},
		{"Live has the third question and the No vote", func(ctx context.Context) error {
			return visit(ctx, p, "prod", func() error {
				want := livePoll(thirdQuestion, "0/1")
				if err := expectPoll(ctx, p, want); err != nil {
					return err
				}
				if err := p.do(ctx, "reload"); err != nil {
					return err
				}
				return expectPoll(ctx, p, want)
			})
		}},
	}
	for _, s := range steps {
		if err := r.step(ctx, s.name, stepTimeout, s.fn); err != nil {
			return err
		}
	}
	return nil
}

func castVote(ctx context.Context, p page, choice string, before, after pollState) error {
	if err := expectPoll(ctx, p, before); err != nil {
		return err
	}
	if err := p.do(ctx, "click", `form[action="`+choice+`"] button`); err != nil {
		return err
	}
	return expectPoll(ctx, p, after)
}
