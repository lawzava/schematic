// Package caddy generates the JSON config for the embedded Caddy v2 instance
// that serves the user's system, and wraps caddy.Load to apply it.
//
// Port ownership (open question in docs/stack.md, lead default): the schematic
// binary keeps serving its own UI and API on its main address. Embedded Caddy
// serves the user's system on a separate apps address (Options.Listen, default
// ":8081", or ":443" when TLS is on). Caddy's admin endpoint is disabled; the
// config is applied in-process only, as one whole-config replacement.
//
// Routing: with a domain configured, requests are matched by Host
// (draft.<domain> for draft, <domain> for prod; docs/block-catalog-and-model.md
// section 8) and the environment path prefix is dropped. Without a domain,
// routes keep the path prefix the compiler put in the route spec (/draft/...,
// /prod/...), so the system is reachable on a bare IP. TLS is off when no
// domain is configured; with a domain Caddy manages certificates unless
// Options.NoTLS is set.
//
// The package consumes compile.ResourceGraph only. It never imports model or
// llm.
package caddy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/internal/routepath"
)

const (
	envDraft = "draft"
	envProd  = "prod"

	defaultPlainListen = ":8081"
	defaultTLSListen   = ":443"

	// Headers the upstream can trust: Build overwrites any client-supplied value.
	HeaderEnvironment = "X-Schematic-Environment"
	HeaderRoute       = "X-Schematic-Route"
	// HeaderConsumer carries the block ID of the frontend whose Data API
	// route forwarded the request (Options.ConsumerDataAPI).
	HeaderConsumer = "X-Schematic-Consumer"
	// The auth routes (Options.ConsumerAuth) also stamp these: the frontend's
	// mount path as the client sees it (it scopes the session cookie), the
	// scheme Caddy served the request on, and the client address.
	HeaderMount  = "X-Schematic-Mount"
	HeaderScheme = "X-Schematic-Scheme"
	HeaderClient = "X-Schematic-Client"
	// HeaderUpstreamKey carries Options.UpstreamKey on every route to the
	// upstreams, so they can tell a request Caddy forwarded from one that a
	// local process sent straight to their loopback port.
	HeaderUpstreamKey = "X-Schematic-Upstream-Key"
)

// Options are the inputs to Build that are not part of the resource graph.
type Options struct {
	// Listen is the apps address. Default ":8081" (":443" when TLS is on).
	Listen string
	// ProdListen optionally serves just the prod routes on a second address.
	ProdListen string
	// Domain turns on Host routing: draft.<Domain> and <Domain>. Empty means
	// path-prefix routing and plain HTTP.
	Domain string
	// NoTLS keeps plain HTTP even when a domain is configured (preview on a
	// tailnet).
	NoTLS bool
	// DraftPathPrefix and ProdPathPrefix must equal compile.Settings; they are
	// stripped from route paths when routing by Host. Defaults /draft, /prod.
	DraftPathPrefix string
	ProdPathPrefix  string

	// Upstream is the dial address (host:port) of the schematic binary's
	// internal handler. Logic HTTP triggers and the Data API proxy to it. The
	// request path reaches it as the client sent it; the environment and the
	// route resource key arrive in HeaderEnvironment and HeaderRoute.
	Upstream string
	// DataAPIPath is the path, relative to an environment root, proxied to the
	// upstream for the Data API (for example "/data/"). Empty disables it.
	DataAPIPath string
	// ConsumerDataAPI, when set (for example "data"), adds a Data API route
	// under every static site mount: <mount>/<ConsumerDataAPI>/*. The route
	// strips that prefix, so the upstream sees /tables/{table}, and stamps
	// HeaderConsumer with the owner of the site's route (the frontend block ID),
	// overwriting any client value. A frontend without an access edge still
	// gets the route; the Data API answers it with 403.
	ConsumerDataAPI string
	// ConsumerAuth, when set (for example "auth"), adds an auth route
	// <mount>/<ConsumerAuth>/* under the static site mount of every frontend
	// that has an auth.binding resource (an identity edge to a users block).
	// It proxies to AuthUpstream (required then), strips the prefix, and
	// stamps HeaderEnvironment, HeaderRoute, HeaderConsumer (the frontend's
	// block ID), HeaderMount, HeaderScheme and HeaderClient, overwriting any
	// client value.
	ConsumerAuth string
	// AuthUpstream is the dial address (host:port) of the auth handler.
	AuthUpstream string
	// UpstreamKey, when set, is a per-boot secret that every route to
	// Upstream and AuthUpstream stamps in HeaderUpstreamKey, overwriting any
	// client value. The upstreams refuse a request without it. It lives in
	// memory only: Caddy's admin endpoint is off and its config is never
	// persisted (see config). It may not contain braces or backslashes,
	// which Caddy would read as placeholders.
	UpstreamKey string

	// SiteDir maps an environment and static.site resource key to the directory
	// the static adapter (M2.5) filled. Required when the graph has a site.
	SiteDir func(env, siteKey string) (string, error)
	// SiteConfig returns the values served at the site's /config.json. It is
	// filtered to the keys in the resource's configKeys; a missing key is an
	// error. Values are computed by the caller and must be public.
	SiteConfig func(env, siteKey string) map[string]string

	// DataDir is Caddy's storage root (certificates). Default: Caddy's own.
	DataDir string
}

