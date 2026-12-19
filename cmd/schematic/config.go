package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/lawzava/schematic/internal/builderaccess"
	"github.com/lawzava/schematic/internal/invitations"
)

// version is set at link time: -ldflags "-X main.version=...".
var version string

// buildVersion returns the linker version, else the VCS revision recorded by
// the Go toolchain, else "dev".
func buildVersion() string {
	if version != "" {
		return version
	}
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	rev, dirty := "", false
	for _, s := range info.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return "dev"
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	if dirty {
		rev += "-dirty"
	}
	return rev
}

type config struct {
	local          bool
	Addr           string
	DataDir        string
	UIDir          string
	ProjectName    string
	Hosted         bool
	Pilot          *pilotConfig
	EditorURL      string
	mcpDigest      [32]byte
	guest          *builderaccess.GuestConfig
	pool           invitations.Pool
	invitations    *invitations.Service
	workspaceLimit func() int
	ingressKey     string
	// AppsAddr is where embedded Caddy serves the user's system (the draft at
	// /draft/). Empty disables it.
	AppsAddr string
	ProdAddr string // optional second listener, prod only
	AppsURL  string // browser origins, independent of listener addresses
	ProdURL  string
	// FakeLLM answers prompts with a scripted model instead of a configured
	// provider, for trying the prompt bar without an account. Development
	// only.
	FakeLLM bool
	// GoBin is the go command that builds code nodes; empty looks for
	// $GOROOT/bin/go, then go on PATH. GoCache is the Go build cache those
	// builds share; empty uses <data>/code/gocache.
	GoBin   string
	GoCache string
	// HistoryDir is the local git repository of generation text snapshots
	// (M5.6); empty uses <data>/history.
	HistoryDir string
	// DraftEgressAllow lists hosts ("host" or "host:port") that draft
	// requests may really reach, for the test-mode endpoint of a service.
	// Every other outbound request of the draft is recorded and not sent, and
	// email is never delivered (decision #17).
	DraftEgressAllow []string
	// ProdSMTP is the mail server (host:port) prod email goes to, with
	// ProdSMTPUser as the login; the password is the prod credential the email
	// integration names. Empty means prod email fails: it is never captured.
	ProdSMTP     string
	ProdSMTPUser string
	// MaxUploadBytes is the largest frontend archive: a zip upload, and a
	// release download, so an accepted upload always fits the deploy. Zero
	// means the static adapter's default.
	MaxUploadBytes int64
}

// Limits of -max-upload-mb. The deploy caches an archive within 512 MB.
const (
	defaultMaxUploadMB = 64
	maxMaxUploadMB     = 512
)

