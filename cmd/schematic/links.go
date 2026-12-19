package main

import (
	"cmp"
	"encoding/json"
	"net/http"
	"slices"

	"github.com/lawzava/schematic/internal/routepath"
)

type appRoute struct {
	Env    string `json:"env"`
	Path   string `json:"path"`
	Owner  string `json:"owner"`
	Method string `json:"method"`
}

func appLinks(cfg config, edge *edge) http.HandlerFunc {
	apps, prod := cfg.appOrigins()
	return func(w http.ResponseWriter, _ *http.Request) {
		routes := []appRoute{}
		if cfg.AppsAddr != "" {
			routes = edge.links()
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(map[string]any{"appsOrigin": apps, "prodOrigin": prod, "routes": routes})
	}
}

// links reads only published routes, not the model head or pending changes.
func (e *edge) links() []appRoute {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := []appRoute{}
	for env, graph := range e.graphs {
		for _, r := range graph.Resources {
			if r.Kind != "route" {
				continue
			}
			var spec struct{ Domain, PathPrefix, Site, Logic, Method string }
			if json.Unmarshal(r.Spec, &spec) != nil || spec.Domain != "" || routepath.HasBraces(spec.PathPrefix) {
				continue
			}
			if spec.Site != "" || (spec.Logic != "" && spec.Method == http.MethodGet) {
				out = append(out, appRoute{env, spec.PathPrefix, r.Owner, http.MethodGet})
			}
		}
	}
	slices.SortFunc(out, func(a, b appRoute) int {
		return cmp.Or(cmp.Compare(a.Env, b.Env), cmp.Compare(a.Path, b.Path), cmp.Compare(a.Owner, b.Owner))
	})
	return out
}
