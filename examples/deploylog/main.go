// Command deploylog drafts a deployment journal in an empty local workspace.
//
// It sends one ordinary change to the editor API of a schematic server on this
// computer. It never publishes, and it refuses a workspace that holds anything.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/lawzava/schematic/ui/form"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "deploylog:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, out io.Writer) error {
	flags := flag.NewFlagSet("deploylog", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	port := flags.Uint("port", 8080, "port of the local editor")
	if err := flags.Parse(args); err != nil {
		return fmt.Errorf("%w (usage: deploylog [-port 8080])", err)
	}
	if flags.NArg() != 0 || *port < 1 || *port > 65535 {
		return errors.New("usage: deploylog [-port 8080], with a port from 1 to 65535")
	}
	e, err := newEditor(*port)
	if err != nil {
		return err
	}
	if err := e.seed(ctx); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Drafted the deployment journal. Nothing is published.\nOpen %s/ and choose Apps, then Preview.\n", e.origin)
	return err
}

// editor is the API of a local workspace, called as its own page calls it.
type editor struct {
	origin string
	client *http.Client
}

func newEditor(port uint) (*editor, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: loopbackOnly}
	return &editor{
		origin: "http://localhost:" + strconv.FormatUint(uint64(port), 10),
		client: &http.Client{
			Jar:           jar, // holds the local session for this run only
			Timeout:       30 * time.Second,
			Transport:     &http.Transport{DialContext: dialer.DialContext}, // no proxy
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

// loopbackOnly runs after name resolution and before the connection.
func loopbackOnly(_, address string, _ syscall.RawConn) error {
	if ap, err := netip.ParseAddrPort(address); err != nil || !ap.Addr().IsLoopback() {
		return errors.New("the editor must run on this computer")
	}
	return nil
}

func (e *editor) seed(ctx context.Context) error {
	access, err := e.call(ctx, http.MethodGet, "/api/access/session", nil, nil)
	if err != nil {
		return err
	}
	if access.Get("X-Schematic-Access") != "local" {
		return errors.New("this is not a local workspace: start schematic with -auth local and a new data directory")
	}
	var project struct {
		ID       string
		Revision *int64
	}
	if _, err := e.call(ctx, http.MethodGet, "/api/project", nil, &project); err != nil {
		return err
	}
	if project.ID == "" || project.Revision == nil {
		return errors.New("the server did not name a project and its revision")
	}
	path := "/api/projects/" + url.PathEscape(project.ID)
	var snap struct {
		Project                   string
		Revision                  *int64
		Nodes, Edges, Layout, Ink []json.RawMessage
		Notes                     map[string]json.RawMessage
	}
	if _, err := e.call(ctx, http.MethodGet, path+"/snapshot", nil, &snap); err != nil {
		return err
	}
	if snap.Project != project.ID || snap.Revision == nil {
		return errors.New("the server did not answer with a snapshot of this workspace, so nothing was changed")
	}
	// A revision above 0 means blocks existed once and may still be live.
	if *project.Revision != 0 || *snap.Revision != 0 ||
		len(snap.Nodes)+len(snap.Edges)+len(snap.Layout)+len(snap.Ink)+len(snap.Notes) != 0 {
		return errors.New("the workspace is not empty, so nothing was changed: start schematic with a new data directory")
	}
	// The base revision only guards fields that this change touches. The server
	// still accepts it if someone adds other blocks after the check above, so
	// the README says to run this command alone.
	change, err := form.BuildChange("deploylog-"+rand.Text(), rand.Text(), *snap.Revision, journal(idSource())...)
	if err != nil {
		return err
	}
	if _, err := e.call(ctx, http.MethodPost, path+"/changes", change, nil); err != nil {
		return fmt.Errorf("%w (check the canvas before you run this again)", err)
	}
	return nil
}

func (e *editor) call(ctx context.Context, method, path string, body []byte, out any) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, method, e.origin+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if method == http.MethodPost {
		req.Header.Set("Origin", e.origin)
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("cannot reach the local editor: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s %s answered %d", method, path, resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out); err != nil {
			return nil, fmt.Errorf("%s %s did not answer with the expected JSON: %w", method, path, err)
		}
	}
	return resp.Header, nil
}

// idSource makes IDs in the ULID form that the model requires. The counter
// keeps them in creation order; the rest is 100 random bits.
func idSource() func() string {
	const alphabet = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
	n := 0
	return func() string {
		n++
		var random [20]byte
		rand.Read(random[:]) // never fails
		for i, b := range random {
			random[i] = alphabet[b&31]
		}
		return fmt.Sprintf("%06d%s", n, random[:])
	}
}
