package openai_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/lawzava/schematic/llm"
)

func TestMalformedRedirectLocationDoesNotLeak(t *testing.T) {
	_, srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://other.example/%zz?token=private")
		w.WriteHeader(http.StatusFound)
	})
	p := newProvider(t, srv.URL)
	_, err := p.Turn(context.Background(), llm.Request{Model: "m"}, nil)
	var api *llm.APIError
	if !errors.As(err, &api) || api.Status != http.StatusFound {
		t.Fatalf("err = %v, want APIError status 302", err)
	}
	j, _ := json.Marshal(api)
	for _, s := range []string{err.Error(), fmt.Sprintf("%v %+v %#v", err, err, err), string(j)} {
		if strings.Contains(s, "token=private") || strings.Contains(s, "other.example") {
			t.Errorf("leak: %s", s)
		}
	}
}