// Build returns the Caddy JSON config for one environment's graph.
func Build(graph compile.ResourceGraph, opts Options) ([]byte, error) {
	return BuildAll(opts, graph)
}

// BuildAll returns the Caddy JSON config for any mix of environment graphs
// (at most one per environment). The output is deterministic and independent of
// the argument order.
func BuildAll(opts Options, graphs ...compile.ResourceGraph) ([]byte, error) {
	b := builder{opts: opts, hosts: make(map[string]bool)}
	seen := map[string]bool{}
	for _, g := range graphs {
		if g.Environment != envDraft && g.Environment != envProd {
			return nil, fmt.Errorf("caddy: environment must be draft or prod, got %q", g.Environment)
		}
		if seen[g.Environment] {
			return nil, fmt.Errorf("caddy: two graphs for environment %s", g.Environment)
		}
		seen[g.Environment] = true
		if err := b.addGraph(g); err != nil {
			return nil, err
		}
	}
	return b.config()
}

type entry struct {
	rank  int // 0 specific, 1 site mount
	mount int // longer site mounts first
	env   string
	key   string
	sub   int
	route map[string]any
}

type builder struct {
	opts    Options
	entries []entry
	hosts   map[string]bool // environments with Host matches
	// bound lists the owners with an auth.binding in the graph being added.
	bound map[string]bool
}

type routeSpec struct {
	Domain     string `json:"domain"`
	PathPrefix string `json:"pathPrefix"`
	Site       string `json:"site"`
	Logic      string `json:"logic"`
	Method     string `json:"method"`
}

type siteSpec struct {
	ConfigPath string   `json:"configPath"`
	ConfigKeys []string `json:"configKeys"`
}

func (b *builder) envPrefix(env string) string {
	p := b.opts.DraftPathPrefix
	if env == envProd {
		p = b.opts.ProdPathPrefix
	}
	if p == "" {
		p = "/" + env
	}
	return strings.TrimRight(p, "/")
}

func hostFor(env, domain string) string {
	if env == envDraft {
		return "draft." + domain
	}
	return domain
}

// place resolves where a path prefix is matched: the hosts to match (nil for
// path routing) and the mount path as the client sees it.
func (b *builder) place(env, key, pathPrefix, domain string) (hosts []string, mount string, err error) {
	if domain == "" {
		domain = b.opts.Domain
		if domain == "" {
			return nil, pathPrefix, nil
		}
		prefix := b.envPrefix(env)
		rest, ok := strings.CutPrefix(pathPrefix, prefix)
		if !ok || (rest != "" && rest[0] != '/') {
			return nil, "", fmt.Errorf("caddy: %s: path %q is not under the %s prefix %q", key, pathPrefix, env, prefix)
		}
		if rest == "" {
			rest = "/"
		}
		b.hosts[env] = true
		return []string{hostFor(env, domain)}, rest, nil
	}
	b.hosts[env] = true
	return []string{hostFor(env, domain)}, "/", nil
}

func match(hosts []string, paths []string, methods ...string) map[string]any {
	m := map[string]any{}
	if len(hosts) > 0 {
		m["host"] = hosts
	}
	if len(paths) > 0 {
		m["path"] = paths
	}
	if len(methods) > 0 {
		m["method"] = methods
	}
	return m
}

func route(m map[string]any, handle ...any) map[string]any {
	return map[string]any{"match": []any{m}, "handle": handle, "terminal": true}
}

