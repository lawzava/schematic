package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/lawzava/schematic/model"
)

// maxEnvBody bounds a value request: the value cap plus JSON framing.
const maxEnvBody = model.MaxEnvValueBytes + 1024

// routeEnv serves the environment values and secrets of a project (M4.6).
//
// Secrets are write-only: they can be set and removed and are listed by name,
// with at most a four character hint, but no endpoint returns one. The
// endpoints are for the person using the browser and are not offered to
// agents over MCP, and they write no operation, so a value is never in the op
// log, the timeline or a snapshot (M12).
func (s *server) routeEnv(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/projects/{project}/environments/{env}/values", s.listEnv)
	mux.HandleFunc("PUT /api/projects/{project}/environments/{env}/values/{name}", s.putEnv)
	mux.HandleFunc("DELETE /api/projects/{project}/environments/{env}/values/{name}", s.deleteEnv)
}

// envEntry is what the API shows of a value: always whether it is set (it is
// listed only if it is), a plain value in full, a secret by hint.
type envEntry struct {
	Name   string `json:"name"`
	Secret bool   `json:"secret"`
	Set    bool   `json:"set"`
	Value  string `json:"value,omitempty"`
	Hint   string `json:"hint,omitempty"`
}

func entryOf(e model.EnvEntry) envEntry {
	return envEntry{Name: e.Name, Secret: e.Secret, Set: true, Value: e.Value, Hint: e.Hint}
}

func (s *server) writeEnvError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, model.ErrNoSealer):
		writeCoded(w, http.StatusServiceUnavailable, "secrets_unavailable", "this server has no encryption key, so it cannot keep secrets", nil)
	case errors.Is(err, model.ErrInvalid), errors.Is(err, model.ErrNotFound):
		// The model's messages name the field, never a value.
		s.writeModelError(w, err)
	default:
		s.log.Error("environment values", "err", err)
		writeCoded(w, http.StatusInternalServerError, "internal", "cannot use the environment values", nil)
	}
}

func (s *server) listEnv(w http.ResponseWriter, r *http.Request) {
	project, env := r.PathValue("project"), r.PathValue("env")
	if _, err := s.cfg.Model.GetProject(r.Context(), project); err != nil {
		s.writeEnvError(w, err)
		return
	}
	list, err := s.cfg.Model.ListEnv(r.Context(), project, env)
	if err != nil {
		s.writeEnvError(w, err)
		return
	}
	out := make([]envEntry, len(list))
	for i, e := range list {
		out[i] = entryOf(e)
	}
	writeJSON(w, http.StatusOK, map[string]any{"values": out})
}

func (s *server) putEnv(w http.ResponseWriter, r *http.Request) {
	project, env, name := r.PathValue("project"), r.PathValue("env"), r.PathValue("name")
	var req struct {
		Actor  model.Actor `json:"actor"`
		Value  *string     `json:"value"`
		Secret bool        `json:"secret"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEnvBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Value == nil {
		// The decoder's message can quote the body: say nothing of it.
		writeCoded(w, http.StatusBadRequest, "invalid", `send {"actor": {"type": "user", "session": "..."}, "value": "...", "secret": true|false}`, nil)
		return
	}
	// Same rule as /changes: only the person at the canvas writes.
	if !userActorOr400(w, req.Actor) {
		return
	}
	var err error
	if req.Secret {
		err = s.cfg.Model.SetEnvSecret(r.Context(), project, env, name, *req.Value)
	} else {
		err = s.cfg.Model.SetEnvValue(r.Context(), project, env, name, *req.Value)
	}
	if err != nil {
		s.writeEnvError(w, err)
		return
	}
	// Answer from the store, so the response is what a listing shows.
	list, err := s.cfg.Model.ListEnv(r.Context(), project, env)
	if err != nil {
		s.writeEnvError(w, err)
		return
	}
	for _, e := range list {
		if e.Name == name {
			writeJSON(w, http.StatusOK, entryOf(e))
			return
		}
	}
	writeCoded(w, http.StatusInternalServerError, "internal", "the value was not stored", nil)
}

func (s *server) deleteEnv(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Actor model.Actor `json:"actor"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxEnvBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeCoded(w, http.StatusBadRequest, "invalid", `send {"actor": {"type": "user", "session": "..."}}`, nil)
		return
	}
	if !userActorOr400(w, req.Actor) {
		return
	}
	if _, err := s.cfg.Model.GetProject(r.Context(), r.PathValue("project")); err != nil {
		s.writeEnvError(w, err)
		return
	}
	if err := s.cfg.Model.DeleteEnv(r.Context(), r.PathValue("project"), r.PathValue("env"), r.PathValue("name")); err != nil {
		s.writeEnvError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted": r.PathValue("name")})
}
