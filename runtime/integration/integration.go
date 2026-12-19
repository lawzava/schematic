// Package integration runs the presets of the integration kind
// (docs/block-catalog-and-model.md sections 3 and 4): email and http-api. A
// logic block reaches a preset only over its outbound edge, from a step.call
// or from a code node's ctx.Send and ctx.Request, and the preset sends only
// through runtime/egress (decision #17, M4.5): in draft email lands in the
// capture inbox and a request is recorded and, unless its host is on the
// draft allowlist, not sent. In prod (M5.1) the same calls are really sent,
// with the prod environment's own credentials: a credential that is not set in
// prod is an error, never a stub, and a draft value is never used.
//
// A preset holds the names of the environment values it needs, never the
// values. The Runner resolves a name through Credentials at the moment of the
// call, uses the value only to build the request, and scrubs it from what it
// returns, so a value reaches neither a run record nor a capture record in the
// clear (M12). The package imports neither model nor llm: the cmd layer fills
// Credentials.
package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"mime"
	"net/http"
	"net/textproto"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/lawzava/schematic/internal/calllink"
	"github.com/lawzava/schematic/runtime/egress"
)

// Preset kinds.
const (
	Email   = "email"
	HTTPAPI = "http-api"
)

// Auth styles of the http-api preset.
const (
	AuthNone   = "none"
	AuthBearer = "bearer"
	AuthHeader = "header"
	AuthBasic  = "basic"
)

// Bounds on what a call may carry. The egress limits on whole messages and
// bodies apply as well.
const (
	maxPath        = 2048
	maxQueryPairs  = 32
	maxHeaders     = 32
	maxHeaderValue = 4096
)

// Preset is the compiled configuration of one integration block. Credentials
// maps a role (apiKey, token, username, password) to the name of an
// environment value.
type Preset struct {
	ID, Slug, Kind            string
	From, ReplyTo             string
	BaseURL, Auth, AuthHeader string
	Headers                   map[string]string
	Credentials               map[string]string
}

// ParseResource reads the spec of an "integration.preset" resource.
func ParseResource(spec json.RawMessage) (Preset, error) {
	var s struct {
		Integration, Slug, Preset, From, ReplyTo, BaseURL, Auth, AuthHeader string
		Headers, Credentials                                                map[string]string
	}
	if err := json.Unmarshal(spec, &s); err != nil {
		return Preset{}, fmt.Errorf("integration preset: %w", err)
	}
	if s.Integration == "" {
		return Preset{}, errors.New("integration preset: no integration ID")
	}
	if s.Preset != Email && s.Preset != HTTPAPI {
		return Preset{}, fmt.Errorf("integration preset %q is not supported; use %s or %s", s.Preset, Email, HTTPAPI)
	}
	return Preset{
		ID: s.Integration, Slug: s.Slug, Kind: s.Preset, From: s.From, ReplyTo: s.ReplyTo,
		BaseURL: s.BaseURL, Auth: s.Auth, AuthHeader: s.AuthHeader, Headers: s.Headers, Credentials: s.Credentials,
	}, nil
}

// Credentials resolves the name of an environment value in an environment.
// found is false for a name that is not set. The value is for building one
// request: callers never log it or return it.
type Credentials interface {
	Lookup(ctx context.Context, env, name string) (value string, found bool, err error)
}

// Runner runs presets over an egress path.
type Runner struct {
	// Out is the one way out (*egress.Egress).
	Out egress.Outbound
	// Creds resolves credential names. Nil means no name resolves.
	Creds Credentials
	// Env is the environment the calls belong to.
	Env string
}

