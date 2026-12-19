//go:build js

package main

import (
	"strings"
	"sync"
	"sync/atomic"
	"syscall/js"
	"time"
)

type accessSession struct {
	sessionState
	operator, pending, local bool
}

var invitationsEnabled bool
var localAccess bool

func readSession() accessSession {
	resp, err := await(global.Call("fetch", "/api/access/session", map[string]any{"cache": "no-store"}))
	if err != nil {
		return accessSession{sessionState: sessionUnknown}
	}
	header := resp.Get("headers").Call("get", "X-Schematic-Access")
	return accessSession{
		sessionState: sessionResult(resp.Get("status").Int(), header.String()),
		local:        header.String() == "local",
		operator:     resp.Get("headers").Call("get", "X-Schematic-Invitations").String() == "enabled",
		pending:      resp.Get("headers").Call("get", "X-Schematic-Enrollment").String() == "pending",
	}
}

var checkingSession atomic.Bool
var leavingEditor sync.Once
var sessionChannel js.Value

// A reload discards the entire editor, including open streams and in-memory
// project state. Never reload on a network failure or from the login screen.
func leaveEditor() {
	leavingEditor.Do(func() {
		document.Get("documentElement").Get("style").Set("display", "none")
		global.Get("location").Call("reload")
	})
}

func checkSession() {
	if !checkingSession.CompareAndSwap(false, true) {
		return
	}
	defer checkingSession.Store(false)
	if readSession().sessionState == signedOut {
		leaveEditor()
	}
}

func waitForAccess() {
	location := global.Get("location")
	hash := location.Get("hash").String()
	code, invite := inviteFragment(hash)
	token, join := joinFragment(hash)
	if invite || join {
		history := global.Get("history")
		history.Call("replaceState", history.Get("state"), "", location.Get("pathname").String()+location.Get("search").String())
	}
	state := readSession()
	if join {
		joinWorkspace(token, state)
		state = readSession()
		code, invite = "", false
	}
	if state.sessionState != signedIn {
		state = signIn(state, code, invite)
	}
	invitationsEnabled = state.operator
	localAccess = state.local
	// Another tab can sign out without interrupting an established stream.
	if ctor := global.Get("BroadcastChannel"); ctor.Truthy() {
		sessionChannel = ctor.New("schematic-session")
		on(sessionChannel, "message", func(js.Value) { go checkSession() })
	}
	// A tab can outlive its cookie even when the stream stays open.
	on(document, "visibilitychange", func(js.Value) {
		if !document.Get("hidden").Bool() {
			go checkSession()
		}
	})
	on(global, "pageshow", func(e js.Value) {
		if e.Get("persisted").Bool() {
			go checkSession()
		}
	})
	go func() {
		for range time.Tick(time.Minute) {
			if !document.Get("hidden").Bool() {
				checkSession()
			}
		}
	}()
}

const accessCSS = `
#sc-access { position:fixed; inset:0; overflow:auto; display:flex; padding:20px; color:#2b2b2b;
 background:radial-gradient(#d5d0c3 .9px,transparent 1px) 0 0/24px 24px,#faf7f0; font:16px/1.5 system-ui,sans-serif; }
#sc-access form { box-sizing:border-box; margin:auto; width:min(100%,400px); min-width:0; padding:clamp(20px,6vw,36px);
 background:#fff; border:2px solid; border-radius:14px; box-shadow:4px 4px 0 #2b2b2b; }
#sc-access h1 { margin:0; font-size:28px; letter-spacing:-.04em; }
#sc-access h1::before { content:""; display:inline-block; width:24px; height:24px; border:2px solid; border-radius:6px;
 margin-right:12px; vertical-align:-3px; background:#ffa900; box-shadow:3px 3px 0 #2b2b2b; transform:rotate(-5deg); }
#sc-access p { margin:12px 0 20px; color:#5b5648; }
#sc-access a { display:block; min-height:48px; box-sizing:border-box; padding:10px; text-align:center; font-weight:650; color:#fff; background:#2b2b2b; border-radius:9px; }
#sc-access label { font-size:14px; font-weight:600; }
#sc-access input,#sc-access button { box-sizing:border-box; width:100%; min-height:48px; font:inherit; border:2px solid #2b2b2b; border-radius:9px; }
#sc-access input { margin:6px 0 16px; padding:8px 12px; }
#sc-access button { font-weight:650; color:#fff; background:#2b2b2b; cursor:pointer; padding:8px; }
#sc-access button[type=button] { background:none; border-color:transparent; color:#2b2b2b; margin-top:4px; text-decoration:underline; text-underline-offset:4px; }
#sc-access button:hover:enabled { color:#2b2b2b; background:#ffd36b; }
#sc-access :focus-visible { outline:3px solid #1d4ed8; outline-offset:2px; }
#sc-access button:disabled { opacity:.6; cursor:default; }
#sc-access [role=status]:not(:empty) { font-size:14px; margin-top:12px; }
`

