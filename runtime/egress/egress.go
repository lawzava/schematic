// Package egress is the one way out of the runtime (decision #17,
// docs/block-catalog-and-model.md section 8). Every outbound email and HTTP
// request of a code node, a step.call or, from M4.6, an integration preset
// goes through Send or Do. Nothing else in the runtime opens an outbound
// connection.
//
// In draft:
//
//   - email is never delivered. It is stored in the capture inbox
//     (runtime/capture) with its headers and its text and HTML parts;
//   - an HTTP request is recorded (method, URL without credentials, headers
//     with secrets hidden, a bounded body) and by default not sent: the caller
//     gets a synthetic 202 that says it was captured;
//   - a host on the draft allowlist is the exception, for the test-mode
//     endpoint of a service: its requests are sent and recorded too.
//
// Prod (M5.1) goes through the same two functions when Config.Prod is set:
// email is handed to the configured mail transport and a request is really
// sent, always through the public-address dial guard (the draft allowlist does
// not apply), and only metadata is recorded (time, source, destination host,
// status), never a body, a header or a URL. Prod writes nothing to the capture
// inbox. Without Config.Prod, prod is refused as before.
//
// The path is in-process by design: an http.RoundTripper (Egress.Transport)
// for code that speaks HTTP and a Send for mail. An intercepting proxy such as
// goproxy would add a listener and a hop and would give no control the
// functions below lack. An SMTP listener would only help an app that speaks
// SMTP; the runtime has none.
//
// The package never imports model, llm or the logic executor.
package egress

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/netip"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/lawzava/schematic/runtime/capture"
)

// DraftEnv is the environment that captures; ProdEnv sends for real once
// Config.Prod is set.
const (
	DraftEnv = "draft"
	ProdEnv  = "prod"
)

// Defaults for the Limits fields.
const (
	DefaultMaxMessageBytes  = 1 << 20
	DefaultMaxRequestBytes  = 1 << 20
	DefaultMaxRecordBody    = 128 << 10
	DefaultMaxResponseBytes = 1 << 20
	DefaultRequestTimeout   = 30 * time.Second
)

// Errors.
var (
	// ErrProdRefused answers every call for the prod environment.
	ErrProdRefused = errors.New("egress: outbound traffic from prod is not available yet; only the draft environment can send (captured)")
	// ErrNoMailTransport answers an email in prod when no mail transport is
	// configured: prod never captures, so the message cannot be kept either.
	ErrNoMailTransport = errors.New("egress: prod has no mail transport configured; set one to deliver email")
	// ErrTooLarge answers a message or a request over its size cap.
	ErrTooLarge = errors.New("egress: the message or request is too large")
)

// Limits bound what egress accepts, records and returns. Zero values take the
// defaults.
type Limits struct {
	// MaxMessageBytes caps one email (all parts and headers together).
	MaxMessageBytes int
	// MaxRequestBytes caps the body of one outbound request.
	MaxRequestBytes int
	// MaxRecordBody caps a recorded request body and each recorded email part;
	// more is cut and flagged.
	MaxRecordBody int
	// MaxResponseBytes caps the answer body of an allowlisted request; more is
	// cut and flagged.
	MaxResponseBytes int
	// RequestTimeout bounds an allowlisted request that has no earlier
	// deadline.
	RequestTimeout time.Duration
}

func (l Limits) withDefaults() Limits {
	def := func(p *int, v int) {
		if *p <= 0 {
			*p = v
		}
	}
	def(&l.MaxMessageBytes, DefaultMaxMessageBytes)
	def(&l.MaxRequestBytes, DefaultMaxRequestBytes)
	def(&l.MaxRecordBody, DefaultMaxRecordBody)
	def(&l.MaxResponseBytes, DefaultMaxResponseBytes)
	if l.RequestTimeout <= 0 {
		l.RequestTimeout = DefaultRequestTimeout
	}
	return l
}

// Recorder stores captured items. *capture.Store is one.
type Recorder interface {
	Add(ctx context.Context, it capture.Item) (int64, error)
}

// Outbound is what the runtime and the integration presets call. Egress
// implements it.
type Outbound interface {
	Send(ctx context.Context, env string, m Message) (Receipt, error)
	Do(ctx context.Context, env string, r Request) (*Response, error)
}

// Message is an email to send.
type Message struct {
	// From and the recipients are addresses, with an optional display name.
	From    string
	To      []string
	Cc      []string
	Bcc     []string
	ReplyTo string
	Subject string
	Text    string
	HTML    string
	// Headers are extra headers.
	Headers map[string]string
	// Source says what sent it, for the inbox ("logic:welcome").
	Source string
	// Credential is the provider credential of the email integration. Only a
	// prod mail transport reads it; it is never recorded.
	Credential string
}

