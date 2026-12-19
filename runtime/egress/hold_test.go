package egress_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/lawzava/schematic/runtime/capture"
	"github.com/lawzava/schematic/runtime/egress"
)

// A held request is recorded and never sent, even to an allowlisted host: an
// integration that lacks its credential must not reach a real endpoint
// without it (M4.6).
func TestHeldRequestIsCapturedEvenOnTheAllowlist(t *testing.T) {
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	e, store := newEgress(t, egress.Config{AllowHosts: []string{u.Host}, Transport: http.DefaultTransport})
	res, err := e.Do(context.Background(), "draft", egress.Request{Method: "GET", URL: srv.URL + "/x", Hold: true})
	if err != nil || !res.Captured {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if hits != 0 {
		t.Fatalf("the server saw %d requests", hits)
	}
	if got := list(t, store, capture.KindRequest); len(got) != 1 {
		t.Fatalf("captured = %d", len(got))
	}
}

func TestSensitiveNamesAreTheOnesRedactionHides(t *testing.T) {
	for _, n := range []string{"Authorization", "X-Api-Key", "x-auth-token", "Cookie", "apikey", "secret"} {
		if !egress.Sensitive(n) {
			t.Errorf("%q is not sensitive", n)
		}
	}
	for _, n := range []string{"Content-Type", "Accept", "X-Request-Id"} {
		if egress.Sensitive(n) {
			t.Errorf("%q is sensitive", n)
		}
	}
}