func (b *builder) addGraph(g compile.ResourceGraph) error {
	env := g.Environment
	resources := append([]compile.Resource(nil), g.Resources...)
	sort.Slice(resources, func(i, j int) bool { return resources[i].Key < resources[j].Key })
	sites := map[string]compile.Resource{}
	b.bound = map[string]bool{}
	for _, r := range resources {
		switch r.Kind {
		case "static.site":
			sites[r.Key] = r
		case "auth.binding":
			b.bound[r.Owner] = true
		}
	}
	for _, r := range resources {
		if r.Kind != "route" {
			continue
		}
		var spec routeSpec
		if err := json.Unmarshal(r.Spec, &spec); err != nil {
			return fmt.Errorf("caddy: %s: %w", r.Key, err)
		}
		switch {
		case spec.Site != "":
			site, ok := sites[spec.Site]
			if !ok {
				return fmt.Errorf("caddy: %s: site %s is not in the graph", r.Key, spec.Site)
			}
			if err := b.addSite(env, r.Key, r.Owner, spec, site); err != nil {
				return err
			}
		case spec.Logic != "":
			if err := b.addLogic(env, r.Key, spec); err != nil {
				return err
			}
		default:
			return fmt.Errorf("caddy: %s: route has neither a site nor a logic target", r.Key)
		}
	}
	if b.opts.DataAPIPath != "" {
		return b.addDataAPI(env)
	}
	return nil
}

// upstream proxies to the schematic binary and stamps the trusted routing
// headers. They are set in reverse_proxy's own header ops, which run after the
// hop-by-hop removal; a separate headers handler in front would let a client
// strip them with `Connection: X-Schematic-Environment`.
func (b *builder) upstream(env, key string) (map[string]any, error) {
	return b.upstreamFor(env, key, "")
}

// upstreamFor is upstream plus HeaderConsumer when consumer is not empty.
func (b *builder) upstreamFor(env, key, consumer string) (map[string]any, error) {
	if b.opts.Upstream == "" {
		return nil, fmt.Errorf("caddy: Options.Upstream is required for logic and Data API routes")
	}
	set := map[string]any{
		HeaderEnvironment: []string{env},
		HeaderRoute:       []string{key},
	}
	request := map[string]any{"set": set}
	if consumer != "" {
		set[HeaderConsumer] = []string{consumer}
	} else {
		// A route without a consumer drops the client's, so no client value
		// of a trusted header reaches the upstream. Caddy deletes after it
		// sets, and nothing sets this header here.
		request["delete"] = []string{HeaderConsumer}
	}
	if err := b.stampKey(set); err != nil {
		return nil, err
	}
	return map[string]any{
		"handler":        "reverse_proxy",
		"upstreams":      []any{map[string]any{"dial": b.opts.Upstream}},
		"flush_interval": -1,
		"headers":        map[string]any{"request": request},
	}, nil
}

// authUpstream proxies to the auth handler. Like upstream, every trusted header
// is set in reverse_proxy's own header ops. The scheme and client values are
// Caddy placeholders; the mount is literal text, so its braces are escaped.
func (b *builder) authUpstream(env, key, consumer, mount string) (map[string]any, error) {
	if b.opts.AuthUpstream == "" {
		return nil, fmt.Errorf("caddy: Options.AuthUpstream is required for auth routes")
	}
	literal := strings.NewReplacer(`{`, `\{`, `}`, `\}`).Replace(mount)
	set := map[string]any{
		HeaderEnvironment: []string{env},
		HeaderRoute:       []string{key},
		HeaderConsumer:    []string{consumer},
		HeaderMount:       []string{literal},
		HeaderScheme:      []string{"{http.request.scheme}"},
		HeaderClient:      []string{"{http.request.remote.host}"},
	}
	if err := b.stampKey(set); err != nil {
		return nil, err
	}
	return map[string]any{
		"handler":        "reverse_proxy",
		"upstreams":      []any{map[string]any{"dial": b.opts.AuthUpstream}},
		"flush_interval": -1,
		"headers":        map[string]any{"request": map[string]any{"set": set}},
	}, nil
}

// stampKey adds the upstream key to a route's forced request headers.
func (b *builder) stampKey(set map[string]any) error {
	key := b.opts.UpstreamKey
	if key == "" {
		return nil
	}
	if strings.ContainsAny(key, "{}\\\r\n") {
		return fmt.Errorf("caddy: Options.UpstreamKey must not contain braces, backslashes or line breaks")
	}
	set[HeaderUpstreamKey] = []string{key}
	return nil
}