// Receipt answers a sent message.
type Receipt struct {
	// ID is the inbox item.
	ID int64
	// Captured is true when the message went to the inbox and not to anyone.
	Captured bool
}

// Request is an outbound HTTP request.
type Request struct {
	Method string
	URL    string
	Header http.Header
	Body   []byte
	// Source says what sent it, for the inbox ("logic:notify").
	Source string
	// Hold records the request and never sends it, even to a host on the
	// allowlist. An integration sets it when a credential it needs is
	// missing (M4.6). It can only make egress stricter.
	Hold bool
}

// Response answers a request: the synthetic one of a captured request, or the
// bounded answer of an allowlisted host.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
	// Truncated says the answer body was cut at the response cap.
	Truncated bool
	// Captured is true when the request was recorded and not sent.
	Captured bool
	// CaptureID is the inbox item.
	CaptureID int64
}

// Config configures Egress.
type Config struct {
	// Store receives every captured and recorded item. Required.
	Store Recorder
	// AllowHosts are the hosts a draft request may really reach: "host" for any
	// port or "host:port". A host that is an IP literal may be a private
	// address (a test server on this machine); a name must resolve to public
	// addresses only. Redirects are never followed.
	AllowHosts []string
	// Transport sends allowlisted requests. Nil builds a transport with
	// no proxy and a dial guard (see AllowHosts).
	Transport http.RoundTripper
	Limits    Limits
	// Now stamps items. Default time.Now.
	Now func() time.Time
	// Prod enables real delivery for the prod environment. Nil keeps prod
	// refused.
	Prod *ProdConfig
}

// ProdConfig configures the prod side of egress.
type ProdConfig struct {
	// Meta receives one record per call. Required.
	Meta MetaRecorder
	// Mail delivers email. Nil makes every prod email fail with
	// ErrNoMailTransport.
	Mail MailSender
	// Transport sends requests. Nil builds a transport whose dialer refuses
	// every address that is not public, whatever name or literal was used.
	Transport http.RoundTripper
}

// MailSender delivers a prod email. Host names the server it talks to, for
// the metadata record. Deliver may read Message.Credential.
type MailSender interface {
	Host() string
	Deliver(ctx context.Context, m Message) error
}

// MetaRecorder keeps the metadata of prod calls. It must not block for long.
type MetaRecorder interface {
	Record(ctx context.Context, m Meta)
}

// Meta is all that is kept of a prod call: no body, no header, no URL path or
// query, no recipient.
type Meta struct {
	At     time.Time `json:"at"`
	Source string    `json:"source,omitempty"`
	// Kind is email or request.
	Kind string `json:"kind"`
	// Host is the destination host (the mail server for email).
	Host   string `json:"host"`
	Method string `json:"method,omitempty"`
	// Status is the HTTP status of an answered request.
	Status int `json:"status,omitempty"`
	// Outcome is sent or failed.
	Outcome string `json:"outcome"`
	// Error is the class of a failure ("timeout", "connection refused"), never
	// the text of an error.
	Error string `json:"error,omitempty"`
}

// Egress is the outbound path of the draft environment.
type Egress struct {
	cfg   Config
	lim   Limits
	hosts map[string]bool // lowercase "host" or "host:port"
	// litAllow holds the allowlist entries that are IP literals, as "ip" or
	// "ip:port" in canonical form. Only a request whose URL names such a
	// literal may dial a private address (see dial).
	litAllow map[string]bool
	client   *http.Client
	// prodClient sends prod requests; nil when prod is not configured.
	prodClient *http.Client
}

var _ Outbound = (*Egress)(nil)

