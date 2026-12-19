package openai_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/openai"
)

// A redirect must never carry the credential to another host.
func TestRedirectsAreNotFollowed(t *testing.T) {
	for _, customClient := range []bool{false, true} {
		name := "default client"
		if customClient {
			name = "caller client"
		}
		t.Run(name, func(t *testing.T) {
			var hits atomic.Int32
			var leaked atomic.Value
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				leaked.Store(r.Header.Get("Authorization"))
			}))
			defer target.Close()
			_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+"/stolen", http.StatusFound)
			})
			hc := &http.Client{}
			p := newProvider(t, srv.URL, func(c *openai.Config) {
				if customClient {
					c.HTTPClient = hc
				}
			})
			_, err := p.Turn(context.Background(), llm.Request{Model: "m"}, nil)
			var api *llm.APIError
			if !errors.As(err, &api) || api.Status != http.StatusFound {
				t.Fatalf("err = %v, want APIError with status 302", err)
			}
			if hits.Load() != 0 {
				t.Fatalf("redirect target received %d requests (Authorization %v)", hits.Load(), leaked.Load())
			}
			if hc.CheckRedirect != nil {
				t.Fatal("the caller's http.Client was modified")
			}
		})
	}
}