// Do runs one action of a preset. input is the JSON object the caller built,
// already bounded by the caller. It returns the result the step or code node
// sees; source labels the capture inbox items.
func (r *Runner) Do(ctx context.Context, p Preset, action string, input []byte, source string) (any, error) {
	if r.Out == nil {
		return nil, errors.New("outbound calls are not available: this server has no egress")
	}
	switch action {
	case "send", "request":
	default:
		return nil, fmt.Errorf("unknown outbound action %q; use send or request", action)
	}
	// Prod needs an egress that serves it, checked before anything is
	// resolved, so a prod run on a draft-only egress never reads a credential.
	switch r.Env {
	case egress.DraftEnv:
	case egress.ProdEnv:
		if s, ok := r.Out.(interface{ Serves(env string) bool }); !ok || !s.Serves(egress.ProdEnv) {
			return nil, egress.ErrProdRefused
		}
	default:
		return nil, fmt.Errorf("outbound calls are not available in environment %q", r.Env)
	}
	// The action each preset supports is the one kinds checks at edit time
	// (internal/calllink).
	want := calllink.PresetAction(p.Kind)
	switch {
	case want == "":
		return nil, fmt.Errorf("%s has an unknown preset %q", label(p), p.Kind)
	case action != want:
		article := "a"
		if p.Kind == Email {
			article = "an"
		}
		return nil, fmt.Errorf("%s is %s %s integration: use %s, not %s", label(p), article, p.Kind, want, action)
	case p.Kind == Email:
		return r.send(ctx, p, input, source)
	}
	return r.request(ctx, p, input, source)
}

func label(p Preset) string {
	if p.Slug != "" {
		return p.Slug
	}
	return p.ID
}

// addressList reads one address or a list of them.
type addressList []string

