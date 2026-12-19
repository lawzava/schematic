package planmodel

import (
	"reflect"
	"strings"
	"testing"
)

// Issue #117: the waiting chip is short, so the top bar keeps one row at
// 1280 px; the tooltip and accessible name carry the whole text.
func TestChipWaitingIsShortWithTheFullTitle(t *testing.T) {
	st := mustParse(t, waitingJSON)
	if got := ChipText(st); got != "Draft · confirm" {
		t.Fatalf("chip = %q", got)
	}
	if got := ChipTitle(st); got != "Draft · confirm changes: destructive steps wait for your confirmation." {
		t.Fatalf("title = %q", got)
	}
}

// Issue #117: the chip opens a panel listing every block that is not simply
// applied, with what it waits for or what failed.
func TestPanelListsBlocksThatAreNotApplied(t *testing.T) {
	st := mustParse(t, `{"seq":3,"state":"incomplete","blocks":[
	 {"id":"d","state":"incomplete","message":"Table \"customers\" needs a column."},
	 {"id":"x","state":"failed","message":"disk full"},
	 {"id":"w","state":"waiting","steps":[{"key":"w/t","action":"drop_table","description":"Drop table t (2 rows)"}]},
	 {"id":"g","state":"applied"}]}`)
	name := func(id string) string { return map[string]string{"d": "store", "x": "web"}[id] }
	v := Panel(st, name)
	want := []Line{
		{Block: "d", State: Incomplete, Text: `store: Incomplete: Table "customers" needs a column.`},
		{Block: "x", State: Failed, Text: "web: Failed: disk full"},
		{Block: "w", State: Waiting, Text: "w: Waiting for confirmation: Drop table t (2 rows)"},
	}
	if !reflect.DeepEqual(v.Lines, want) || v.Empty != "" {
		t.Fatalf("panel = %+v", v)
	}
	ok := Panel(mustParse(t, `{"state":"applied","blocks":[{"id":"g","state":"applied"}]}`), name)
	if len(ok.Lines) != 0 || ok.Empty != "Everything in the draft is applied." {
		t.Fatalf("applied panel = %+v", ok)
	}
	// A draft-wide failure without a block still says what failed.
	whole := Panel(mustParse(t, `{"state":"failed","message":"Cannot plan the draft.","blocks":[]}`), name)
	if len(whole.Lines) != 1 || whole.Lines[0].Block != "" || whole.Lines[0].Text != "Failed: Cannot plan the draft." {
		t.Fatalf("draft failure panel = %+v", whole)
	}
	busy := Panel(mustParse(t, `{"state":"applying","blocks":[]}`), name)
	if len(busy.Lines) != 0 || !strings.HasPrefix(busy.Empty, "The draft is applying") {
		t.Fatalf("applying panel = %+v", busy)
	}
}

// Issue #117: the final action of the destructive dialog says what it does.
func TestDialogConfirmLabelSaysWhatItDrops(t *testing.T) {
	var d Dialog
	two := mustParse(t, `{"state":"waiting","planId":"p","blocks":[
	 {"id":"a","state":"waiting","steps":[{"key":"a/t1","action":"drop_table","description":"Drop table t1"},{"key":"a/t2","action":"drop_table","description":"Drop table t2"}]}]}`)
	if got := d.View(two, nil).ConfirmLabel; got != "Drop 2 tables" {
		t.Fatalf("label = %q", got)
	}
	if got := d.View(mustParse(t, waitingJSON), nil).ConfirmLabel; got != "Drop 1 table" {
		t.Fatalf("label = %q", got)
	}
	mixed := mustParse(t, `{"state":"waiting","planId":"p","blocks":[
	 {"id":"a","state":"waiting","steps":[{"key":"a/t1","action":"drop_table","description":"x"},{"key":"a/t2","action":"rebuild_table","description":"y"}]}]}`)
	if got := d.View(mixed, nil).ConfirmLabel; got != "Apply 2 destructive changes" {
		t.Fatalf("label = %q", got)
	}
}

// Issue #117: a removed block is no longer on the canvas; the dialog heads its
// steps with the name the server kept, not the raw ID.
func TestDialogNamesARemovedBlockFromTheStatus(t *testing.T) {
	var d Dialog
	st := mustParse(t, `{"state":"waiting","planId":"p","blocks":[
	 {"id":"01ABC","name":"store","state":"waiting","steps":[{"key":"01ABC/t","action":"drop_table","description":"Drop table t (0 rows)"}]}]}`)
	v := d.View(st, func(string) string { return "" })
	if len(v.Groups) != 1 || v.Groups[0].Title != "store" {
		t.Fatalf("groups = %+v", v.Groups)
	}
	if v := d.View(st, func(string) string { return "Store" }); v.Groups[0].Title != "Store" {
		t.Fatalf("the canvas name does not win: %+v", v.Groups)
	}
}

// Review of #117 (F1): confirming applies the whole paused pass. When it holds
// more than the destructive steps, the button says so and the dialog lists the
// other steps with their safety: a table drop next to a frontend's removal.
func TestDialogShowsEveryStepConfirmApplies(t *testing.T) {
	var d Dialog
	st := mustParse(t, `{"state":"waiting","planId":"p","blocks":[
	 {"id":"d","name":"store","state":"waiting","steps":[
	  {"key":"d/t1","action":"drop_table","safety":"destructive","description":"Drop table customers (0 rows)"},
	  {"key":"d/t2","action":"drop_table","safety":"destructive","description":"Drop table orders (0 rows)"}]},
	 {"id":"w","name":"web","state":"pending","steps":[{"key":"w/site","action":"remove","safety":"disruptive","description":"Remove the site files; the site stops being served"}]},
	 {"id":"m","name":"mail","state":"applied"}]}`)
	v := d.View(st, nil)
	if v.ConfirmLabel != "Apply plan and drop 2 tables" {
		t.Fatalf("label = %q", v.ConfirmLabel)
	}
	want := []Group{
		{Block: "d", Title: "store", Steps: []string{"Drop table customers (0 rows)", "Drop table orders (0 rows)"}},
		{Block: "w", Title: "web", Steps: []string{"Disruptive: Remove the site files; the site stops being served"}},
	}
	if !reflect.DeepEqual(v.Groups, want) {
		t.Fatalf("groups = %+v", v.Groups)
	}
	// A status from a server before the safety field: every step is destructive.
	if got := d.View(mustParse(t, waitingJSON), nil).ConfirmLabel; got != "Drop 1 table" {
		t.Fatalf("label without safety = %q", got)
	}
	mixed := mustParse(t, `{"state":"waiting","planId":"p","blocks":[
	 {"id":"a","state":"waiting","steps":[{"key":"a/t","action":"drop_table","safety":"destructive","description":"x"},{"key":"a/u","action":"rebuild_table","safety":"destructive","description":"y"},{"key":"a/v","action":"create_table","safety":"safe","description":"Create application table"}]}]}`)
	if v := d.View(mixed, nil); v.ConfirmLabel != "Apply plan with 2 destructive changes" || v.Groups[0].Steps[2] != "Safe: Create application table" {
		t.Fatalf("mixed = %+v", v)
	}
}
