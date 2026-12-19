package api

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/lawzava/schematic/runtime/capture"
)

// CaptureSource is the capture inbox of one environment as the API sees it
// (M4.5). *capture.Store is one.
type CaptureSource interface {
	List(ctx context.Context, q capture.Query) (capture.Page, error)
	Get(ctx context.Context, id int64) (capture.Item, error)
}

// routeCaptures serves the inbox. It is read-only and for the user: the
// endpoints are not offered to agents over MCP, because captured mail can hold
// sign-in links and addresses.
func (s *server) routeCaptures(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/projects/{project}/environments/{env}/captures", s.listCaptures)
	mux.HandleFunc("GET /api/projects/{project}/environments/{env}/captures/{id}", s.getCapture)
}

// captureInbox finds the inbox the path names, or writes a 404.
func (s *server) captureInbox(w http.ResponseWriter, r *http.Request) CaptureSource {
	src := s.cfg.Captures[r.PathValue("env")]
	if r.PathValue("project") != s.cfg.DefaultProject || src == nil {
		writeCoded(w, http.StatusNotFound, "not_found", "no captures for this project and environment", nil)
		return nil
	}
	return src
}

// listCaptures lists summaries, newest first: ?kind=email|request, ?limit=n
// and ?before=id (the next value of the previous page).
func (s *server) listCaptures(w http.ResponseWriter, r *http.Request) {
	src := s.captureInbox(w, r)
	if src == nil {
		return
	}
	var q capture.Query
	query := r.URL.Query()
	switch k := query.Get("kind"); k {
	case "", capture.KindEmail, capture.KindRequest:
		q.Kind = k
	default:
		writeCoded(w, http.StatusBadRequest, "invalid", "kind must be email or request", nil)
		return
	}
	if v := query.Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			writeCoded(w, http.StatusBadRequest, "invalid", "limit must be a positive integer", nil)
			return
		}
		q.Limit = n
	}
	if v := query.Get("before"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			writeCoded(w, http.StatusBadRequest, "invalid", "before must be a positive integer", nil)
			return
		}
		q.Before = n
	}
	page, err := src.List(r.Context(), q)
	if err != nil {
		s.log.Error("list captures", "err", err)
		writeCoded(w, http.StatusInternalServerError, "internal", "cannot list captures", nil)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	writeJSON(w, http.StatusOK, page)
}

func (s *server) getCapture(w http.ResponseWriter, r *http.Request) {
	src := s.captureInbox(w, r)
	if src == nil {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		writeCoded(w, http.StatusBadRequest, "invalid", "the capture ID must be a positive integer", nil)
		return
	}
	it, err := src.Get(r.Context(), id)
	switch {
	case errors.Is(err, capture.ErrNotFound):
		writeCoded(w, http.StatusNotFound, "not_found", "no such capture", nil)
	case err != nil:
		s.log.Error("get capture", "err", err)
		writeCoded(w, http.StatusInternalServerError, "internal", "cannot read the capture", nil)
	default:
		w.Header().Set("X-Content-Type-Options", "nosniff")
		writeJSON(w, http.StatusOK, it)
	}
}
