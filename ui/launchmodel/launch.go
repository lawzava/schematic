// Package launchmodel decides which canvas entry points can be shown.
package launchmodel

import (
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"
)

type Canvas struct {
	Connected, Ready, Selecting, Ink, Blocks, Dismissed, Prod bool
}

func (c Canvas) Welcome() bool {
	return c.Ready && c.Connected && c.Selecting && !c.Ink && !c.Blocks && !c.Dismissed
}

func (c Canvas) Apps() bool { return c.Blocks || c.Prod }

func (c Canvas) EmptyHint() string {
	if !c.Ready || !c.Connected || c.Ink || c.Blocks || c.Welcome() {
		return ""
	}
	return "No blocks yet. Choose Add to start."
}

type Listing struct {
	AppsOrigin, ProdOrigin string
	Routes                 []Route
}

type Route struct{ Env, Path, Method string }
type Link struct{ Path, URL string }

// Environments puts the user's next destination above the fold.
func Environments(liveFirst bool) []string {
	if liveFirst {
		return []string{"prod", "draft"}
	}
	return []string{"draft", "prod"}
}

func (l Link) LocalOnly() bool {
	u, err := url.Parse(l.URL)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	addr := net.ParseIP(host)
	return host == "localhost" || strings.HasSuffix(host, ".localhost") || addr.IsLoopback() || addr.IsUnspecified()
}

// Links retains a path even without a usable origin, so the UI can explain
// which listener needs configuring without linking to the editor by mistake.
func (l Listing) Links(editor, env string) []Link {
	hint := l.AppsOrigin
	if env == "prod" {
		hint = l.ProdOrigin
	}
	base := origin(editor, hint)
	var links []Link
	for _, r := range l.Routes {
		if r.Env != env || r.Method != "GET" || !strings.HasPrefix(r.Path, "/"+env+"/") ||
			strings.ContainsAny(r.Path, `{}?#%\`) || path.Clean(r.Path) != strings.TrimSuffix(r.Path, "/") {
			continue
		}
		link := Link{Path: r.Path}
		if base != "" {
			link.URL = base + (&url.URL{Path: r.Path}).EscapedPath()
		}
		links = append(links, link)
	}
	return links
}

func origin(editor, hint string) string {
	if port, ok := strings.CutPrefix(hint, ":"); ok {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return ""
		}
		u, err := url.Parse(editor)
		if err != nil || u.Scheme != "http" {
			return ""
		}
		host := u.Hostname()
		if !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback() {
			return ""
		}
		return "http://" + net.JoinHostPort(host, port)
	}
	u, err := url.Parse(hint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(hint, "?#%") || (u.Path != "" && u.Path != "/") || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if strings.ContainsAny(u.Host, "[]") && (!strings.Contains(u.Hostname(), ":") || net.ParseIP(u.Hostname()) == nil) {
		return ""
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return ""
		}
	}
	return u.Scheme + "://" + u.Host
}
