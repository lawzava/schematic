package static

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/lawzava/schematic/compile"
)

func TestM13NetworkRejectsLoopback(t *testing.T) {
	for _, typ := range []string{"release", "git"} {
		t.Run(typ, func(t *testing.T) {
			var hits atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				_, _ = w.Write(zipData(t, "index.html", "unsafe", 0644))
			}))
			defer srv.Close()
			a := fixture(t, func(o *Options) { o.HTTPClient = srv.Client() })
			src := map[string]string{"type": typ, "url": srv.URL + "/site.zip"}
			if typ == "git" {
				src = map[string]string{"type": typ, "repo": srv.URL + "/repo", "ref": "HEAD", "dir": "."}
			}
			_, err := a.Plan(context.Background(), "draft", []compile.Resource{site(src)})
			if err == nil || hits.Load() != 0 {
				t.Fatalf("loopback reached: err=%v hits=%d", err, hits.Load())
			}
		})
	}
}

func allowTestLoopback(a *Adapter) {
	a.testIPPolicy = func(ip netip.Addr) error {
		if ip.IsLoopback() {
			return nil
		}
		return fmt.Errorf("test fixture only permits loopback")
	}
}

func TestM13NetworkAddressPolicy(t *testing.T) {
	a := fixture(t, nil)
	always := []string{"127.0.0.1", "127.1.2.3", "::1", "::ffff:127.0.0.1", "169.254.169.254", "169.254.0.1", "fe80::1", "fe80::1%lo", "0.0.0.0", "::", "224.0.0.1", "ff02::1", "255.255.255.255"}
	private := []string{"10.0.0.1", "172.16.0.1", "172.31.255.255", "192.168.1.1", "100.64.0.1", "100.127.255.255", "fc00::1", "fdff::1", "::ffff:10.0.0.1"}
	public := []string{"8.8.8.8", "1.1.1.1", "100.63.255.255", "100.128.0.1", "172.15.255.255", "172.32.0.1", "2606:4700:4700::1111"}
	for _, allow := range []bool{false, true} {
		a.opts.AllowPrivateNetworks = allow
		for _, addr := range always {
			if err := a.networkControl("tcp", net.JoinHostPort(addr, "443"), nil); err == nil {
				t.Errorf("allowPrivate=%v accepted %s", allow, addr)
			}
		}
		for _, addr := range private {
			if err := a.networkControl("tcp", net.JoinHostPort(addr, "443"), nil); (err == nil) != allow {
				t.Errorf("allowPrivate=%v %s: %v", allow, addr, err)
			}
		}
		for _, addr := range public {
			if err := a.networkControl("tcp", net.JoinHostPort(addr, "443"), nil); err != nil {
				t.Errorf("public %s: %v", addr, err)
			}
		}
	}
}

func TestM13NetworkRedirectPolicy(t *testing.T) {
	for _, typ := range []string{"release", "git"} {
		for _, reject := range []string{"address", "CheckRedirect", "scheme"} {
			t.Run(typ+"/"+reject, func(t *testing.T) {
				var hits atomic.Int32
				target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
				defer target.Close()
				destination := target.URL + "/repo/info/refs"
				if reject == "scheme" {
					destination = strings.Replace(destination, "https:", "http:", 1)
				}
				var originHits atomic.Int32
				origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					originHits.Add(1)
					http.Redirect(w, r, destination, http.StatusFound)
				}))
				defer origin.Close()
				client := origin.Client()
				checked := 0
				if reject == "CheckRedirect" {
					client.CheckRedirect = func(*http.Request, []*http.Request) error { checked++; return fmt.Errorf("blocked by caller") }
				}
				a := fixture(t, func(o *Options) { o.HTTPClient = client })
				allowTestLoopback(a)
				var dials atomic.Int32
				if reject == "address" {
					a.testIPPolicy = func(netip.Addr) error {
						if dials.Add(1) == 1 {
							return nil
						}
						return fmt.Errorf("forbidden network address after redirect")
					}
				}
				src := map[string]string{"type": "release", "url": origin.URL + "/site.zip"}
				if typ == "git" {
					src = map[string]string{"type": "git", "repo": origin.URL + "/repo", "ref": "HEAD", "dir": "."}
				}
				_, err := a.Plan(context.Background(), "draft", []compile.Resource{site(src)})
				if err == nil || hits.Load() != 0 || originHits.Load() != 1 {
					t.Fatalf("redirect escaped: err=%v origin=%d target=%d", err, originHits.Load(), hits.Load())
				}
				if reject == "CheckRedirect" && checked != 1 {
					t.Fatalf("caller CheckRedirect calls=%d", checked)
				}
				if reject == "address" && dials.Load() != 2 {
					t.Fatalf("resolved IP policy calls=%d", dials.Load())
				}
			})
		}
	}
}

func TestM13NetworkChecksResolvedHostname(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()
	a := fixture(t, func(o *Options) { o.HTTPClient = srv.Client() })
	// A hostname, rather than an IP literal, must reach the same dial-time check.
	raw := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	_, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "release", "url": raw})})
	if err == nil || !strings.Contains(err.Error(), "forbidden network address") || hits.Load() != 0 {
		t.Fatalf("hostname bypass: %v hits=%d", err, hits.Load())
	}
}

func TestM13GitUploadRedirectCannotEscape(t *testing.T) {
	var targetHits, discovery, upload atomic.Int32
	target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { targetHits.Add(1) }))
	defer target.Close()
	pkt := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
	advertisement := pkt("# service=git-upload-pack\n") + "0000" + pkt(strings.Repeat("1", 40)+" HEAD\x00shallow\n") +
		pkt(strings.Repeat("1", 40)+" refs/heads/main\n") + "0000"
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			discovery.Add(1)
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			_, _ = w.Write([]byte(advertisement))
			return
		}
		upload.Add(1)
		http.Redirect(w, r, target.URL+"/repo/git-upload-pack", http.StatusTemporaryRedirect)
	}))
	defer origin.Close()
	a := fixture(t, func(o *Options) { o.HTTPClient = origin.Client() })
	allowTestLoopback(a)
	_, err := a.Plan(context.Background(), "draft", []compile.Resource{site(map[string]string{"type": "git", "repo": origin.URL + "/repo", "ref": "HEAD", "dir": "."})})
	if err == nil || !strings.Contains(err.Error(), "redirect on non-initial request") || targetHits.Load() != 0 || discovery.Load() != 1 || upload.Load() != 1 {
		t.Fatalf("upload redirect escaped: err=%v discovery=%d upload=%d target=%d", err, discovery.Load(), upload.Load(), targetHits.Load())
	}
}
