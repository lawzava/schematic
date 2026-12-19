package builderaccess

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json/v2"
	"io"
	"mime"
	"net/http"
	"net/url"
	"time"
)

func guestBody(w http.ResponseWriter, r *http.Request, kind string) []byte {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != "POST" || r.URL.RequestURI() != r.URL.Path || len(r.Header.Values("Content-Type")) != 1 || err != nil || media != kind {
		w.WriteHeader(400)
		return nil
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
	if err != nil || len(data) == 0 {
		w.WriteHeader(400)
		return nil
	}
	return data
}

func decodeControl(data []byte, in *controlRequest) bool {
	// v2 rejects duplicate names, case variants and trailing data. A null
	// allowance must not silently become zero on a limit request.
	var fields map[string]any
	if json.Unmarshal(data, &fields) != nil || json.Unmarshal(data, in, json.RejectUnknownMembers(true)) != nil {
		return false
	}
	for _, v := range fields {
		if v == nil {
			return false
		}
	}
	switch in.Action {
	case "status":
		return true
	case "assign", "limit":
		return fields["dailyCalls"] != nil
	case "suspend", "resume", "retire":
		return true
	}
	return false
}

func (s *Service) control(w http.ResponseWriter, r *http.Request) {
	digest := sha256.Sum256([]byte(r.Header.Get("Authorization")))
	if len(r.Header.Values("Origin")) != 0 || len(r.Header.Values("Sec-Fetch-Site")) != 0 || len(r.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare(digest[:], s.guest.digest[:]) != 1 {
		w.WriteHeader(403)
		return
	}
	data := guestBody(w, r, "application/json")
	if data == nil {
		return
	}
	var in controlRequest
	if !decodeControl(data, &in) {
		w.WriteHeader(400)
		return
	}
	out, status := s.transition(in)
	if status != 200 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.MarshalWrite(w, out)
}

func (s *Service) validEnrollment(invite string) bool {
	if invite == "" {
		return false
	}
	b, err := s.load()
	return err == nil && len(b.keys) == 0 && b.invited(invite, s.now())
}

func (s *Service) accept(w http.ResponseWriter, r *http.Request) {
	if !fromEditor(r, s.guest.operator) || !s.active() {
		w.WriteHeader(403)
		return
	}
	data := guestBody(w, r, "application/x-www-form-urlencoded")
	if data == nil {
		return
	}
	form, err := url.ParseQuery(string(data))
	if err != nil || len(form) != 1 || len(form["invite"]) != 1 {
		w.WriteHeader(400)
		return
	}
	invite := form.Get("invite")
	if !s.validEnrollment(invite) {
		w.WriteHeader(401)
		return
	}
	writeCookie(w, s.editor, "enrollment", invite, 15*time.Minute)
	w.Header().Set("Location", "/")
	w.WriteHeader(303)
}
