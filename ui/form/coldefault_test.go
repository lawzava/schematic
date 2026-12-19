package form

import (
	"encoding/json"
	"testing"
)

// Issue #126 item 4: the inspector sends a column default as the server
// stores it, so typing O'Brien and then editing again is not "changed
// elsewhere".
func TestColumnDefaultSentAsStored(t *testing.T) {
	cfg := json.RawMessage(`{"tables":[{"id":"t","name":"people","columns":[{"id":"a","name":"status","type":"text"},{"id":"b","name":"age","type":"integer"},{"id":"c","name":"on","type":"boolean"}]}],"profileFields":[{"id":"p","name":"x","type":"text"}]}`)
	f := &Field{Kind: String}
	for _, tc := range []struct{ path, typed, want string }{
		{"/tables/0/columns/0/default", "unknown", `"'unknown'"`},
		{"/tables/0/columns/0/default", "O'Brien", `"'O''Brien'"`},
		{"/tables/0/columns/0/default", "'kept'", `"'kept'"`},
		{"/tables/0/columns/0/default", "NULL", `"NULL"`},
		{"/tables/0/columns/1/default", " 5 ", `"5"`},
		{"/tables/0/columns/1/default", "five", `"five"`}, // the server refuses it, with its reason
		{"/tables/0/columns/2/default", "true", `true`},
		{"/profileFields/0/default", "unknown", `"unknown"`}, // not a data column
		{"/tables/0/name", "unknown", `"unknown"`},
	} {
		val, _, err := Coerce(f, tc.typed)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(ColumnDefault(cfg, tc.path, val)); got != tc.want {
			t.Errorf("%s %q = %s, want %s", tc.path, tc.typed, got, tc.want)
		}
	}
}

// Screenshot judge, issue #126: a default the column cannot take is refused
// next to the Default field before anything is sent, in the inline field and
// in the add form, with the reason the server would give.
func TestDefaultProblemShownAtTheField(t *testing.T) {
	cfg := json.RawMessage(`{"tables":[{"id":"t","name":"people","columns":[{"id":"a","name":"status","type":"text"},{"id":"b","name":"age","type":"integer"},{"id":"c","name":"on","type":"boolean"}]}],"profileFields":[{"id":"p","name":"x","type":"integer"}]}`)
	f := &Field{Kind: String}
	for _, tc := range []struct{ path, typed, want string }{
		{"/tables/0/columns/1/default", "five", "Not saved: the default must be a number, for example 0, or NULL."},
		{"/tables/0/columns/2/default", "yes", "Not saved: the default must be true, false or NULL."},
		{"/tables/0/columns/1/default", "5", ""},
		{"/tables/0/columns/0/default", "x'); DROP TABLE t;--", ""},
		{"/profileFields/0/default", "five", ""}, // not a data column: the server decides
	} {
		val, _, _ := Coerce(f, tc.typed)
		if got := DefaultProblem(cfg, tc.path, val); got != tc.want {
			t.Errorf("%s %q = %q, want %q", tc.path, tc.typed, got, tc.want)
		}
	}
	// The add form: the new item's own type decides, for a columns list only.
	val, _, _ := Coerce(f, "five")
	if got := NewColumnDefaultProblem("/tables/0/columns", json.RawMessage(`{"id":"n","name":"age","type":"integer","default":"five"}`)); got != "Not saved: the default must be a number, for example 0, or NULL." {
		t.Errorf("add form: %q", got)
	}
	if got := NewColumnDefaultProblem("/profileFields", json.RawMessage(`{"id":"n","name":"age","type":"integer","default":`+string(val)+`}`)); got != "" {
		t.Errorf("profile field add form: %q", got)
	}
	if got := NewColumnDefaultProblem("/tables/0/columns", json.RawMessage(`{"id":"n","name":"age","type":"integer"}`)); got != "" {
		t.Errorf("no default: %q", got)
	}
}
