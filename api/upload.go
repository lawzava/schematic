package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/lawzava/schematic/model"
	"github.com/lawzava/schematic/reconcile/static"
)

// ArtifactStore keeps uploaded frontend zips by content (issue #64). When
// Config.Artifacts is set, POST /api/projects/{p}/artifacts exists for
// DefaultProject. *static.Adapter implements it.
type ArtifactStore interface {
	// MaxUploadBytes is the largest upload the store accepts.
	MaxUploadBytes() int64
	// SaveUpload stores the bytes under their SHA-256. It returns
	// static.ErrNotZip for bytes that are not a ZIP archive.
	SaveUpload(ctx context.Context, r io.Reader) (static.Upload, error)
}

var _ ArtifactStore = (*static.Adapter)(nil)

// The upload body is the raw zip, so the actor travels in headers.
const (
	HeaderActorType    = "X-Actor-Type"
	HeaderActorSession = "X-Actor-Session"
)

// uploadReadTimeout replaces the server's whole-request read timeout for an
// upload: a phone on a slow link needs longer for the largest zip.
const uploadReadTimeout = 15 * time.Minute

func (s *server) routeArtifacts(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/projects/{project}/artifacts", s.postArtifact)
}

// postArtifact stores the request body, a zip, and answers {"id", "size"}:
// 201 when it is new, 200 when the same bytes were stored before. Only a user
// actor with a session uploads (the source of an opaque frontend is the
// user's, oracle M13). The client never names the file: the ID is the
// SHA-256 of the bytes. A zip source names the ID to deploy it.
func (s *server) postArtifact(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("project") != s.cfg.DefaultProject {
		writeCoded(w, http.StatusNotFound, "not_found", "no draft environment for this project", nil)
		return
	}
	switch model.ActorType(r.Header.Get(HeaderActorType)) {
	case model.ActorLLM, model.ActorSystem, model.ActorAgent:
		writeCoded(w, http.StatusForbidden, "forbidden_actor", "only the user actor can upload a frontend", nil)
		return
	case model.ActorUser:
		if r.Header.Get(HeaderActorSession) == "" {
			writeCoded(w, http.StatusBadRequest, "invalid", "a user actor needs a session ("+HeaderActorSession+")", nil)
			return
		}
	default:
		writeCoded(w, http.StatusBadRequest, "invalid", "an upload needs "+HeaderActorType+": user", nil)
		return
	}
	max := s.cfg.Artifacts.MaxUploadBytes()
	tooLarge := func() {
		writeCoded(w, http.StatusRequestEntityTooLarge, "too_large",
			fmt.Sprintf("the zip is larger than the upload limit of %s", byteSize(max)), map[string]any{"limit": max})
	}
	if r.ContentLength > max {
		tooLarge()
		return
	}
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(uploadReadTimeout))
	u, err := s.cfg.Artifacts.SaveUpload(r.Context(), http.MaxBytesReader(w, r.Body, max))
	var mbe *http.MaxBytesError
	switch {
	case errors.As(err, &mbe), errors.Is(err, static.ErrUploadTooLarge):
		tooLarge()
	case errors.Is(err, static.ErrNotZip):
		writeCoded(w, http.StatusUnsupportedMediaType, "not_zip", "the upload is not a zip archive", nil)
	case errors.Is(err, static.ErrZipLimits):
		writeCoded(w, http.StatusUnprocessableEntity, "zip_limits", "the zip has too many files or too much file metadata to deploy", nil)
	case r.Context().Err() != nil:
		return // the client went away: nobody reads an answer
	case err != nil:
		s.log.Error("save upload", "err", err)
		writeCoded(w, http.StatusInternalServerError, "upload_failed", "cannot store the upload", nil)
	default:
		status := http.StatusOK
		if u.Created {
			status = http.StatusCreated
		}
		writeJSON(w, status, map[string]any{"id": u.ID, "size": u.Size})
	}
}

// byteSize words a limit: "64 MB" for a whole number of MiB, else bytes.
func byteSize(n int64) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d bytes", n)
}