// compressible lists the response types worth compressing. It is Caddy's own
// default minus the blanket "text/*": that wildcard also matches
// text/event-stream, and Caddy 2.11 compresses event streams (flushing each
// event) instead of passing them through. Streams stay uncompressed here.
var compressible = []string{
	"application/atom+xml*", "application/javascript*", "application/json*",
	"application/ld+json*", "application/manifest+json*", "application/rss+xml*",
	"application/vnd.ms-fontobject*", "application/wasm*", "application/x-javascript*",
	"application/xhtml+xml*", "application/xml*", "font/otf*", "font/ttf*",
	"image/svg+xml*", "image/vnd.microsoft.icon*", "image/x-icon*",
	"text/calendar*", "text/css*", "text/csv*", "text/html*", "text/javascript*",
	"text/markdown*", "text/plain*", "text/xml*",
}

func (b *builder) encode() map[string]any {
	return map[string]any{
		"handler":   "encode",
		"encodings": map[string]any{"gzip": map[string]any{}, "zstd": map[string]any{}},
		"match":     map[string]any{"headers": map[string]any{"Content-Type": compressible}},
	}
}

func (b *builder) addLogic(env, key string, spec routeSpec) error {
	up, err := b.upstream(env, key)
	if err != nil {
		return err
	}
	// A trigger path with {name} segments becomes a glob that matches one
	// segment per parameter; Caddy would read the braces as placeholders.
	// Other paths stay exact, as they always were.
	at := spec.PathPrefix
	if routepath.HasBraces(at) {
		p, err := routepath.Parse(at)
		if err != nil {
			return fmt.Errorf("caddy: %s: %w", key, err)
		}
		at = p.Glob()
	}
	hosts, mount, err := b.place(env, key, at, "")
	if err != nil {
		return err
	}
	var methods []string
	if spec.Method != "" {
		methods = []string{spec.Method}
	}
	b.entries = append(b.entries, entry{env: env, key: key, route: route(match(hosts, []string{mount}, methods...), b.encode(), up)})
	return nil
}

func (b *builder) addDataAPI(env string) error {
	up, err := b.upstream(env, "data-api")
	if err != nil {
		return err
	}
	rel := "/" + strings.Trim(b.opts.DataAPIPath, "/") + "/"
	var hosts []string
	mount := b.envPrefix(env) + rel
	if b.opts.Domain != "" {
		hosts, mount = []string{hostFor(env, b.opts.Domain)}, rel
		b.hosts[env] = true
	}
	b.entries = append(b.entries, entry{env: env, key: "~data-api", route: route(match(hosts, []string{mount + "*"}), b.encode(), up)})
	return nil
}

func (b *builder) addSite(env, key, owner string, spec routeSpec, site compile.Resource) error {
	if b.opts.SiteDir == nil {
		return fmt.Errorf("caddy: Options.SiteDir is required for static sites")
	}
	var ss siteSpec
	if err := json.Unmarshal(site.Spec, &ss); err != nil {
		return fmt.Errorf("caddy: %s: %w", site.Key, err)
	}
	dir, err := b.opts.SiteDir(env, site.Key)
	if err != nil {
		return fmt.Errorf("caddy: %s: %w", site.Key, err)
	}
	if dir == "" {
		return fmt.Errorf("caddy: %s: empty site directory", site.Key)
	}
	hosts, mount, err := b.place(env, key, spec.PathPrefix, spec.Domain)
	if err != nil {
		return err
	}
	base := strings.TrimRight(mount, "/") // "" for a site at the root

	if ss.ConfigPath != "" {
		body, err := b.configBody(env, site.Key, ss.ConfigKeys)
		if err != nil {
			return err
		}
		cfgPath := base + "/" + strings.TrimLeft(path.Clean("/"+ss.ConfigPath), "/")
		b.entries = append(b.entries, entry{env: env, key: key, sub: 1, route: route(match(hosts, []string{cfgPath}),
			map[string]any{"handler": "static_response", "status_code": 200, "body": body, "headers": map[string]any{
				"Content-Type":  []string{"application/json; charset=utf-8"},
				"Cache-Control": []string{"no-store"},
			}})})
	}
	if seg := strings.Trim(b.opts.ConsumerDataAPI, "/"); seg != "" {
		up, err := b.upstreamFor(env, key+"/data-api", owner)
		if err != nil {
			return err
		}
		prefix := base + "/" + seg
		b.entries = append(b.entries, entry{env: env, key: key, sub: 1, route: route(match(hosts, []string{prefix + "/*"}),
			b.encode(), map[string]any{"handler": "rewrite", "strip_path_prefix": prefix}, up)})
	}
	if seg := strings.Trim(b.opts.ConsumerAuth, "/"); seg != "" && b.bound[owner] {
		up, err := b.authUpstream(env, key+"/auth", owner, base)
		if err != nil {
			return err
		}
		prefix := base + "/" + seg
		b.entries = append(b.entries, entry{env: env, key: key, sub: 1, route: route(match(hosts, []string{prefix + "/*"}),
			map[string]any{"handler": "rewrite", "strip_path_prefix": prefix}, up)})
	}
	if base != "" {
		b.entries = append(b.entries, entry{env: env, key: key, sub: 2, route: route(match(hosts, []string{base}),
			map[string]any{"handler": "static_response", "status_code": 308, "headers": map[string]any{"Location": []string{base + "/"}}})})
	}
	handle := []any{b.encode()}
	if base != "" {
		handle = append(handle, map[string]any{"handler": "rewrite", "strip_path_prefix": base})
	}
	handle = append(handle, map[string]any{"handler": "file_server", "root": dir})
	b.entries = append(b.entries, entry{rank: 1, mount: len(base), env: env, key: key, sub: 3, route: route(match(hosts, []string{base + "/*"}), handle...)})
	return nil
}