// New returns the egress of the draft environment.
func New(cfg Config) (*Egress, error) {
	if cfg.Store == nil {
		return nil, errors.New("egress: Config.Store is required")
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	e := &Egress{cfg: cfg, lim: cfg.Limits.withDefaults(), hosts: map[string]bool{}, litAllow: map[string]bool{}}
	for _, h := range cfg.AllowHosts {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if strings.Contains(h, "/") || strings.Contains(h, "@") || strings.Contains(h, "*") {
			return nil, fmt.Errorf("egress: allowlist entry %q must be host or host:port", h)
		}
		e.hosts[h] = true
		host, port := h, ""
		if hh, pp, err := net.SplitHostPort(h); err == nil {
			host, port = hh, pp
		}
		if ip, err := netip.ParseAddr(strings.Trim(host, "[]")); err == nil {
			key := ip.Unmap().String()
			if port != "" {
				key = net.JoinHostPort(key, port)
			}
			e.litAllow[key] = true
		}
	}
	rt := cfg.Transport
	if rt == nil {
		rt = e.defaultTransport()
	}
	e.client = &http.Client{
		Transport:     rt,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	if cfg.Prod != nil {
		if cfg.Prod.Meta == nil {
			return nil, errors.New("egress: ProdConfig.Meta is required")
		}
		prt := cfg.Prod.Transport
		if prt == nil {
			prt = prodTransport()
		}
		e.prodClient = &http.Client{
			Transport:     prt,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	return e, nil
}

// Serves reports whether env can send through this egress: draft always, prod
// only when Config.Prod is set.
func (e *Egress) Serves(env string) bool {
	return env == DraftEnv || (env == ProdEnv && e.cfg.Prod != nil)
}

// cgnat is the shared address space of carrier-grade NAT, which tailnets use.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

func publicAddr(ip netip.Addr) bool {
	ip = ip.Unmap()
	return !(ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() || ip.IsUnspecified() || cgnat.Contains(ip))
}

// GuardedDialer dials public addresses only. It sees the address a connection
// is really made to, after name resolution, so a name can never lead to a
// private one. A prod mail transport dials through it as well.
func GuardedDialer() *net.Dialer {
	return &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			ip, err := netip.ParseAddr(host)
			if err != nil {
				return err
			}
			if publicAddr(ip) {
				return nil
			}
			return errors.New("the host resolves to an address that is not public")
		},
	}
}

// prodTransport has no allowlist and no exception: every dial is guarded.
func prodTransport() http.RoundTripper {
	return &http.Transport{
		Proxy: nil, DialContext: GuardedDialer().DialContext, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConns: 10, IdleConnTimeout: 30 * time.Second,
	}
}

func (e *Egress) defaultTransport() http.RoundTripper {
	guarded := GuardedDialer()
	open := &net.Dialer{Timeout: 10 * time.Second}
	return &http.Transport{
		Proxy: nil, DialContext: e.dial(guarded, open), ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: 10 * time.Second, ResponseHeaderTimeout: 30 * time.Second,
		MaxIdleConns: 10, IdleConnTimeout: 30 * time.Second,
	}
}

// dial picks the dialer by what the request itself names. Only a URL whose host
// is an IP literal on the allowlist (and its port, when the entry has one) may
// dial that address without the public-address guard. A named host is always
// guarded, whatever the allowlist holds, and so is any other literal.
func (e *Egress) dial(guarded, open *net.Dialer) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if ip, err := netip.ParseAddr(host); err == nil {
			canon := ip.Unmap().String()
			if e.litAllow[canon] || e.litAllow[net.JoinHostPort(canon, port)] {
				return open.DialContext(ctx, network, addr)
			}
		}
		return guarded.DialContext(ctx, network, addr)
	}
}

func (e *Egress) checkEnv(env string) error {
	switch env {
	case DraftEnv:
		return nil
	case ProdEnv:
		if e.cfg.Prod == nil {
			return ErrProdRefused
		}
		return nil
	}
	return fmt.Errorf("egress: unknown environment %q; only %q can send", env, DraftEnv)
}

func (e *Egress) record(ctx context.Context, it capture.Item) (int64, error) {
	it.At = e.cfg.Now().UTC()
	it.Title = cut(it.Title, 300)
	id, err := e.cfg.Store.Add(ctx, it)
	if errors.Is(err, capture.ErrTooLarge) {
		return 0, ErrTooLarge
	}
	if err != nil {
		return 0, fmt.Errorf("egress: cannot record the item: %w", err)
	}
	return id, nil
}

var headerName = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")

func cleanLine(what, s string) error {
	if strings.ContainsAny(s, "\r\n\x00") {
		return fmt.Errorf("egress: %s must be a single line", what)
	}
	return nil
}

func checkAddress(what, s string) error {
	if err := cleanLine(what, s); err != nil {
		return err
	}
	if _, err := mail.ParseAddress(s); err != nil {
		return fmt.Errorf("egress: %s is not an email address", what)
	}
	return nil
}