// parseConfig reads flags; an environment variable supplies the default of
// its flag, and the flag wins.
func parseConfig(args []string, getenv func(string) string) (config, error) {
	// Any configured invocation keeps the server defaults. Track flag
	// defaults as they are read, including ones added in the future.
	configured := len(args) != 0
	lookup := getenv
	getenv = func(key string) string {
		v := lookup(key)
		configured = configured || v != ""
		return v
	}
	def := func(key, fallback string) string {
		if v := getenv(key); v != "" {
			return v
		}
		return fallback
	}
	var c config
	c.EditorURL = getenv("SCHEMATIC_EDITOR_ORIGIN")
	if token := getenv("SCHEMATIC_MCP_TOKEN"); token != "" {
		c.mcpDigest = sha256.Sum256([]byte(token))
	}
	fs := flag.NewFlagSet("schematic", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	auth := fs.String("auth", def("SCHEMATIC_AUTH", "passkey"), "builder access: local or passkey (env SCHEMATIC_AUTH; bare startup uses local)")
	fs.StringVar(&c.ProjectName, "project-name", getenv("SCHEMATIC_PROJECT_NAME"), "name for a new project (env SCHEMATIC_PROJECT_NAME)")
	fs.BoolVar(&c.Hosted, "hosted", truthy(getenv("SCHEMATIC_HOSTED")), "require isolated hosted configuration (env SCHEMATIC_HOSTED)")
	fs.StringVar(&c.Addr, "addr", def("SCHEMATIC_ADDR", ":8080"), "listen address (env SCHEMATIC_ADDR)")
	fs.StringVar(&c.DataDir, "data", def("SCHEMATIC_DATA", "./data"), "data directory (env SCHEMATIC_DATA)")
	fs.StringVar(&c.UIDir, "ui-dir", def("SCHEMATIC_UI_DIR", ""), "serve the UI from this directory instead of the embedded copy (env SCHEMATIC_UI_DIR)")
	fs.StringVar(&c.AppsAddr, "apps-addr", def("SCHEMATIC_APPS_ADDR", ":8081"), "address of the served system, empty to disable (env SCHEMATIC_APPS_ADDR)")
	fs.StringVar(&c.ProdAddr, "prod-addr", getenv("SCHEMATIC_PROD_ADDR"), "optional prod-only listen address (env SCHEMATIC_PROD_ADDR)")
	fs.StringVar(&c.AppsURL, "apps-url", def("SCHEMATIC_PREVIEW_ORIGIN", getenv("SCHEMATIC_APPS_URL")), "browser origin for private apps (env SCHEMATIC_APPS_URL)")
	fs.StringVar(&c.ProdURL, "prod-url", def("SCHEMATIC_LIVE_ORIGIN", getenv("SCHEMATIC_PROD_URL")), "browser origin for prod (env SCHEMATIC_PROD_URL)")
	fs.BoolVar(&c.FakeLLM, "fake-llm", truthy(def("SCHEMATIC_FAKE_LLM", "")), "answer prompts with a scripted fake model instead of a real provider; development only (env SCHEMATIC_FAKE_LLM)")
	fs.StringVar(&c.GoBin, "go", def("SCHEMATIC_GO", ""), "go command that builds code nodes (env SCHEMATIC_GO); default: GOROOT/bin/go, then PATH")
	fs.StringVar(&c.GoCache, "go-cache", def("SCHEMATIC_GOCACHE", ""), "Go build cache for code nodes (env SCHEMATIC_GOCACHE); default: <data>/code/gocache")
	fs.StringVar(&c.HistoryDir, "history", def("SCHEMATIC_HISTORY", ""), "git repository of generation text snapshots (env SCHEMATIC_HISTORY); default: <data>/history")
	var allow string
	fs.StringVar(&allow, "draft-egress-allow", def("SCHEMATIC_DRAFT_EGRESS_ALLOW", ""), "comma-separated hosts (host or host:port) that draft requests may really reach, e.g. a test-mode API; all other draft requests are recorded, not sent (env SCHEMATIC_DRAFT_EGRESS_ALLOW)")
	fs.StringVar(&c.ProdSMTP, "prod-smtp", def("SCHEMATIC_PROD_SMTP", ""), "mail server (host:port) that prod email is delivered through; empty: prod email fails instead of being captured (env SCHEMATIC_PROD_SMTP)")
	fs.StringVar(&c.ProdSMTPUser, "prod-smtp-user", def("SCHEMATIC_PROD_SMTP_USER", ""), "login for the prod mail server; the password is the prod credential of the email integration (env SCHEMATIC_PROD_SMTP_USER)")
	var uploadMB string
	fs.StringVar(&uploadMB, "max-upload-mb", def("SCHEMATIC_MAX_UPLOAD_MB", strconv.Itoa(defaultMaxUploadMB)), "largest frontend zip upload or release download, in MB, 1 to 512 (env SCHEMATIC_MAX_UPLOAD_MB)")
	if err := fs.Parse(args); err != nil {
		return config{}, fmt.Errorf("%w\n\nusage:\n%s", err, usage(fs))
	}
	if fs.NArg() > 0 {
		return config{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *auth != "local" && *auth != "passkey" {
		return config{}, fmt.Errorf("-auth must be local or passkey")
	}
	managed := managedSettings(getenv)
	// Provider options are normally read later, when the app is built.
	bare := !configured && lookup("SCHEMATIC_OPENAI_API_KEY") == "" &&
		lookup("SCHEMATIC_OPENAI_MODEL") == "" && lookup("SCHEMATIC_OPENAI_DAILY_CALLS") == ""
	c.local = *auth == "local" || bare
	// Choosing passkeys on a desktop must not expose either port. Keep
	// legacy server defaults for configured commands that predate -auth.
	if bare || lookup("SCHEMATIC_AUTH") != "" || flagSet(fs, "auth") {
		if lookup("SCHEMATIC_ADDR") == "" && !flagSet(fs, "addr") {
			c.Addr = "127.0.0.1:8080"
		}
		if lookup("SCHEMATIC_APPS_ADDR") == "" && !flagSet(fs, "apps-addr") {
			c.AppsAddr = "127.0.0.1:8081"
		}
	}
	if c.local {
		if err := c.configureLocal(managed); err != nil {
			return config{}, err
		}
	}
	if c.ProdAddr != "" {
		if listenerPort(c.ProdAddr) == "" {
			return config{}, fmt.Errorf("-prod-addr must be host:port or :port with port 1 to 65535")
		}
		if c.AppsAddr == "" || listenersOverlap(c.ProdAddr, c.AppsAddr) {
			return config{}, fmt.Errorf("-prod-addr requires a distinct, enabled -apps-addr")
		}
		if listenersOverlap(c.ProdAddr, c.Addr) {
			return config{}, fmt.Errorf("-prod-addr must be distinct from -addr")
		}
	}
	if !validOrigin(c.EditorURL) {
		return config{}, fmt.Errorf("SCHEMATIC_EDITOR_ORIGIN must be an HTTP(S) origin without credentials, path, query or fragment")
	}
	if !validOrigin(c.AppsURL) {
		return config{}, fmt.Errorf("-apps-url must be an HTTP(S) origin without credentials, path, query or fragment")
	}
	if !validOrigin(c.ProdURL) {
		return config{}, fmt.Errorf("-prod-url must be an HTTP(S) origin without credentials, path, query or fragment")
	}
	c.EditorURL = strings.TrimSuffix(c.EditorURL, "/")
	c.AppsURL = strings.TrimSuffix(c.AppsURL, "/")
	c.ProdURL = strings.TrimSuffix(c.ProdURL, "/")
	requireName := c.Hosted || c.ProjectName != ""
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "project-name" {
			requireName = true
		}
	})
	if requireName && !validProjectName(c.ProjectName) {
		return config{}, fmt.Errorf("-project-name must contain 1 to 80 printable characters and not be blank")
	}
	if c.Hosted {
		if err := c.validateHosted(); err != nil {
			return config{}, err
		}
	}
	mb, err := strconv.Atoi(uploadMB)
	if err != nil || mb < 1 || mb > maxMaxUploadMB {
		return config{}, fmt.Errorf("-max-upload-mb must be a whole number from 1 to %d, got %q", maxMaxUploadMB, uploadMB)
	}
	c.MaxUploadBytes = int64(mb) << 20
	for _, h := range strings.Split(allow, ",") {
		if h = strings.TrimSpace(h); h != "" {
			c.DraftEgressAllow = append(c.DraftEgressAllow, h)
		}
	}
	if err := c.configureGuest(getenv); err != nil {
		return config{}, err
	}
	if path := getenv("SCHEMATIC_INVITE_POOL"); path != "" {
		if err := c.configurePool(path, getenv); err != nil {
			return config{}, err
		}
	}
	return c, nil
}

func validOrigin(raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(raw, "?#%") || (u.Path != "" && u.Path != "/") ||
		strings.HasSuffix(u.Host, ":") {
		return false
	}
	if strings.ContainsAny(u.Host, "[]") && (!strings.Contains(u.Hostname(), ":") || net.ParseIP(u.Hostname()) == nil) {
		return false
	}
	return u.Port() == "" || listenerPort(u.Host) != ""
}

func listenerPort(addr string) string {
	host, port, err := net.SplitHostPort(addr)
	n, portErr := strconv.ParseUint(port, 10, 16)
	if err != nil || portErr != nil || n == 0 || strings.ContainsAny(host, "/ \t\r\n") {
		return ""
	}
	return ":" + strconv.FormatUint(n, 10)
}

// Check wildcard and equivalent hosts without resolving DNS aliases.
func listenersOverlap(a, b string) bool {
	if port := listenerPort(a); port == "" || port != listenerPort(b) {
		return false
	}
	ha, _, _ := net.SplitHostPort(a)
	hb, _, _ := net.SplitHostPort(b)
	if ha == "" || hb == "" || strings.EqualFold(ha, hb) {
		return true
	}
	ia, ib := net.ParseIP(ha), net.ParseIP(hb)
	return ia.IsUnspecified() || ib.IsUnspecified() || (ia != nil && ia.Equal(ib))
}

// appOrigins returns explicit origins or port hints for a local browser.
// Only the browser knows whether it is local. A remote editor must not
// infer external origins from internal ports behind a reverse proxy.
func (c config) appOrigins() (apps, prod string) {
	if c.AppsAddr == "" {
		return "", ""
	}
	apps, prod = c.AppsURL, c.ProdURL
	if apps == "" {
		apps = listenerPort(c.AppsAddr)
	}
	if prod == "" {
		prod = apps
		if c.ProdAddr != "" {
			prod = listenerPort(c.ProdAddr)
		}
	}
	return apps, prod
}

// truthy reads an environment flag: anything but empty, 0 and false is on.
func truthy(v string) bool {
	switch strings.ToLower(v) {
	case "", "0", "false", "no", "off":
		return false
	}
	return true
}

func usage(fs *flag.FlagSet) string {
	var b strings.Builder
	fs.SetOutput(&b)
	fs.PrintDefaults()
	fs.SetOutput(io.Discard)
	return b.String()
}