// configBody renders the site's public config. Caddy expands {placeholders} in
// static_response bodies, so values are escaped to stay literal.
func (b *builder) configBody(env, siteKey string, keys []string) (string, error) {
	var values map[string]string
	if b.opts.SiteConfig != nil {
		values = b.opts.SiteConfig(env, siteKey)
	}
	out := map[string]string{}
	for _, k := range keys {
		v, ok := values[k]
		if !ok {
			return "", fmt.Errorf("caddy: %s: config key %s has no value in %s", siteKey, k, env)
		}
		out[k] = v
	}
	raw, err := marshal(out, "")
	if err != nil {
		return "", err
	}
	// Caddy's replacer expands {placeholders} and also turns \{ and \} into
	// bare braces, so no brace may survive in the text except as an escaped
	// pair. Braces inside strings become JSON \u escapes (which contain no
	// brace); the two structural braces are escaped for the replacer.
	inner := strings.TrimSpace(string(raw))
	inner = inner[1 : len(inner)-1]
	inner = strings.ReplaceAll(inner, "{", "\\"+"u007b")
	inner = strings.ReplaceAll(inner, "}", "\\"+"u007d")
	return `\{` + inner + `\}`, nil
}

func marshal(v any, indent string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent != "" {
		enc.SetIndent("", indent)
	}
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (b *builder) listen() (string, bool) {
	tls := len(b.hosts) != 0 && !b.opts.NoTLS
	if b.opts.Listen != "" {
		return b.opts.Listen, tls
	}
	if tls {
		return defaultTLSListen, tls
	}
	return defaultPlainListen, tls
}

func (b *builder) config() ([]byte, error) {
	sort.SliceStable(b.entries, func(i, j int) bool {
		x, y := b.entries[i], b.entries[j]
		if x.rank != y.rank {
			return x.rank < y.rank
		}
		if x.mount != y.mount {
			return x.mount > y.mount
		}
		if x.env != y.env {
			return x.env < y.env
		}
		if x.key != y.key {
			return x.key < y.key
		}
		return x.sub < y.sub
	})
	listen, tls := b.listen()
	servers := map[string]any{"apps": b.server(listen, tls, "")}
	if prod := b.opts.ProdListen; prod != "" {
		if prod == listen {
			return nil, fmt.Errorf("caddy: prod and apps listen addresses must differ")
		}
		servers["prod"] = b.server(prod, b.hosts[envProd] && !b.opts.NoTLS, envProd)
	}
	// No admin endpoint and no autosave: the config holds Options.UpstreamKey,
	// so no local process may read it back and it never reaches the disk.
	cfg := map[string]any{
		"admin":   map[string]any{"disabled": true, "config": map[string]any{"persist": false}},
		"logging": map[string]any{"logs": map[string]any{"default": map[string]any{"level": "ERROR"}}},
		"apps":    map[string]any{"http": map[string]any{"servers": servers}},
	}
	if b.opts.DataDir != "" {
		cfg["storage"] = map[string]any{"module": "file_system", "root": b.opts.DataDir}
	}
	return marshal(cfg, "  ")
}

func (b *builder) server(listen string, tls bool, onlyEnv string) map[string]any {
	routes := make([]any, 0, len(b.entries)+1)
	for _, e := range b.entries {
		if onlyEnv == "" || e.env == onlyEnv {
			routes = append(routes, e.route)
		}
	}
	routes = append(routes, map[string]any{"handle": []any{map[string]any{"handler": "static_response", "status_code": 404}}})

	server := map[string]any{"listen": []string{listen}, "routes": routes}
	if !tls {
		server["automatic_https"] = map[string]any{"disable": true}
	}
	return server
}
