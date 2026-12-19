package main

import (
	"net/url"
	"strings"
)

type sessionState int

const (
	sessionUnknown sessionState = iota
	signedOut
	signedIn
)

// Only an explicit 204 opens the editor. An unexpected 200 (for example
// an HTML error page from a proxy) isn't evidence of a session.
func sessionResult(status int, header string) sessionState {
	switch {
	case status == 204:
		return signedIn
	case status == 401 || status == 200 && header == "signed-out":
		return signedOut
	}
	return sessionUnknown
}

// Even malformed invites must be removed from browser history.
func inviteFragment(hash string) (code string, scrub bool) {
	if !strings.HasPrefix(hash, "#invite=") {
		return "", false
	}
	values, err := url.ParseQuery(hash[1:])
	if err != nil || len(values["invite"]) != 1 {
		return "", true
	}
	return strings.TrimSpace(values.Get("invite")), true
}

func beginFailure(status int, invited bool) string {
	switch {
	case status == 200:
		return ""
	case invited && (status == 400 || status == 401 || status == 403):
		return "This invite is invalid or expired. Check the code or ask for a new invite."
	case status == 429:
		return "Too many passkey requests. Wait a few minutes and try again."
	case status == 401:
		return "No passkey available. Try again or ask your workspace operator for an invite."
	default:
		return "Could not start the passkey request. Try again."
	}
}
