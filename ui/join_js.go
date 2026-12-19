//go:build js

package main

import (
	"encoding/json"
	"strings"
	"syscall/js"
	"unicode/utf8"
)

// This screen precedes the editor, including for a signed-in operator. Leaving
// it only resumes the usual session check; a join never signs this origin in.
func joinWorkspace(token string, state accessSession) {
	s := newScope(nil)
	defer s.close()
	root := s.el("main", "", "id", "sc-access")
	form := s.el("form", "", "autocomplete", "off")
	appendAll(root, s.text("style", "", accessCSS), form)
	appendAll(document.Get("body"), root)
	defer root.Call("remove")
	name := s.el("input", "", "id", "sc-join-name", "required", "", "maxlength", "80", "autocomplete", "off")
	submit := s.text("button", "", "Join workspace", "type", "submit", "id", "sc-join")
	back := s.text("button", "", "Back to sign in", "type", "button")
	if state.sessionState == signedIn {
		back.Set("textContent", "Back to my workspace")
	}
	status := s.el("div", "", "role", "status")
	appendAll(form, s.text("h1", "", "Join Schematic"))
	if token == "" || (!state.operator && state.sessionState != sessionUnknown) {
		appendAll(form, s.text("p", "", joinFailure("invalid")))
	} else {
		appendAll(form, s.text("p", "", "You’ll get a private workspace, separate from everyone else on this link. The person who invited you can see your name and manage access."),
			appendAll(s.text("label", "", "Display name"), name), submit)
		name.Call("focus")
	}
	appendAll(form, status, back)
	attempt := make(chan bool, 1)
	s.listenNow(back, "click", func(js.Value) {
		if !back.Get("disabled").Bool() {
			back.Set("disabled", true)
			attempt <- false
		}
	})
	s.listenNow(form, "submit", func(e js.Value) {
		e.Call("preventDefault")
		if token == "" || back.Get("disabled").Bool() || !submit.Get("isConnected").Bool() {
			return
		}
		submit.Set("disabled", true)
		back.Set("disabled", true)
		name.Set("readOnly", true)
		attempt <- true
	})
	for <-attempt {
		display := strings.TrimSpace(name.Get("value").String())
		message := "Enter a display name of up to 80 characters."
		if !state.operator {
			state = readSession()
		}
		if !state.operator {
			message = "Invitations unavailable. Check your connection and try again."
		} else if display != "" && utf8.RuneCountInString(display) <= 80 {
			status.Set("textContent", "Opening your workspace…")
			payload, _ := json.Marshal(map[string]string{"token": token, "name": display})
			code, text, err := requestJSON("POST", "/api/invitations/join", string(payload))
			var reply struct{ Origin, Invite, Code string }
			if err != nil || json.Unmarshal([]byte(text), &reply) != nil {
				message = joinFailure("")
			} else if code != 200 {
				message = joinFailure(reply.Code)
			} else if !validGuestOrigin(reply.Origin) {
				message = joinFailure("")
			} else if reply.Invite == "" {
				form.Call("replaceChildren", s.text("h1", "", "Welcome back"), s.text("p", "", "You already have a workspace on this link. Sign in with your passkey."),
					s.text("a", "", "Open existing workspace", "href", reply.Origin), back)
				back.Set("disabled", false)
				form.Call("querySelector", "a").Call("focus")
				continue
			} else {
				postEnrollment(s, root, reply.Origin, reply.Invite)
				message = "If the workspace didn’t open, reopen the shared link in this browser."
			}
		}
		status.Set("textContent", message)
		name.Set("readOnly", false)
		submit.Set("disabled", false)
		back.Set("disabled", false)
		if display == "" {
			name.Call("focus")
		} else {
			submit.Call("focus")
		}
	}
}

func validGuestOrigin(origin string) bool {
	if !guestDestination(origin, global.Get("location").Get("origin").String()) {
		return false
	}
	// Reject alternate spellings that the browser resolves to a different
	// canonical origin. Unlike new URL(), an anchor won't throw on bad input.
	a := document.Call("createElement", "a")
	a.Set("href", origin)
	return a.Get("origin").String() == origin
}

func postEnrollment(s *scope, root js.Value, origin, invite string) {
	// Use a top-level form navigation, not a fetch or a URL carrying a claim.
	post := s.el("form", "", "action", origin+"/api/guest/accept", "method", "post", "hidden", "")
	field := s.el("input", "", "type", "hidden", "name", "invite")
	field.Set("value", invite)
	appendAll(root, appendAll(post, field))
	post.Call("submit")
	field.Set("value", "")
}