func signIn(state accessSession, code string, invite bool) accessSession {
	s := newScope(nil) // only synchronous listeners; the editor loop hasn't started
	defer s.close()
	root := s.el("main", "", "id", "sc-access")
	form := s.el("form", "", "autocomplete", "off")
	help := s.el("p", "")
	field := s.text("label", "", "Invite code")
	input := s.el("input", "", "id", "sc-invite", "type", "password", "autocomplete", "one-time-code", "required", "")
	input.Set("value", code)
	appendAll(field, input)
	submit := s.el("button", "", "type", "submit", "id", "sc-sign-in")
	toggle := s.el("button", "", "type", "button")
	status := s.el("div", "", "role", "status")
	appendAll(form, s.text("h1", "", "Schematic"), help, field, submit, toggle, status)
	appendAll(root, s.text("style", "", accessCSS), form)
	appendAll(document.Get("body"), root)
	defer root.Call("remove")
	render := func() {
		retry := state.sessionState == sessionUnknown
		field.Set("hidden", retry || !invite || state.pending)
		input.Set("disabled", retry || !invite || state.pending)
		toggle.Set("hidden", retry || state.pending)
		switch {
		case retry:
			help.Set("textContent", "Could not check your session. Check your connection and try again.")
			submit.Set("textContent", "Try again")
		case state.pending:
			help.Set("textContent", "Your private workspace is ready. Create a passkey to open it and sign in again later.")
			submit.Set("textContent", "Create passkey")
		case invite:
			help.Set("textContent", "Use your invite to set up a passkey for this workspace.")
			submit.Set("textContent", "Create passkey")
			toggle.Set("textContent", "Back to sign in")
		default:
			help.Set("textContent", "Sign in to open your workspace.")
			submit.Set("textContent", "Sign in with passkey")
			toggle.Set("textContent", "Use invite code")
		}
	}
	render()
	s.listenNow(toggle, "click", func(js.Value) {
		invite = !invite
		input.Set("value", "")
		status.Set("textContent", "")
		render()
		if invite {
			input.Call("focus")
		} else {
			submit.Call("focus")
		}
	})
	attempt := make(chan struct{}, 1)
	s.listenNow(form, "submit", func(e js.Value) {
		e.Call("preventDefault")
		if !submit.Get("disabled").Bool() {
			submit.Set("disabled", true)
			toggle.Set("disabled", true)
			input.Set("readOnly", true)
			attempt <- struct{}{}
		}
	})
	for range attempt {
		message := ""
		if state.sessionState == sessionUnknown {
			status.Set("textContent", "Checking session…")
			state = readSession()
		} else {
			status.Set("textContent", "Waiting for your passkey…")
			code := strings.TrimSpace(input.Get("value").String())
			if state.pending {
				message = passkey(true, "")
				if message != "" {
					message += " If enrollment expired, reopen the shared link in this browser."
				}
			} else if invite && code == "" {
				message = "Enter your invite code."
			} else {
				message = passkey(invite, code)
			}
			if message == "" {
				input.Set("value", "")
				invite = false
				state = readSession()
				if state.sessionState == signedOut {
					message = "Could not start a session. Allow cookies and try again."
				}
			}
		}
		if state.sessionState == signedIn {
			input.Set("value", "")
			return state
		}
		render()
		status.Set("textContent", message)
		input.Set("readOnly", false)
		toggle.Set("disabled", false)
		submit.Set("disabled", false)
		if invite && !state.pending {
			input.Call("focus")
		} else {
			submit.Call("focus")
		}
	}
	return state
}