func (a *addressList) UnmarshalJSON(b []byte) error {
	var one string
	if json.Unmarshal(b, &one) == nil {
		*a = addressList{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(b, &many); err != nil {
		return errors.New("an address or a list of addresses")
	}
	*a = many
	return nil
}

// strictDecode rejects members the target does not have, so a misspelled
// field is an error and not a silently dropped recipient.
func strictDecode(raw []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// lookup resolves the credential of a role. ok is false when the preset names
// none, the name is not set, or it is set to nothing: the integration is then
// a stub. A failure to read a name that exists is an error, not a stub.
func (r *Runner) lookup(ctx context.Context, p Preset, role string) (value string, ok bool, err error) {
	name := p.Credentials[role]
	if name == "" || r.Creds == nil {
		return "", false, nil
	}
	v, found, err := r.Creds.Lookup(ctx, r.Env, name)
	if err != nil {
		// The error text is not passed on: it could describe the value.
		return "", false, fmt.Errorf("the credential %s of %s cannot be read", name, label(p))
	}
	return v, found && v != "", nil
}

func (r *Runner) send(ctx context.Context, p Preset, raw []byte, source string) (any, error) {
	var m struct {
		From, ReplyTo, Subject, Text, HTML string
		To, Cc, Bcc                        addressList
		Headers                            map[string]string
	}
	if err := strictDecode(raw, &m); err != nil {
		return nil, fmt.Errorf("send input: %w; use to, cc, bcc, replyTo, subject, text, html and headers", err)
	}
	from := p.From
	switch {
	case m.From != "" && p.From != "" && m.From != p.From:
		return nil, fmt.Errorf("from is set by %s (%s); remove it from the input", label(p), p.From)
	case from == "":
		from = m.From
	}
	if from == "" {
		return nil, fmt.Errorf("the message has no from address: set one on the %s integration block", label(p))
	}
	replyTo := m.ReplyTo
	if replyTo == "" {
		replyTo = p.ReplyTo
	}
	// The key is not used in draft, where nothing is delivered. Whether it is
	// set tells the person whether this is the stub or a configured provider.
	key, keyed, err := r.lookup(ctx, p, "apiKey")
	if err != nil {
		return nil, err
	}
	msg := egress.Message{
		From: from, To: m.To, Cc: m.Cc, Bcc: m.Bcc, ReplyTo: replyTo, Subject: m.Subject,
		Text: m.Text, HTML: m.HTML, Headers: m.Headers, Source: source,
	}
	if r.Env == egress.ProdEnv {
		// Prod has no stub: without its own credential nothing is sent. The
		// lookup above asked the prod environment only.
		if !keyed {
			return nil, missingProd(p, "apiKey")
		}
		msg.Credential = key
	}
	rec, err := r.Out.Send(ctx, r.Env, msg)
	if err != nil {
		if r.Env == egress.ProdEnv {
			sc := newScrubber([]string{key})
			if t := err.Error(); sc.text(t) != t {
				return nil, errors.New(sc.text(t))
			}
		}
		return nil, err
	}
	return map[string]any{"captured": rec.Captured, "id": rec.ID, "stubbed": !keyed}, nil
}

// missingProd is the error of a prod call whose credential is not set in
// prod. It names the credential, never a value, and says which environment
// lacks it: a draft value of the same name is not used.
func missingProd(p Preset, role string) error {
	name := p.Credentials[role]
	if name == "" {
		return fmt.Errorf("%s needs a %s credential in prod and names none: name one on the integration block and set it in the prod environment", label(p), role)
	}
	return fmt.Errorf("the credential %s of %s is not set in prod: set it in the prod environment; the draft value is not used", name, label(p))
}

// reserved headers an input may not set: the framing ones, and the ones that
// carry the preset's own authentication.
var reservedHeaders = []string{"Host", "Content-Length", "Transfer-Encoding", "Authorization", "Proxy-Authorization"}

func (r *Runner) request(ctx context.Context, p Preset, raw []byte, source string) (any, error) {
	var q struct {
		Method, Path string
		Query        map[string]any
		Headers      map[string]string
		Body         json.RawMessage
	}
	if err := strictDecode(raw, &q); err != nil {
		return nil, fmt.Errorf("request input: %w; use method, path, query, headers and body (the base URL comes from the integration block)", err)
	}
	method := strings.ToUpper(strings.TrimSpace(q.Method))
	if method == "" {
		method = http.MethodGet
	}
	if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE", "HEAD"}, method) {
		return nil, fmt.Errorf("method %q is not supported; use GET, POST, PUT, PATCH, DELETE or HEAD", method)
	}
	target, err := joinURL(p.BaseURL, q.Path, q.Query)
	if err != nil {
		return nil, err
	}

	hdr := http.Header{}
	for k, v := range p.Headers {
		hdr.Set(k, v)
	}
	if len(q.Headers) > maxHeaders {
		return nil, fmt.Errorf("a request may carry %d headers at most", maxHeaders)
	}
	names := make([]string, 0, len(q.Headers))
	for k := range q.Headers {
		names = append(names, k)
	}
	slices.Sort(names)
	locked := slices.Clone(reservedHeaders)
	if p.Auth == AuthHeader && p.AuthHeader != "" {
		locked = append(locked, p.AuthHeader)
	}
	for _, k := range names {
		v := q.Headers[k]
		for _, l := range locked {
			if strings.EqualFold(k, l) {
				return nil, fmt.Errorf("the %s header is set by the integration block and cannot be given in the input", textproto.CanonicalMIMEHeaderKey(k))
			}
		}
		if len(v) > maxHeaderValue {
			return nil, fmt.Errorf("the %s header is too long", k)
		}
		hdr.Set(k, v)
	}

	// Authentication. A credential that is missing makes the call a stub: the
	// request is still recorded, without the header, and is never sent, even to
	// an allowlisted host.
	var secrets []string
	stub := false
	cred := func(role string) (string, bool, error) {
		v, ok, err := r.lookup(ctx, p, role)
		if ok {
			secrets = append(secrets, v)
		}
		return v, ok, err
	}
	switch p.Auth {
	case "", AuthNone:
	case AuthBearer:
		tok, ok, err := cred("token")
		if err != nil {
			return nil, err
		}
		if ok {
			hdr.Set("Authorization", "Bearer "+tok)
		}
		stub = !ok
	case AuthHeader:
		if p.AuthHeader == "" {
			return nil, fmt.Errorf("%s authenticates with a header but names none: set the authentication header", label(p))
		}
		if !egress.Sensitive(p.AuthHeader) {
			return nil, fmt.Errorf("the authentication header %s of %s would be shown in the capture inbox; use a name that contains auth, token, key or secret", p.AuthHeader, label(p))
		}
		tok, ok, err := cred("token")
		if err != nil {
			return nil, err
		}
		if ok {
			hdr.Set(p.AuthHeader, tok)
		}
		stub = !ok
	case AuthBasic:
		user, uok, err := cred("username")
		if err != nil {
			return nil, err
		}
		pass, pok, err := cred("password")
		if err != nil {
			return nil, err
		}
		if uok && pok {
			enc := base64.StdEncoding.EncodeToString([]byte(user + ":" + pass))
			secrets = append(secrets, enc)
			hdr.Set("Authorization", "Basic "+enc)
		}
		stub = !(uok && pok)
	default:
		return nil, fmt.Errorf("%s has an unknown authentication style %q", label(p), p.Auth)
	}

	if stub && r.Env == egress.ProdEnv {
		role := "token"
		if p.Auth == AuthBasic {
			role = "username"
			if _, ok, _ := r.lookup(ctx, p, "username"); ok {
				role = "password"
			}
		}
		return nil, missingProd(p, role)
	}
	req := egress.Request{Method: method, URL: target, Header: hdr, Source: source, Hold: stub}
	body := bytes.TrimSpace(q.Body)
	switch {
	case len(body) == 0 || string(body) == "null":
	case body[0] == '"':
		var s string
		if err := json.Unmarshal(body, &s); err != nil {
			return nil, fmt.Errorf("request body: %w", err)
		}
		req.Body = []byte(s)
	default:
		var buf bytes.Buffer
		if err := json.Compact(&buf, body); err != nil {
			return nil, fmt.Errorf("request body: %w", err)
		}
		req.Body = buf.Bytes()
		if hdr.Get("Content-Type") == "" {
			hdr.Set("Content-Type", "application/json")
		}
	}

	res, err := r.Out.Do(ctx, r.Env, req)
	if err != nil {
		sc := newScrubber(secrets)
		if msg := err.Error(); sc.text(msg) != msg {
			return nil, errors.New(sc.text(msg))
		}
		return nil, err
	}
	// Scrubbing follows decoding: JSON is decoded first, so an escaped spelling
	// of a credential is seen as the credential it is.
	sc := newScrubber(secrets)
	headers := map[string]any{}
	for k, v := range res.Header {
		// A header whose name holds a credential would show it: drop it.
		if sc.hasFold(k) {
			continue
		}
		headers[strings.ToLower(k)] = sc.text(strings.Join(v, ", "))
	}
	var out any = sc.text(string(res.Body))
	if mt, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type")); mt == "application/json" || strings.HasSuffix(mt, "+json") {
		dec := json.NewDecoder(bytes.NewReader(res.Body))
		dec.UseNumber()
		var parsed any
		if dec.Decode(&parsed) == nil && !dec.More() {
			out = sc.value(parsed)
		}
	}
	return map[string]any{
		"status": res.Status, "captured": res.Captured, "id": res.CaptureID,
		"headers": headers, "body": out, "truncated": res.Truncated, "stubbed": stub,
	}, nil
}

// joinURL builds the request URL from the base URL, a path and a query. The
// result always has the base URL's scheme, host and path prefix: the path
// cannot name another host or climb out of the prefix.
func joinURL(baseURL, path string, query map[string]any) (string, error) {
	if baseURL == "" {
		return "", errors.New("the integration block has no base URL: set one before making requests")
	}
	base, err := url.Parse(baseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Hostname() == "" ||
		base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return "", errors.New("the base URL of the integration block is not a plain http or https URL")
	}
	if len(path) > maxPath {
		return "", fmt.Errorf("the path may be %d bytes at most", maxPath)
	}
	for _, c := range path {
		if c < 0x21 || c == 0x7f || c == '\\' || c == '#' {
			return "", errors.New("the path cannot hold spaces, control characters, backslashes or a fragment")
		}
	}
	rel, err := url.Parse(path)
	if err != nil {
		return "", errors.New("the path is not valid")
	}
	if rel.Scheme != "" || rel.Host != "" || rel.User != nil || strings.HasPrefix(path, "//") {
		return "", errors.New("the path must be relative to the base URL; it cannot name a host")
	}
	if err := checkDecodedPath(rel.EscapedPath()); err != nil {
		return "", err
	}
	out := strings.TrimRight(base.EscapedPath(), "/")
	if path != "" {
		out += "/" + strings.TrimLeft(rel.EscapedPath(), "/")
	}
	raw := rel.RawQuery
	if len(query) > 0 {
		if len(query) > maxQueryPairs {
			return "", fmt.Errorf("a query may hold %d pairs at most", maxQueryPairs)
		}
		keys := make([]string, 0, len(query))
		for k := range query {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		vals := url.Values{}
		for _, k := range keys {
			switch v := query[k].(type) {
			case string:
				vals.Set(k, v)
			case bool:
				vals.Set(k, strconv.FormatBool(v))
			case float64:
				vals.Set(k, strconv.FormatFloat(v, 'f', -1, 64))
			default:
				return "", fmt.Errorf("query %q must be text, a number or true or false", k)
			}
		}
		if raw != "" {
			raw += "&"
		}
		raw += vals.Encode()
	}
	final := base.Scheme + "://" + base.Host + out
	if raw != "" {
		final += "?" + raw
	}
	// The result must still point where the base URL does.
	chk, err := url.Parse(final)
	if err != nil || chk.Host != base.Host || chk.Scheme != base.Scheme || !strings.HasPrefix(chk.EscapedPath(), strings.TrimRight(base.EscapedPath(), "/")) {
		return "", errors.New("the path leaves the base URL")
	}
	return final, nil
}

// maxDecodePasses bounds how often a path is percent-decoded while it is
// judged. A path that is still changing after that is refused.
const maxDecodePasses = 4

// checkDecodedPath judges a path the way the far side may read it: decoded
// until it stops changing. At every level it refuses an encoded slash or
// backslash and an encoded NUL (in any letter case), and in the decoded form
// any backslash, NUL, "." or ".." segment. An encoded slash is refused
// outright because a server that decodes it would read a segment boundary the
// checks below cannot see.
func checkDecodedPath(escaped string) error {
	bad := errors.New("the path cannot hold encoded slashes or backslashes, NUL, or . and .. segments")
	cur := escaped
	for i := 0; ; i++ {
		low := strings.ToLower(cur)
		if strings.Contains(low, "%2f") || strings.Contains(low, "%5c") || strings.Contains(low, "%00") ||
			strings.ContainsAny(cur, "\\\x00") {
			return bad
		}
		next, err := url.PathUnescape(cur)
		if err != nil {
			return errors.New("the path is not valid")
		}
		if next == cur {
			break
		}
		if i+1 >= maxDecodePasses {
			return bad
		}
		cur = next
	}
	for _, seg := range strings.Split(cur, "/") {
		if seg == "." || seg == ".." {
			return bad
		}
	}
	return nil
}

// scrubber hides credential values in what came back from the other side:
// header values, text bodies, decoded JSON (keys and strings) and errors. It
// matches every credential whatever its length, and it matches the forms a
// JSON string can spell it in (\uXXXX escapes, repeated).
type scrubber struct{ secrets []string }

func newScrubber(secrets []string) scrubber {
	var s []string
	for _, v := range secrets {
		if v != "" {
			s = append(s, v)
		}
	}
	// Longest first, so a credential that holds another is replaced whole.
	slices.SortFunc(s, func(a, b string) int { return len(b) - len(a) })
	return scrubber{secrets: s}
}

func (sc scrubber) has(s string) bool {
	for _, v := range sc.secrets {
		if strings.Contains(s, v) {
			return true
		}
	}
	return false
}

// hasFold is has without regard to letter case.
func (sc scrubber) hasFold(s string) bool {
	s = strings.ToLower(s)
	for _, v := range sc.secrets {
		if strings.Contains(s, strings.ToLower(v)) {
			return true
		}
	}
	return false
}

// text replaces the credentials in s. If s only holds one once its escapes are
// decoded, the whole text is withheld.
func (sc scrubber) text(s string) string {
	if len(sc.secrets) == 0 {
		return s
	}
	for _, v := range sc.secrets {
		s = strings.ReplaceAll(s, v, "[redacted]")
	}
	// Decode the escapes until the text stops changing. Text that is still
	// changing after the limit might hide a credential deeper than the check
	// looks, so it is withheld.
	cur := s
	for i := 0; ; i++ {
		next := unescapeJSON(cur)
		if next == cur {
			return s
		}
		if sc.has(next) {
			return "[redacted]"
		}
		if i+1 >= maxEscapePasses {
			return withheld
		}
		cur = next
	}
}

// maxEscapePasses bounds the decoding of escapes in text; withheld replaces
// text that is still decodable after that.
const (
	maxEscapePasses = 5
	withheld        = "[withheld]"
)

// numberForms are the spellings of a JSON number that a credential could
// match: the text as written, its exact decimal form (1.23456789e8 is
// 123456789), its shortest float form, and the integer form of a whole value.
func numberForms(n json.Number) (forms []string, ok bool) {
	forms = []string{n.String()}
	f, _, err := big.ParseFloat(n.String(), 10, 512, big.ToNearestEven)
	if err != nil {
		return forms, true
	}
	// A short number can carry a huge exponent (1e500000000); expanding it
	// in fixed notation would allocate hundreds of megabytes. Such numbers
	// are withheld instead (about 1233 decimal digits at 4096 bits).
	if !f.IsInf() && f.Sign() != 0 {
		if e := f.MantExp(nil); e > 4096 || e < -4096 {
			return nil, false
		}
	}
	forms = append(forms, f.Text('f', -1))
	if f.IsInt() {
		forms = append(forms, f.Text('f', 0))
	}
	if v, err := n.Float64(); err == nil {
		forms = append(forms, strconv.FormatFloat(v, 'f', -1, 64), strconv.FormatFloat(v, 'g', -1, 64))
		// The spelling JSON encoding uses for the float64 this number becomes
		// (for example 1e-7), so its serialized form is checked too.
		if b, err := json.Marshal(v); err == nil {
			forms = append(forms, string(b))
		}
	}
	return forms, true
}

// value scrubs a decoded JSON value: object keys, strings and numbers.
func (sc scrubber) value(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, e := range t {
			out[sc.text(k)] = sc.value(e)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, e := range t {
			out[i] = sc.value(e)
		}
		return out
	case string:
		return sc.text(t)
	case json.Number:
		// Checked in every notation (its float64 form included) before
		// anything else; a number that is not a credential reaches logic as a
		// float64, as json.Unmarshal gives it, so expressions can compute.
		forms, ok := numberForms(t)
		if !ok {
			return "[withheld]"
		}
		for _, form := range forms {
			if sc.has(form) {
				return "[redacted]"
			}
		}
		if f, err := t.Float64(); err == nil {
			return f
		}
		return t.String()
	}
	return v
}

// unescapeJSON decodes JSON-style escapes leniently: a malformed escape stays
// as it is.
func unescapeJSON(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch s[i] {
		case '"', '\\', '/':
			b.WriteByte(s[i])
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'u':
			if i+4 < len(s) {
				if n, err := strconv.ParseUint(s[i+1:i+5], 16, 32); err == nil {
					r := rune(n)
					i += 4
					if utf16.IsSurrogate(r) && i+6 < len(s) && s[i+1] == '\\' && s[i+2] == 'u' {
						if n2, err := strconv.ParseUint(s[i+3:i+7], 16, 32); err == nil {
							if d := utf16.DecodeRune(r, rune(n2)); d != unicode.ReplacementChar {
								r = d
								i += 6
							}
						}
					}
					b.WriteRune(r)
					continue
				}
			}
			b.WriteString(`\u`)
		default:
			b.WriteByte('\\')
			b.WriteByte(s[i])
		}
	}
	return b.String()
}
