package uploadmodel

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/lawzava/schematic/ui/form"
)

const id = "3f2a1b2c9d0e4f5a6b7c8d9e0f1a2b3c4d5e6f708192a3b4c5d6e7f8091a2b3c"

// Issue #64, lead decision: the upload is offered for every source; the line
// next to it says what the source is now and that an upload replaces it.
func TestCurrentAndStatus(t *testing.T) {
	for _, tc := range []struct {
		config, current, status string
	}{
		{`{}`, "", "No zip yet. Upload one to serve it in the draft."},
		{``, "", "No zip yet. Upload one to serve it in the draft."},
		{`{"source":null}`, "", "No zip yet. Upload one to serve it in the draft."},
		{`{"mode":"opaque","source":{"type":"zip","upload":"` + id + `"}}`, id, "Current zip: 3f2a1b2c9d0e."},
		{`{"source":{"type":"zip"}}`, "", "No zip yet. Upload one to serve it in the draft."},
		{`{"source":{"type":"git","repo":"https://example.test/r","ref":"main","dir":"dist"}}`, "", "The source is a git repository. Uploading a zip replaces it."},
		{`{"source":{"type":"release","url":"https://example.test/a.zip"}}`, "", "The source is a release download. Uploading a zip replaces it."},
		{`{"source":"junk"}`, "", "Uploading a zip replaces the source."},
	} {
		cfg := json.RawMessage(tc.config)
		if got := CurrentZip(cfg); got != tc.current {
			t.Errorf("CurrentZip(%s) = %q, want %q", tc.config, got, tc.current)
		}
		if got := Status(cfg); got != tc.status {
			t.Errorf("Status(%s) = %q, want %q", tc.config, got, tc.status)
		}
	}
}

const (
	gitCfg  = `{"source":{"type":"git","repo":"https://example.test/r","ref":"main","dir":"dist"}}`
	zipCfg  = `{"source":{"type":"zip","upload":"` + id + `"}}`
	userCfg = `{"source":{"type":"release","url":"https://example.test/b.zip"}}`
)

// Review F2, local intervening edit: input typed or committed in the source
// field after the upload began is newer than the upload and wins; input from
// before the upload yields to it.
func TestSettleLocalEdit(t *testing.T) {
	begin := Begin(json.RawMessage(gitCfg), "", false, 4)
	for _, tc := range []struct {
		name string
		now  Field
		want Outcome
	}{
		{"nothing meanwhile", Field{LastEdit: 4}, Send},
		{"typed meanwhile", Field{Typed: `{"type":"zip"`, HasTyped: true, LastEdit: 4}, Keep},
		{"committed meanwhile", Field{LastEdit: 5}, Keep},
		{"committed and typed again", Field{Typed: "x", HasTyped: true, LastEdit: 7}, Keep},
	} {
		if got := Settle(begin, tc.now); got != tc.want {
			t.Errorf("%s: Settle = %v, want %v", tc.name, got, tc.want)
		}
	}
	// Typed before the upload began and left as it was: the upload replaces it.
	typed := Begin(json.RawMessage(gitCfg), "draft text", true, 4)
	if got := Settle(typed, Field{Typed: "draft text", HasTyped: true, LastEdit: 4}); got != Send {
		t.Errorf("older typed text: Settle = %v, want Send", got)
	}
	if got := Settle(typed, Field{Typed: "draft text, more", HasTyped: true, LastEdit: 4}); got != Keep {
		t.Errorf("typed text changed meanwhile: Settle = %v, want Keep", got)
	}
}

// Review F2, remote intervening edit: the edit an upload sends starts from
// the source at upload start, so the inspector's held-edit check (cur != start
// when it is released) holds it and asks instead of overwriting.
func TestChangedRemoteEdit(t *testing.T) {
	begin := Begin(json.RawMessage(gitCfg), "", false, 0)
	if Changed(begin, json.RawMessage(gitCfg)) {
		t.Fatal("unchanged source reported as changed")
	}
	if !Changed(begin, json.RawMessage(userCfg)) {
		t.Fatal("another tab's source change not detected")
	}
	if !Changed(begin, json.RawMessage(`{"source":{"type":"git","repo":"https://example.test/r","ref":"next","dir":"dist"}}`)) {
		t.Fatal("a changed ref inside the source not detected")
	}
	if !Changed(begin, json.RawMessage(`{}`)) {
		t.Fatal("a removed source not detected")
	}
	// A remote change still goes through Settle as Send: the queue asks.
	if got := Settle(begin, Field{}); got != Send {
		t.Fatalf("Settle = %v", got)
	}
	// After the upload's own write the source names the zip; the start of a
	// later upload is that.
	if Changed(Begin(json.RawMessage(zipCfg), "", false, 0), json.RawMessage(zipCfg)) {
		t.Fatal("own write reported as changed")
	}
}