// passkey uses browser-native JSON conversion in both directions. No
// credential, challenge or invite is written to storage or error messages.
func passkey(register bool, invite string) (message string) {
	const failed = "Could not verify the passkey. Try again."
	const unsupported = "Passkeys require HTTPS and a recent browser. Open this workspace in a supported browser."
	defer func() {
		// Native option parsers can throw synchronously on malformed JSON.
		if recover() != nil {
			message = failed
		}
	}()
	path, parse, method := "/api/access/login/", "parseRequestOptionsFromJSON", "get"
	body := "{}"
	if register {
		path, parse, method = "/api/access/register/", "parseCreationOptionsFromJSON", "create"
		if invite != "" {
			body = guardedJSON(js.ValueOf(map[string]any{"invite": invite}))
		}
	}
	pk, credentials := global.Get("PublicKeyCredential"), global.Get("navigator").Get("credentials")
	if !pk.Truthy() || !credentials.Truthy() || !pk.Get(parse).Truthy() || !credentials.Get(method).Truthy() {
		return unsupported
	}
	status, text, err := requestJSON("POST", path+"begin", body)
	if err != nil {
		return "Cannot reach the workspace. Check your connection and try again."
	}
	if msg := beginFailure(status, invite != ""); msg != "" {
		return msg
	}
	options := pk.Call(parse, global.Get("JSON").Call("parse", text).Get("publicKey"))
	credential, err := await(credentials.Call(method, map[string]any{"publicKey": options}))
	if err != nil {
		switch {
		case strings.HasPrefix(err.Error(), "NotAllowedError"), strings.HasPrefix(err.Error(), "AbortError"):
			return "Passkey request canceled or timed out. Try again."
		case strings.HasPrefix(err.Error(), "InvalidStateError"):
			return "This passkey is already registered. Use it to sign in or choose another device."
		case strings.HasPrefix(err.Error(), "NotSupportedError"):
			return unsupported
		}
		return failed
	}
	if !credential.Truthy() || !credential.Get("toJSON").Truthy() {
		return unsupported
	}
	status, _, err = requestJSON("POST", path+"finish", guardedJSON(credential.Call("toJSON")))
	if err != nil || status != 204 {
		return failed
	}
	return ""
}

func (c *appChrome) mountAccount() js.Value {
	s := c.s
	d := s.el("dialog", "sc-dialog", "id", "sc-account", "aria-labelledby", "sc-account-title")
	title := s.text("h2", "", "Account", "id", "sc-account-title")
	closeBtn := c.button("sc-account-close", "Close", func() { d.Call("close") })
	appendAll(d, appendAll(s.el("div", "sc-panel-head"), title, closeBtn))
	appendAll(document.Get("body"), d)
	s.listenNow(d, "keydown", func(e js.Value) { e.Call("stopPropagation") })
	s.listen(d, "close", func(js.Value) {
		document.Call("getElementById", "sc-more-toggle").Call("focus")
		c.publishControls()
	})
	toggle := c.button("sc-account-toggle", "Account", func() {
		d.Call("showModal")
		c.publishControls()
	})
	if localAccess {
		appendAll(d, s.text("p", "", "This workspace runs locally. Anyone on this computer can open it without an account or passkey."),
			s.text("p", "", "To switch permanently to passkeys, stop the server. Run these commands in order, using the same data directory for both:"),
			s.text("code", "", "schematic invite"), s.el("br", ""),
			s.text("code", "", "schematic -auth passkey"))
		return toggle
	}
	status := s.el("p", "", "role", "status")
	add := s.text("button", "sc-btn primary", "Add another passkey", "type", "button", "id", "sc-passkey-add")
	out := s.text("button", "sc-btn", "Sign out", "type", "button", "id", "sc-sign-out")
	appendAll(d,
		s.text("p", "", "Save a second passkey on another device in case you lose this one. If you lose all your passkeys, ask your workspace operator for a recovery invite."),
		appendAll(s.el("div", "sc-row"), add, out), status)
	run := func(button js.Value, pending string, action func() string) {
		s.listen(button, "click", func(js.Value) {
			if button.Get("disabled").Bool() {
				return
			}
			add.Set("disabled", true)
			out.Set("disabled", true)
			status.Set("textContent", pending)
			go func() {
				message := action()
				s.loop.post(func() {
					status.Set("textContent", message)
					add.Set("disabled", false)
					out.Set("disabled", false)
				})
			}()
		})
	}
	run(add, "Waiting for your passkey…", func() string {
		if msg := passkey(true, ""); msg != "" {
			go checkSession()
			return msg
		}
		return "Passkey added."
	})
	run(out, "Signing out…", func() string {
		code, _, err := requestJSON("POST", "/api/access/logout", "{}")
		if err == nil && (code == 204 || code == 401) {
			if sessionChannel.Truthy() {
				sessionChannel.Call("postMessage", "signed-out")
			}
			leaveEditor()
			return ""
		}
		return "Could not sign out. Check your connection and try again."
	})
	return toggle
}
