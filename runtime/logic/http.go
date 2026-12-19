package logic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"
)

// HandlesRoute reports whether key names an HTTP trigger route of the current
// model.
func (e *Executor) HandlesRoute(key string) bool { return e.model.Load().routes[key] != nil }

var _ http.Handler = (*Executor)(nil)

// ServeHTTP runs the HTTP trigger named by HeaderRoute. Like the Data API, it
// trusts HeaderEnvironment and HeaderRoute because the embedded Caddy sets them
// and overwrites client values, so it must not be mounted on a public listener.
func (e *Executor) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if r.Header.Get(HeaderEnvironment) != e.cfg.Env {
		writeJSONError(w, http.StatusForbidden, "logic runs in the "+e.cfg.Env+" environment only in this release", "")
		return
	}
	m := e.model.Load()
	t := m.routes[r.Header.Get(HeaderRoute)]
	if t == nil {
		writeJSONError(w, http.StatusNotFound, "no logic trigger answers this route", "")
		return
	}
	params := map[string]any{}
	if t.pattern != nil {
		// Caddy matched the path against the pattern; read the values.
		values, ok := t.pattern.Values(r.URL.Path)
		if !ok {
			writeJSONError(w, http.StatusNotFound, "no logic trigger answers this route", "")
			return
		}
		for k, v := range values {
			params[k] = v
		}
	}
	payload, status, msg := e.httpPayload(w, r)
	if msg != "" {
		writeJSONError(w, status, msg, "")
		return
	}
	payload["params"] = params
	res, err := e.run(r.Context(), m, m.Logics[t.Logic], t, payload, false)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		writeJSONError(w, http.StatusGatewayTimeout, res.Run.Error, res.Run.ID)
	case err != nil:
		writeJSONError(w, http.StatusInternalServerError, clip(err.Error(), maxErrorText), res.Run.ID)
	case res.Response == nil:
		w.Header().Set("X-Schematic-Run", res.Run.ID)
		w.WriteHeader(http.StatusNoContent)
	default:
		w.Header().Set("X-Schematic-Run", res.Run.ID)
		writeResponse(w, res.Response)
	}
}

// httpPayload builds the trigger payload: method, path, query, headers and
// body, plus form for URL-encoded bodies. ServeHTTP adds params, always
// an object. Authorization, cookies and the platform's own headers are left out
// so that a credential cannot reach an expression or a run record by accident.
func (e *Executor) httpPayload(w http.ResponseWriter, r *http.Request) (map[string]any, int, string) {
	query := map[string]any{}
	for k, v := range r.URL.Query() {
		if len(v) == 1 {
			query[k] = v[0]
			continue
		}
		list := make([]any, len(v))
		for i, s := range v {
			list[i] = s
		}
		query[k] = list
	}
	headers := map[string]any{}
	for k, v := range r.Header {
		switch ck := http.CanonicalHeaderKey(k); {
		case ck == "Authorization", ck == "Cookie", ck == "Proxy-Authorization", strings.HasPrefix(ck, "X-Schematic-"):
		default:
			headers[strings.ToLower(k)] = strings.Join(v, ", ")
		}
	}
	payload := map[string]any{"method": r.Method, "path": r.URL.Path, "query": query, "headers": headers, "body": nil}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, e.cfg.MaxBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, http.StatusRequestEntityTooLarge, "the request body is too large"
		}
		return nil, http.StatusBadRequest, "cannot read the request body"
	}
	mt, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt == "application/x-www-form-urlencoded" && mediaErr == nil && len(r.Header.Values("Content-Type")) == 1 {
		payload["form"] = formFields(string(raw))
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return payload, 0, ""
	}
	if mt == "application/json" || strings.HasSuffix(mt, "+json") {
		var body any
		if err := json.Unmarshal(raw, &body); err != nil {
			return nil, http.StatusBadRequest, "the request body is not valid JSON"
		}
		payload["body"] = body
	} else {
		payload["body"] = string(raw)
	}
	return payload, 0, ""
}

// Keep body intact for existing graphs. Never give a step partial fields or
// pick a winner among duplicates. Query parameters are not form fields.
func formFields(raw string) map[string]any {
	out := map[string]any{}
	if len(raw) > 64<<10 || strings.Count(raw, "&") >= 128 {
		return out
	}
	fields, err := url.ParseQuery(raw)
	if err != nil {
		return out
	}
	for k, vs := range fields {
		if k == "" || !utf8.ValidString(k) || len(vs) != 1 || !utf8.ValidString(vs[0]) {
			return map[string]any{}
		}
		out[k] = vs[0]
	}
	return out
}

func writeJSONError(w http.ResponseWriter, status int, msg, run string) {
	body := map[string]string{"error": msg}
	if run != "" {
		body["run"] = run
		w.Header().Set("X-Schematic-Run", run)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func writeResponse(w http.ResponseWriter, resp *Response) {
	for k, v := range resp.Headers {
		w.Header().Set(k, v)
	}
	switch body := resp.Body.(type) {
	case nil:
		w.WriteHeader(resp.Status)
	case string:
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		}
		w.WriteHeader(resp.Status)
		_, _ = io.WriteString(w, body)
	default:
		// The respond step already encoded the body under a size cap.
		raw := resp.encoded
		if raw == nil {
			writeJSONError(w, http.StatusInternalServerError, "the response body was not encoded", "")
			return
		}
		if w.Header().Get("Content-Type") == "" {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(resp.Status)
		_, _ = w.Write(raw)
	}
}
