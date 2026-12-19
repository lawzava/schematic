package openai_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/lawzava/schematic/llm"
)

// A refusal is never an empty successful answer.
func TestRefusalIsReported(t *testing.T) {
	cases := map[string][]string{
		"streamed deltas": {
			`{"type":"response.refusal.delta","sequence_number":1,"item_id":"m","output_index":0,"content_index":0,"delta":"I can't "}`,
			`{"type":"response.refusal.delta","sequence_number":2,"item_id":"m","output_index":0,"content_index":0,"delta":"help."}`,
			`{"type":"response.refusal.done","sequence_number":3,"item_id":"m","output_index":0,"content_index":0,"refusal":"I can't help."}`,
			completed(`"output":[{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"refusal","refusal":"I can't help."}]}],`),
		},
		"final object only": {
			completed(`"output":[{"type":"message","id":"m","role":"assistant","status":"completed","content":[{"type":"refusal","refusal":"I can't help."}]}],`),
		},
	}
	for name, events := range cases {
		t.Run(name, func(t *testing.T) {
			_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) { sse(w, events...) })
			var deltas string
			res, err := newProvider(t, srv.URL).Turn(context.Background(), llm.Request{Model: "m"}, func(d llm.Delta) { deltas += d.Text })
			if err != nil {
				t.Fatal(err)
			}
			if res.Stop != llm.StopRefusal || res.Text != "I can't help." || len(res.ToolCalls) != 0 {
				t.Fatalf("result = %+v", res)
			}
			if name == "streamed deltas" && deltas != "I can't help." {
				t.Fatalf("deltas = %q", deltas)
			}
		})
	}
}
