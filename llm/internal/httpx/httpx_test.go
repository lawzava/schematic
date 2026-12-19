package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/internal/httpx"
)

// Go's client parses Location before CheckRedirect; a malformed one would put
// the Location (and any token in it) into the url.Error.
func TestMalformedLocationNeverReachesTheError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://other.example/%zz?token=private")
		w.Header().Set("Refresh", "0; url=https://other.example/?token=private")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()

	caller := &http.Client{}
	c := httpx.NoRedirect(caller)
	req, _ := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("Do returned an error (%v); want the 3xx response", err)
	}
	defer resp.Body.Close()
	if resp.Header.Get("Location") != "" || resp.Header.Get("Refresh") != "" {
		t.Fatalf("redirect headers survived: %v", resp.Header)
	}
	rerr := httpx.RedirectError(resp)
	var api *llm.APIError
	if !errors.As(rerr, &api) || api.Status != http.StatusFound {
		t.Fatalf("err = %v", rerr)
	}
	j, _ := json.Marshal(api)
	for _, s := range []string{rerr.Error(), fmt.Sprintf("%v %+v %#v", rerr, rerr, rerr), string(j)} {
		if strings.Contains(s, "token=private") || strings.Contains(s, "other.example") {
			t.Errorf("leak: %s", s)
		}
	}
	if caller.Transport != nil || caller.CheckRedirect != nil {
		t.Fatal("the caller's client was modified")
	}
}
