package main

import (
	"encoding/json"
	"strings"
	"sync"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/reconcile/caddy"
)

// edge is the one embedded Caddy of the apps address, shared by the draft and
// the prod environment. Caddy takes one whole configuration, so a publish of
// either environment builds the routes of both: the graph it brings and the
// last graph the other environment published. A mutex serializes build and
// load, so two publishes cannot overwrite each other with a stale view.
type edge struct {
	mu     sync.Mutex
	graphs map[string]compile.ResourceGraph
}

func newEdge() *edge { return &edge{graphs: map[string]compile.ResourceGraph{}} }

// publish builds the configuration for env's new graph plus the other
// environments' last ones, hands it to load, and remembers the graph only when
// the load succeeded. A failed load changes nothing.
func (e *edge) publish(env string, g compile.ResourceGraph, opts caddy.Options, load func(cfg []byte) error) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	graphs := []compile.ResourceGraph{g}
	// Each site's /config.json names its own Data API base: its route mount
	// plus the Data API segment. The same site key can exist in both
	// environments, so the bases are kept per environment.
	bases := map[[2]string]string{}
	add := func(g compile.ResourceGraph) {
		for _, r := range g.Resources {
			if r.Kind != "route" {
				continue
			}
			var spec struct{ PathPrefix, Site string }
			if json.Unmarshal(r.Spec, &spec) == nil && spec.Site != "" {
				bases[[2]string{g.Environment, spec.Site}] = strings.TrimRight(spec.PathPrefix, "/") + "/" + dataAPISegment
			}
		}
	}
	add(g)
	for other, og := range e.graphs {
		if other != env {
			graphs = append(graphs, og)
			add(og)
		}
	}
	opts.SiteConfig = func(env, siteKey string) map[string]string {
		return map[string]string{configKeyDataAPI: bases[[2]string{env, siteKey}]}
	}
	cfg, err := caddy.BuildAll(opts, graphs...)
	if err != nil {
		return err
	}
	if err := load(cfg); err != nil {
		return err
	}
	e.graphs[env] = g
	return nil
}
