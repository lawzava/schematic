package schematic

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

type in struct{ N int }

func TestServeEnvelope(t *testing.T) {
	cases := []struct {
		name, input, want string
		run               func(Ctx, in) (int, error)
	}{
		{"result", `{"N":4}`, `{"ok":true,"result":8}`, func(_ Ctx, v in) (int, error) { return v.N * 2, nil }},
		{"empty input is the zero value", ``, `{"ok":true,"result":0}`, func(_ Ctx, v in) (int, error) { return v.N, nil }},
		{"error", `{}`, `{"ok":false,"error":"boom"}`, func(Ctx, in) (int, error) { return 0, errors.New("boom") }},
		{"bad input", `{"N":"x"}`, `{"ok":false,"error":"the input does not fit the type of Run's second argument: json: cannot unmarshal string into Go struct field in.N of type int"}`, func(Ctx, in) (int, error) { return 0, nil }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			if code := serve(strings.NewReader(c.input), &out, c.run); code != 0 {
				t.Fatalf("exit code %d", code)
			}
			if out.String() != c.want {
				t.Fatalf("got  %s\nwant %s", out.String(), c.want)
			}
		})
	}
}

func TestHostCallsOutsideThePlatform(t *testing.T) {
	if _, err := (Ctx{}).Data("list", "t", nil); !errors.Is(err, ErrNoHost) {
		t.Fatalf("Data: %v", err)
	}
	if _, err := (Ctx{}).Call("b", "go", nil); !errors.Is(err, ErrNoHost) {
		t.Fatalf("Call: %v", err)
	}
	if _, err := (Ctx{}).Send("mail", nil); !errors.Is(err, ErrNoHost) {
		t.Fatalf("Send: %v", err)
	}
	if _, err := (Ctx{}).Request("api", nil); !errors.Is(err, ErrNoHost) {
		t.Fatalf("Request: %v", err)
	}
}
