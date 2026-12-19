package logic

import (
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHTTPFormKeepsRawBody(t *testing.T) {
	e := &Executor{cfg: Config{MaxBody: 1 << 20}}
	for raw, want := range map[string]string{
		"name=a%2Bb+c": "a+b c", "name=a&name=b": "", "name=a&bad=%": "", "name=a&x=%ff": "",
		"name=a&=blank": "", "name=a&%6eame=b": "", "name=" + strings.Repeat("x", 64<<10): "",
	} {
		r := httptest.NewRequest("POST", "/?name=query", strings.NewReader(raw))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
		p, _, msg := e.httpPayload(httptest.NewRecorder(), r)
		form, ok := p["form"].(map[string]any)
		if !ok || msg != "" || p["body"] != raw || (want == "" && len(form) != 0) || (want != "" && form["name"] != want) {
			t.Errorf("%.60q: form %.60v, error %s", raw, form, msg)
		}
	}
}