// Review F3: an upload in flight is tracked apart from the inspector's
// per-block state, so evicting that state (after 32 other blocks) neither
// allows a second upload nor lets the older completion win.
func TestTrackerSurvivesEvictionAndReselection(t *testing.T) {
	var tr Tracker
	recent := form.Recents{Max: 2}
	states := map[string]bool{}
	evict := func() { // what the inspector's evict does, with its busy guard
		for _, b := range recent.Excess() {
			if !tr.Busy(b) {
				delete(states, b)
				recent.Drop(b)
			}
		}
	}
	recent.Touch("a")
	states["a"] = true
	first, ok := tr.Start("a")
	if !ok {
		t.Fatal("first upload refused")
	}
	for _, b := range []string{"b", "c", "d", "e"} {
		recent.Touch(b)
		states[b] = true
		evict()
	}
	if !states["a"] {
		t.Fatal("the state of a block with an upload in flight was evicted")
	}
	recent.Touch("a") // reselected
	if _, ok := tr.Start("a"); ok {
		t.Fatal("a second upload started while the first is in flight")
	}
	if !tr.Finish("a", first) {
		t.Fatal("the current upload's completion was ignored")
	}
	if tr.Busy("a") {
		t.Fatal("still busy after finishing")
	}
	second, _ := tr.Start("a")
	if tr.Finish("a", first) {
		t.Fatal("a superseded completion was accepted")
	}
	if !tr.Finish("a", second) || second == first {
		t.Fatalf("generations %d then %d", first, second)
	}
	// A completion for a block whose upload was never tracked (state lost)
	// is ignored.
	if tr.Finish("zz", 99) {
		t.Fatal("unknown completion accepted")
	}
}

// The source an upload sets is exactly the zip source the static adapter
// accepts.
func TestSource(t *testing.T) {
	var got map[string]string
	if err := json.Unmarshal(Source(id), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["type"] != "zip" || got["upload"] != id {
		t.Fatalf("Source = %v", got)
	}
}

func TestParseAnswer(t *testing.T) {
	a, err := ParseAnswer(201, `{"id":"`+id+`","size":1234}`)
	if err != nil || a.ID != id || a.Size != 1234 {
		t.Fatalf("201 = %+v %v", a, err)
	}
	if a, err := ParseAnswer(200, `{"id":"`+id+`","size":9}`); err != nil || a.ID != id {
		t.Fatalf("200 = %+v %v", a, err)
	}
	for _, tc := range []struct {
		status int
		body   string
		want   string
	}{
		{413, `{"code":"too_large","error":"the zip is larger than the upload limit of 64 MB"}`, "The zip is larger than the upload limit of 64 MB."},
		{415, `{"code":"not_zip","error":"the upload is not a zip archive"}`, "That file is not a zip archive."},
		{422, `{"code":"zip_limits","error":"the zip has too many files or too much file metadata to deploy"}`, "The zip has too many files or too much file metadata to deploy."},
		{0, ``, "The upload did not reach the server. Check the connection and try again."},
		{500, `{"code":"upload_failed","error":"cannot store the upload"}`, "The server could not store the upload (cannot store the upload)."},
		{502, `<html>bad gateway</html>`, "The server could not store the upload (HTTP 502)."},
		{201, `{"id":"../etc","size":1}`, "The server answered without an artifact ID."},
	} {
		_, err := ParseAnswer(tc.status, tc.body)
		if err == nil || err.Error() != tc.want {
			t.Errorf("ParseAnswer(%d, %s) = %v, want %q", tc.status, tc.body, err, tc.want)
		}
	}
}

// The line after an upload follows its edit: on its way, held, landed, or
// replaced since by another change (then it says what the source is now).
func TestLine(t *testing.T) {
	a := Answer{ID: id, Size: 1536}
	for _, tc := range []struct {
		name   string
		config string
		edit   EditState
		want   string
	}{
		{"on its way", gitCfg, EditPending, Uploaded(a, false)},
		{"held", userCfg, EditHeld, Held(a)},
		{"landed", zipCfg, EditNone, Uploaded(a, true)},
		{"replaced since", userCfg, EditNone, Status(json.RawMessage(userCfg))},
	} {
		if got := Line(a, json.RawMessage(tc.config), tc.edit); got != tc.want {
			t.Errorf("%s: Line = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestWording(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 812: "812 B", 1536: "1.5 KB", 5 << 20: "5.0 MB", 64<<20 - 1: "64.0 MB"} {
		if got := Size(n); got != want {
			t.Errorf("Size(%d) = %q, want %q", n, got, want)
		}
	}
	if got := Short(id); got != "3f2a1b2c9d0e" {
		t.Errorf("Short = %q", got)
	}
	if got := Uploading("site.zip", 1536); got != "Uploading site.zip (1.5 KB)..." {
		t.Errorf("Uploading = %q", got)
	}
	if got := Uploaded(Answer{ID: id, Size: 1536}, false); got != "Uploaded 3f2a1b2c9d0e (1.5 KB). Setting the source..." {
		t.Errorf("Uploaded = %q", got)
	}
	if got := Uploaded(Answer{ID: id, Size: 1536}, true); got != "Uploaded 3f2a1b2c9d0e (1.5 KB). The source names it." {
		t.Errorf("Uploaded named = %q", got)
	}
	if got := Held(Answer{ID: id, Size: 1536}); got != "Uploaded 3f2a1b2c9d0e (1.5 KB). The source changed while it uploaded: apply or discard it below." {
		t.Errorf("Held = %q", got)
	}
	if got := NotUsed(Answer{ID: id, Size: 1536}); !strings.Contains(got, "3f2a1b2c9d0e") || !strings.Contains(got, "Not used") {
		t.Errorf("NotUsed = %q", got)
	}
}
