package egress

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"strings"
	"unicode/utf8"
)

// redacted replaces a secret value in a record.
const redacted = "[redacted]"

// sensitiveWords are the parts of a header, query, form or JSON key name that
// mark its value as a secret. The match is deliberately wide: a record that
// hides too much is a nuisance, one that shows a credential is a leak.
var sensitiveWords = []string{"auth", "cookie", "token", "secret", "passw", "credential", "signature", "session", "private"}

// sensitive reports whether a value under this name must not be recorded.
func sensitive(name string) bool {
	n := strings.ToLower(name)
	for _, w := range sensitiveWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	// api_key, x-api-key, apikey, access-key, key.
	return strings.HasSuffix(n, "key")
}

// Sensitive reports whether a record hides the value under this header, query,
// form or JSON member name. An integration uses it to refuse an
// authentication header whose value the capture inbox would show.
func Sensitive(name string) bool { return sensitive(name) }

// redactHeaders copies header values for a record, hiding secret ones.
func redactHeaders(h map[string][]string) map[string][]string {
	if len(h) == 0 {
		return nil
	}
	out := make(map[string][]string, len(h))
	for k, vs := range h {
		k = textproto.CanonicalMIMEHeaderKey(k)
		if sensitive(k) {
			out[k] = []string{redacted}
			continue
		}
		out[k] = append([]string(nil), vs...)
	}
	return out
}

// redactURL drops credentials, the fragment and secret query values from a URL
// for a record. The query keeps its order and its other values untouched.
func redactURL(u *url.URL) string {
	c := *u
	c.User = nil
	c.Fragment, c.RawFragment = "", ""
	c.RawQuery = redactPairs(u.RawQuery)
	return c.String()
}

// redactPairs hides the values of secret names in a name=value&... string.
func redactPairs(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "&")
	for i, p := range parts {
		name, _, found := strings.Cut(p, "=")
		if !found {
			continue
		}
		if n, err := url.QueryUnescape(name); err == nil {
			name = n
		}
		if sensitive(name) {
			parts[i] = p[:strings.IndexByte(p, '=')+1] + redacted
		}
	}
	return strings.Join(parts, "&")
}

// recordBody renders a request body for a record, failing closed. JSON,
// form and multipart bodies are stored with secret members and fields hidden
// (files reduced to name, type and size) and cut to max bytes on a character
// boundary; truncated says the text is shorter than the body. A body of any
// other type, or one that cannot be parsed in the type it declares, is not
// stored at all (stored is false): never the raw text.
func recordBody(contentType string, body []byte, max int) (text string, truncated, stored bool) {
	if len(body) == 0 {
		return "", false, true
	}
	if !utf8.Valid(body) {
		return "", false, false
	}
	mt, params, _ := mime.ParseMediaType(contentType)
	var ok bool
	switch {
	case mt == "application/x-www-form-urlencoded":
		// Only a form Go's parser accepts in full is stored: a separator it
		// rejects (such as ';') would hide a pair from the name check.
		if _, err := url.ParseQuery(string(body)); err == nil {
			text, ok = redactPairs(string(body)), true
		}
	case mt == "application/json", strings.HasSuffix(mt, "+json"), mt == "" && looksLikeJSON(body):
		text, ok = redactJSON(body)
	case mt == "multipart/form-data":
		text, ok = redactMultipart(body, params["boundary"])
	}
	if !ok {
		return "", false, false
	}
	if len(text) <= max {
		return text, false, true
	}
	return cut(text, max), true, true
}

// notStored is the note of a record whose body was dropped.
func notStored(contentType string) string {
	mt, _, _ := mime.ParseMediaType(contentType)
	if mt == "" {
		mt = "no type"
	}
	return "not stored: could not redact a body of type " + cut(strings.Map(oneLine, mt), 60)
}

// redactMultipart lists the parts of a multipart/form-data body: fields by
// name with secret values hidden, files as name, type and size. It reports
// false for anything it cannot read to the closing boundary.
func redactMultipart(body []byte, boundary string) (string, bool) {
	if boundary == "" {
		return "", false
	}
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	var out strings.Builder
	for n := 0; ; n++ {
		if n > 1000 {
			return "", false
		}
		part, err := mr.NextRawPart()
		if err == io.EOF {
			return strings.TrimRight(out.String(), "\n"), true
		}
		if err != nil {
			return "", false
		}
		name := part.FormName()
		if name == "" {
			return "", false
		}
		data, err := io.ReadAll(part)
		if err != nil {
			return "", false
		}
		if part.FileName() != "" {
			typ := part.Header.Get("Content-Type")
			if typ == "" {
				typ = "application/octet-stream"
			}
			fmt.Fprintf(&out, "%s: [file, %s, %d bytes]\n", name, strings.Map(oneLine, typ), len(data))
			continue
		}
		// A field with its own content type (nested multipart, JSON, ...)
		// could carry secrets under inner names: only plain text is stored.
		if typ := part.Header.Get("Content-Type"); typ != "" {
			if pt, _, err := mime.ParseMediaType(typ); err != nil || pt != "text/plain" {
				return "", false
			}
		}
		if !utf8.Valid(data) {
			return "", false
		}
		value := string(data)
		if sensitive(name) {
			value = redacted
		}
		fmt.Fprintf(&out, "%s: %s\n", strings.Map(oneLine, name), value)
	}
}

func oneLine(r rune) rune {
	if r < ' ' || r == 0x7f {
		return -1
	}
	return r
}

func looksLikeJSON(b []byte) bool {
	t := bytes.TrimSpace(b)
	return len(t) > 0 && (t[0] == '{' || t[0] == '[')
}

// redactJSON hides the values of secret object members at any depth. It
// reports false when body is not JSON, so the caller keeps the text.
func redactJSON(body []byte) (string, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil || dec.More() {
		return "", false
	}
	var walk func(v any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				if sensitive(k) {
					v[k] = redacted
				} else {
					v[k] = walk(x)
				}
			}
		case []any:
			for i, x := range v {
				v[i] = walk(x)
			}
		}
		return v
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(walk(v)); err != nil {
		return "", false
	}
	return strings.TrimRight(buf.String(), "\n"), true
}

// cut shortens s to at most max bytes without splitting a character.
func cut(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}
