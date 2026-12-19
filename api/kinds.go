package api

import "net/http"

// getKinds publishes the config schema of every kind ("kinds") and of every
// edge capability ("edgeSchemas"), each as {id, version, schema}. The canvas
// builds the inspector's forms from them.
func (s *server) getKinds(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"kinds":       s.cfg.Registry.Schemas(),
		"edgeSchemas": s.cfg.Registry.EdgeSchemas(),
		"palette":     s.cfg.Registry.Palette(),
	})
}