// Send takes an email. In draft it lands in the capture inbox and goes nowhere
// else.
func (e *Egress) Send(ctx context.Context, env string, m Message) (Receipt, error) {
	if err := e.checkEnv(env); err != nil {
		return Receipt{}, err
	}
	if err := checkAddress("from", m.From); err != nil {
		return Receipt{}, err
	}
	if len(m.To)+len(m.Cc)+len(m.Bcc) == 0 {
		return Receipt{}, errors.New("egress: the message needs a recipient")
	}
	size := len(m.From) + len(m.Subject) + len(m.Text) + len(m.HTML) + len(m.ReplyTo)
	for what, list := range map[string][]string{"to": m.To, "cc": m.Cc, "bcc": m.Bcc} {
		for _, a := range list {
			if err := checkAddress(what, a); err != nil {
				return Receipt{}, err
			}
			size += len(a)
		}
	}
	if m.ReplyTo != "" {
		if err := checkAddress("reply-to", m.ReplyTo); err != nil {
			return Receipt{}, err
		}
	}
	if err := cleanLine("the subject", m.Subject); err != nil {
		return Receipt{}, err
	}
	headers := map[string][]string{}
	for k, v := range m.Headers {
		if !headerName.MatchString(k) {
			return Receipt{}, fmt.Errorf("egress: %q is not a header name", cut(k, 40))
		}
		if err := cleanLine("a header value", v); err != nil {
			return Receipt{}, err
		}
		size += len(k) + len(v)
		headers[textproto.CanonicalMIMEHeaderKey(k)] = []string{v}
	}
	if size > e.lim.MaxMessageBytes {
		return Receipt{}, fmt.Errorf("%w: a message may be %d bytes at most", ErrTooLarge, e.lim.MaxMessageBytes)
	}
	if env == ProdEnv {
		return e.deliver(ctx, m)
	}
	text, tcut := cutPart(m.Text, e.lim.MaxRecordBody)
	html, hcut := cutPart(m.HTML, e.lim.MaxRecordBody)
	id, err := e.record(ctx, capture.Item{
		Kind: capture.KindEmail, Source: m.Source, Title: m.Subject,
		Email: &capture.Email{
			From: m.From, To: m.To, Cc: m.Cc, Bcc: m.Bcc, ReplyTo: m.ReplyTo, Subject: m.Subject,
			Text: text, HTML: html, Headers: redactHeaders(headers), Truncated: tcut || hcut,
		},
	})
	if err != nil {
		return Receipt{}, err
	}
	return Receipt{ID: id, Captured: true}, nil
}

func cutPart(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	return cut(s, max), true
}

// allowed reports whether the draft allowlist lets u's host through.
func (e *Egress) allowed(u *url.URL) bool {
	host := strings.ToLower(u.Hostname())
	return e.hosts[host] || (u.Port() != "" && e.hosts[strings.ToLower(u.Host)])
}

// Do takes an outbound HTTP request. In draft it is recorded and, unless its
// host is on the allowlist, not sent: the answer is a synthetic 202.
func (e *Egress) Do(ctx context.Context, env string, r Request) (*Response, error) {
	if err := e.checkEnv(env); err != nil {
		return nil, err
	}
	method := strings.ToUpper(strings.TrimSpace(r.Method))
	if method == "" {
		method = http.MethodGet
	}
	if !headerName.MatchString(method) {
		return nil, fmt.Errorf("egress: %q is not an HTTP method", cut(method, 20))
	}
	u, err := url.Parse(r.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("egress: the URL must be an absolute http or https URL")
	}
	for k, vs := range r.Header {
		if !headerName.MatchString(k) {
			return nil, fmt.Errorf("egress: %q is not a header name", cut(k, 40))
		}
		for _, v := range vs {
			if err := cleanLine("a header value", v); err != nil {
				return nil, err
			}
		}
	}
	if len(r.Body) > e.lim.MaxRequestBytes {
		return nil, fmt.Errorf("%w: a request body may be %d bytes at most", ErrTooLarge, e.lim.MaxRequestBytes)
	}
	if env == ProdEnv {
		return e.sendProd(ctx, method, u, r)
	}
	body, bcut, stored := recordBody(r.Header.Get("Content-Type"), r.Body, e.lim.MaxRecordBody)
	rec := &capture.Request{
		Method: method, URL: redactURL(u), Headers: redactHeaders(r.Header),
		Body: body, BodySize: len(r.Body), Truncated: bcut, Outcome: capture.OutcomeCaptured,
	}
	if !stored {
		rec.Note = notStored(r.Header.Get("Content-Type"))
	}
	item := capture.Item{Kind: capture.KindRequest, Source: r.Source, Title: method + " " + rec.URL, Request: rec}
	if r.Hold || !e.allowed(u) {
		id, err := e.record(ctx, item)
		if err != nil {
			return nil, err
		}
		return capturedResponse(id), nil
	}

	resp, sendErr := e.send(ctx, e.client, method, u, r)
	switch {
	case sendErr != nil:
		rec.Outcome, rec.Error = capture.OutcomeFailed, sendErrorClass(sendErr)
	default:
		rec.Outcome, rec.Status = capture.OutcomePassed, resp.Status
	}
	id, err := e.record(ctx, item)
	if err != nil {
		return nil, err
	}
	if sendErr != nil {
		return nil, sendErr
	}
	resp.CaptureID = id
	return resp, nil
}

