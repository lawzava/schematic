package main

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile/loop"
	"github.com/lawzava/schematic/reconcile/promote"
	"github.com/lawzava/schematic/runtime/code"
	"github.com/lawzava/schematic/runtime/logic"
)

// promoteBuildTimeout bounds the code builds of one promote plan.
const promoteBuildTimeout = 2 * time.Minute

// codeBuilds is the code build state of each logic block of the published
// draft model, for the draft loop (issue #126).
func (d *draft) codeBuilds() []loop.Build { return buildsOf(d.logic.CodeStatuses()) }

// buildsOf turns code statuses (ordered by block) into block build states: a
// block reads pending while a step builds, or waits to be built again after a
// failure of the server (with the step's note), and failed when a step does
// not build (final until the model changes) or could not be built in the
// retry budget (worded as the server's failure, not the code's).
func buildsOf(list []logic.CodeStatus) []loop.Build {
	var out []loop.Build
	var building, failed []string
	note := ""
	flush := func(block string) {
		switch {
		case len(failed) > 0:
			out = append(out, loop.Build{Block: block, State: loop.Failed, Message: strings.Join(failed, "\n")})
		case len(building) > 0:
			msg := buildingText(building)
			if note != "" {
				msg += " " + note
			}
			out = append(out, loop.Build{Block: block, State: loop.Pending, Message: msg})
		}
		building, failed, note = nil, nil, ""
	}
	for i, st := range list {
		switch st.State {
		case logic.CodeBuilding:
			building = append(building, cmp.Or(st.Slug, st.Node))
			note = cmp.Or(note, st.Note)
		case logic.CodeFailed:
			failed = append(failed, codeFailure(st, "This is not an error in the code: change anything in the draft to build it again."))
		}
		if i == len(list)-1 || list[i+1].Block != st.Block {
			flush(st.Block)
		}
	}
	return out
}

func buildingText(steps []string) string {
	if len(steps) == 1 {
		return "Building step " + steps[0] + "."
	}
	return "Building steps " + strings.Join(steps, ", ") + "."
}

// codeFailure words a failed code step. An error of the source (class build)
// names lines of the step's source (node.go); any other failure is the
// server's, and retry says what to do about it. Neither names a host path:
// the engine and the executor only report safe messages.
func codeFailure(st logic.CodeStatus, retry string) string {
	step := cmp.Or(st.Slug, st.Node)
	if st.Class == code.ClassBuild {
		return fmt.Sprintf("Step %s does not build: %s", step, st.Error)
	}
	return fmt.Sprintf("Step %s could not be built right now (%s). %s", step, st.Error, retry)
}

// codeProblems builds every code step of a graph that promote is about to
// apply to prod, and words each failure as a plan problem: prod never gets a
// code step that does not build (issue #126). A failure of the server is a
// temporary problem. The draft built the same sources already, so this is a
// module cache hit unless the source changed.
func codeProblems(eng *code.Engine) func(ctx context.Context, g compile.ResourceGraph) []promote.Problem {
	return func(ctx context.Context, g compile.ResourceGraph) []promote.Problem {
		m, err := logic.ParseGraph(g)
		if err != nil {
			return []promote.Problem{{Message: "Cannot read the logic of the draft: " + err.Error()}}
		}
		ctx, cancel := context.WithTimeout(ctx, promoteBuildTimeout)
		defer cancel()
		var out []promote.Problem
		for _, st := range logic.BuildCode(ctx, eng, m) {
			if st.State == logic.CodeFailed {
				name := st.Block
				if b := m.Logics[st.Block]; b != nil && b.Slug != "" {
					name = b.Slug
				}
				out = append(out, promote.Problem{
					Block: st.Block, Message: fmt.Sprintf("Block %q: %s", name, codeFailure(st, "Try again.")),
					Temporary: st.Class != code.ClassBuild,
				})
			}
		}
		return out
	}
}
