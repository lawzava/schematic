// Package httpx holds the HTTP client policy shared by the llm adapters.
package httpx

import (
	"net/http"

	"github.com/lawzava/schematic/llm"
)

// NoRedirect returns a copy of c (or a new client when c is nil) that does
// not follow redirects, so a credential in a header is never forwarded to
// another host. The caller's client is not modified; its transport, jar and
// timeout are kept.
//
// Go's client parses a 3xx response's Location before it calls CheckRedirect,
// and a malformed one comes back as a url.Error that quotes the whole
// Location, token and all. The copy's transport therefore removes Location
// and Refresh from every 3xx response, so the client hands the response back
// untouched and the adapter reports a plain status.
func NoRedirect(c *http.Client) *http.Client {
	var cp http.Client
	if c != nil {
		cp = *c
	}
	base := cp.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	cp.Transport = stripRedirect{base}
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
}

type stripRedirect struct{ next http.RoundTripper }

func (s stripRedirect) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := s.next.RoundTrip(r)
	if err == nil && resp.StatusCode/100 == 3 {
		resp.Header.Del("Location")
		resp.Header.Del("Refresh")
	}
	return resp, err
}

// RedirectError returns an error for a 3xx answer, or nil for any other
// status. The Location header is not included.
func RedirectError(resp *http.Response) error {
	if resp.StatusCode/100 != 3 {
		return nil
	}
	return llm.NewAPIError(resp.StatusCode, "redirect", "", "",
		"the server answered with a redirect; redirects are not followed", "")
}