// send makes an allowlisted request. Its errors never carry the URL: the query
// may hold a secret.
func (e *Egress) send(ctx context.Context, client *http.Client, method string, u *url.URL, r Request) (*Response, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, e.lim.RequestTimeout)
		defer cancel()
	}
	var body io.Reader
	if len(r.Body) > 0 {
		body = bytes.NewReader(r.Body)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, errors.New("egress: cannot build the request")
	}
	for k, vs := range r.Header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	res, err := client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		return nil, &sendError{what: "the request to " + u.Host + " failed", class: errorClass(err)}
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, int64(e.lim.MaxResponseBytes)+1))
	if err != nil {
		return nil, &sendError{what: "reading the answer from " + u.Host + " failed", class: errorClass(err)}
	}
	out := &Response{Status: res.StatusCode, Header: res.Header.Clone(), Body: raw}
	if len(raw) > e.lim.MaxResponseBytes {
		out.Body, out.Truncated = raw[:e.lim.MaxResponseBytes], true
	}
	return out, nil
}

// sendError is a failed allowlisted request: what was being done and the class
// of the failure, nothing else.
type sendError struct{ what, class string }

func (e *sendError) Error() string { return "egress: " + e.what + ": " + e.class }

// sendErrorClass is what a record keeps of a failure.
func sendErrorClass(err error) string {
	var se *sendError
	if errors.As(err, &se) {
		return se.class
	}
	return "connection error"
}

// errorClass names why a transport failed, in words that hold nothing the
// other side sent. The transport's own text can quote a malformed status line
// or header, which a server may fill with a credential it was given, so
// neither the record nor the caller ever gets that text.
func errorClass(err error) string {
	var ne net.Error
	var dns *net.DNSError
	msg := err.Error()
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout"
	case errors.As(err, &dns):
		return "name lookup failed"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "connection refused"
	case errors.Is(err, syscall.ECONNRESET), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return "connection closed"
	case strings.Contains(msg, "not public"):
		return "the host resolves to an address that is not public"
	case strings.Contains(msg, "tls:") || strings.Contains(msg, "x509:"):
		return "tls error"
	case strings.Contains(msg, "malformed") || strings.Contains(msg, "HTTP/1") || strings.Contains(msg, "http2") || strings.Contains(msg, "protocol"):
		return "protocol error"
	}
	return "connection error"
}

// capturedResponse is the answer of a request that draft recorded and did not
// send.
func capturedResponse(id int64) *Response {
	body, _ := json.Marshal(map[string]any{
		"captured": true, "id": id,
		"message": "This is the draft environment: the request was recorded in the capture inbox and was not sent.",
	})
	return &Response{
		Status: http.StatusAccepted,
		Header: http.Header{"Content-Type": {"application/json"}, "X-Schematic-Captured": {"true"}},
		Body:   body, Captured: true, CaptureID: id,
	}
}

// Transport adapts Do to an http.RoundTripper for code that speaks HTTP
// through an http.Client. source labels the items.
func (e *Egress) Transport(env, source string) http.RoundTripper {
	return roundTripper{e: e, env: env, source: source}
}

type roundTripper struct {
	e      *Egress
	env    string
	source string
}

func (t roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		defer req.Body.Close()
		var err error
		if body, err = io.ReadAll(io.LimitReader(req.Body, int64(t.e.lim.MaxRequestBytes)+1)); err != nil {
			return nil, err
		}
	}
	res, err := t.e.Do(req.Context(), t.env, Request{Method: req.Method, URL: req.URL.String(), Header: req.Header, Body: body, Source: t.source})
	if err != nil {
		return nil, err
	}
	// No enclosing http.Client may follow a redirect on its own: every request
	// has to go through Do, so a redirect target is never requested. Do has
	// recorded the 3xx itself.
	hdr := res.Header.Clone()
	if res.Status >= 300 && res.Status < 400 {
		hdr.Del("Location")
		hdr.Del("Refresh")
	}
	return &http.Response{
		Status: fmt.Sprintf("%d %s", res.Status, http.StatusText(res.Status)), StatusCode: res.Status,
		Proto: "HTTP/1.1", ProtoMajor: 1, ProtoMinor: 1, Header: hdr,
		Body: io.NopCloser(bytes.NewReader(res.Body)), ContentLength: int64(len(res.Body)), Request: req,
	}, nil
}
