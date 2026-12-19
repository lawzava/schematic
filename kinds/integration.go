package kinds

import (
	"encoding/json"
	"net/mail"
	"net/url"
	"regexp"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/lawzava/schematic/compile"
	"github.com/lawzava/schematic/model"
)

// The integration kind (docs/block-catalog-and-model.md sections 3 and 4) has
// two presets in the prototype. Its config holds the fields of the preset and
// the names of the environment values it needs; a value is looked up by name
// in the environment when a call is made, so a secret never enters the model,
// a snapshot or the compiled graph (M12).

// envNamePattern is the shape of an environment value name (model.EnvEntry).
const envNamePattern = `^[A-Za-z][A-Za-z0-9_]{0,63}$`

var (
	envNameRE    = regexp.MustCompile(envNamePattern)
	headerNameRE = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")
)

// secretHeaderWords mirror runtime/egress.Sensitive, which a test pins: a
// header that egress would hide in a record is a header that carries a
// credential, and credentials belong in the environment, not in the config.
var secretHeaderWords = []string{"auth", "cookie", "token", "secret", "passw", "credential", "signature", "session", "private"}

func looksSecret(name string) bool {
	n := strings.ToLower(name)
	for _, w := range secretHeaderWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	return strings.HasSuffix(n, "key")
}

func envName() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Pattern: envNamePattern}
}

func integrationSchema() *jsonschema.Schema {
	return object(map[string]*jsonschema.Schema{
		"preset": choice("http-api", "email", "http-api"),
		// email
		"from": text(), "replyTo": text(),
		// http-api: requests are relative to baseURL.
		"baseURL":    text(),
		"auth":       choice("", "none", "bearer", "header", "basic"),
		"authHeader": text(),
		"headers":    {Type: "object", AdditionalProperties: &jsonschema.Schema{Type: "string"}},
		// Names of environment values or secrets, by role: apiKey (email
		// provider key), token (bearer token or header value), username and
		// password (basic).
		"credentials": object(map[string]*jsonschema.Schema{
			"apiKey": envName(), "token": envName(), "username": envName(), "password": envName(),
		}),
	})
}

func integrationDefinition() Definition {
	d := block("integration", "Integration", integrationSchema(), provides("outbound"), provides("events"))
	d.Check = checkIntegration
	return compiling(d, compileIntegration)
}

func checkIntegration(n model.Node, _ ModelView) []Problem {
	var cfg struct {
		From, ReplyTo, BaseURL, AuthHeader string
		Headers                            map[string]string
	}
	if err := json.Unmarshal(n.Config, &cfg); err != nil {
		return []Problem{{NodeID: n.ID, Message: "Cannot read the integration settings."}}
	}
	var out []Problem
	bad := func(path, msg string) { out = append(out, Problem{NodeID: n.ID, Path: path, Message: msg}) }
	if cfg.From != "" && !address(cfg.From) {
		bad("/from", "From must be an email address, such as App <app@example.com>.")
	}
	if cfg.ReplyTo != "" && !address(cfg.ReplyTo) {
		bad("/replyTo", "Reply-to must be an email address.")
	}
	if cfg.BaseURL != "" {
		u, err := url.Parse(cfg.BaseURL)
		switch {
		case err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "":
			bad("/baseURL", "Base URL must be an absolute http or https URL.")
		case u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(cfg.BaseURL, "?") || strings.Contains(cfg.BaseURL, "#"):
			bad("/baseURL", "Base URL cannot hold credentials, a query or a fragment; set credentials by name and put the query in each request.")
		}
	}
	if cfg.AuthHeader != "" && !headerNameRE.MatchString(cfg.AuthHeader) {
		bad("/authHeader", "Authentication header must be a header name.")
	}
	for name := range cfg.Headers {
		switch {
		case !headerNameRE.MatchString(name):
			bad("/headers", "Default header names must be valid header names.")
		case strings.EqualFold(name, "host") || strings.EqualFold(name, "content-length"):
			bad("/headers", name+" cannot be a default header.")
		case looksSecret(name):
			bad("/headers", name+" looks like a credential. Set the value as a secret in the environment and name it under credentials.")
		}
	}
	return out
}

func address(s string) bool {
	if strings.ContainsAny(s, "\r\n") {
		return false
	}
	_, err := mail.ParseAddress(s)
	return err == nil
}

// compileIntegration emits the preset resource a logic block's call reads.
// The runtime joins it to the logic block's outbound link by the integration
// block's ID.
func compileIntegration(n model.Node, _ ModelView, _ compile.Stack, _ compile.EnvView) ([]compile.Resource, error) {
	var cfg struct {
		Preset, From, ReplyTo, BaseURL, Auth, AuthHeader string
		Headers, Credentials                             map[string]string
	}
	if err := json.Unmarshal(n.Config, &cfg); err != nil {
		return nil, err
	}
	// Names only: a credential entry that is not a valid name is not emitted.
	creds := map[string]string{}
	for role, name := range cfg.Credentials {
		if envNameRE.MatchString(name) {
			creds[role] = name
		}
	}
	if cfg.Preset == "" {
		cfg.Preset = "http-api"
	}
	if cfg.Auth == "" {
		cfg.Auth = "none"
	}
	r, err := makeResource(n.ID, "preset", "integration.preset", map[string]any{
		"integration": n.ID, "slug": n.Slug, "preset": cfg.Preset,
		"from": cfg.From, "replyTo": cfg.ReplyTo,
		"baseURL": cfg.BaseURL, "auth": cfg.Auth, "authHeader": cfg.AuthHeader,
		"headers": nilToEmpty(cfg.Headers), "credentials": creds,
	})
	if err != nil {
		return nil, err
	}
	return []compile.Resource{r}, nil
}

func nilToEmpty(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
