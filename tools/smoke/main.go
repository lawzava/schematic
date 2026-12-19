// Command smoke loads the UI at three viewports with playwright-cli and
// checks the test hook. Use a running server or start a disposable local
// installation per viewport and register with a real invite and virtual passkey.
//
//	go run ./tools/smoke -url http://localhost:8080/ -out $TMPDIR/smoke [-fit]
//	go run ./tools/smoke -local-binary ./schematic -ui-dir ./ui-dist -out $TMPDIR/smoke
//
// It prints one PASS or FAIL line per viewport and exits nonzero on any
// failure. Chrome cannot start inside some sandboxes; run it unsandboxed.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/lawzava/schematic/ui/camera"
)

type viewport struct {
	Name  string
	W, H  int
	Touch bool
	DPR   float64
}

var viewports = []viewport{
	{"desktop", 1440, 900, false, 1},
	{"tablet", 1280, 800, true, 2},
	{"phone", 390, 844, true, 3},
}

type blockPos struct {
	ID string  `json:"id"`
	X  float64 `json:"x"`
	Y  float64 `json:"y"`
	W  float64 `json:"w"`
	H  float64 `json:"h"`
}

// bounds is a rectangle of the hook: top left and size.
type bounds struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// cameraPos is the hook's camera; only the zoom is read.
type cameraPos struct {
	Zoom float64 `json:"zoom"`
}

// state is window.__schematic.
type state struct {
	FirstFrameMs float64    `json:"firstFrameMs"`
	Frames       int        `json:"frames"`
	Version      string     `json:"version"`
	Blocks       []blockPos `json:"blocks"`
	PointerTypes []string   `json:"pointerTypes"`
	Errors       []string   `json:"errors"`
	Revision     int64      `json:"revision"`
	// BlockCount is nil when the page does not report it.
	BlockCount *int   `json:"blockCount"`
	Live       string `json:"live"`
	// CameraBounds is the world rectangle the free canvas shows; nil when
	// the page does not report it.
	CameraBounds *bounds `json:"cameraBounds"`
	// Camera is nil when the page does not report it.
	Camera *cameraPos `json:"camera"`
}

// fitProblems lists each block that is not fully inside cameraBounds: the
// -fit check of issue #72. When the blocks cannot all fit, so the camera
// sits at camera.ReadableZoom, it asks instead for at least one whole block
// and no sliver: a block of which less than half shows (judge finding on
// #101, the phone).
func fitProblems(st state) []string {
	c := st.CameraBounds
	if c == nil {
		return []string{"page does not report cameraBounds"}
	}
	view := camera.Rect{X0: c.X, Y0: c.Y, X1: c.X + c.W, Y1: c.Y + c.H}
	var p, slivers []string
	whole := 0
	for _, b := range st.Blocks {
		r := camera.Rect{X0: b.X, Y0: b.Y, X1: b.X + b.W, Y1: b.Y + b.H}
		desc := fmt.Sprintf("block %s (%.0f,%.0f %.0fx%.0f)", b.ID, b.X, b.Y, b.W, b.H)
		switch {
		case camera.Whole(r, view):
			whole++
		case camera.Sliver(r, view):
			slivers = append(slivers, desc+" shows only a sliver")
			p = append(p, desc+" is outside the visible canvas")
		default:
			p = append(p, desc+" is outside the visible canvas")
		}
	}
	if len(p) == 0 {
		return nil
	}
	where := fmt.Sprintf(" (%.0f,%.0f %.0fx%.0f)", c.X, c.Y, c.W, c.H)
	if st.Camera != nil && st.Camera.Zoom <= camera.ReadableZoom+1e-9 {
		if whole == 0 {
			slivers = append(slivers, "no block is whole in the visible canvas")
		}
		for i := range slivers {
			slivers[i] += where
		}
		return slivers
	}
	for i := range p {
		p[i] += where
	}
	return p
}

// ready says the page has drawn a frame, has its version, has the event
// stream open (which the UI opens only after the first snapshot is applied)
// and has drawn the model it counted. The wait script in waitForFrame states
// the same condition in the browser.
func ready(st state) bool {
	return st.FirstFrameMs > 0 && st.Version != "" && st.Live == "open" &&
		st.Revision >= 0 && st.BlockCount != nil && *st.BlockCount == len(st.Blocks)
}

func passLine(label string, st state, shot string) string {
	n := -1
	if st.BlockCount != nil {
		n = *st.BlockCount
	}
	return fmt.Sprintf("PASS %s first-frame=%.0fms frames=%d version=%s blockCount=%d revision=%d screenshot=%s",
		label, st.FirstFrameMs, st.Frames, st.Version, n, st.Revision, shot)
}

func playwrightConfig(v viewport) ([]byte, error) {
	return json.MarshalIndent(map[string]any{
		"browser": map[string]any{
			"browserName":   "chromium",
			"launchOptions": map[string]any{"headless": true},
			"contextOptions": map[string]any{
				"viewport":          map[string]int{"width": v.W, "height": v.H},
				"hasTouch":          v.Touch,
				"isMobile":          v.Touch,
				"deviceScaleFactor": v.DPR,
			},
		},
	}, "", "  ")
}

var errorsRE = regexp.MustCompile(`Errors: (\d+)`)

// errorCount reads the summary line of `playwright-cli console`.
func errorCount(out string) (int, error) {
	m := errorsRE.FindStringSubmatch(out)
	if m == nil {
		return 0, fmt.Errorf("cannot read console summary from %q", strings.TrimSpace(out))
	}
	return strconv.Atoi(m[1])
}

// parseState decodes the --raw output of run-code, a JSON string holding
// JSON.
func parseState(out string) (state, error) {
	var s string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &s); err != nil {
		return state{}, fmt.Errorf("unexpected run-code output %q: %w", strings.TrimSpace(out), err)
	}
	var st state
	if err := json.Unmarshal([]byte(s), &st); err != nil {
		return state{}, fmt.Errorf("window.__schematic is not JSON: %w", err)
	}
	return st, nil
}

func problems(st state, consoleErrors int) []string {
	var p []string
	if st.FirstFrameMs <= 0 {
		p = append(p, "no first frame")
	}
	if st.Version == "" || st.Version == "unknown" {
		p = append(p, fmt.Sprintf("build version missing (%q)", st.Version))
	}
	if len(st.Blocks) == 0 {
		p = append(p, "no blocks reported")
	}
	if len(st.Errors) > 0 {
		p = append(p, "page errors: "+strings.Join(st.Errors, " | "))
	}
	if consoleErrors > 0 {
		p = append(p, fmt.Sprintf("%d console errors", consoleErrors))
	}
	return p
}

// waitForFrame is the Playwright snippet: wait until ready() would hold (first
// frame, version, event stream open, model drawn), then return the hook as a
// JSON string.
const waitForFrame = `async page => {
  await page.waitForFunction(() => { const s = window.__schematic; return !!s && s.firstFrameMs > 0 && s.version !== '' && s.live === 'open' && s.revision >= 0 && typeof s.blockCount === 'number' && s.blockCount === s.blocks.length; }, null, {timeout: %d});
  return JSON.stringify(await page.evaluate(() => window.__schematic));
}`

type cli struct {
	session string
	dir     string // working directory; playwright-cli writes .playwright-cli here
}

func (c cli) run(ctx context.Context, args ...string) (string, error) {
	full := append([]string{"-s=" + c.session}, args...)
	cmd := exec.CommandContext(ctx, "playwright-cli", full...)
	cmd.Dir = c.dir
	var buf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &buf, &buf
	err := cmd.Run()
	if err != nil {
		return buf.String(), fmt.Errorf("playwright-cli %s: %w\n%s", strings.Join(args[:min(len(args), 1)], " "), err, buf.String())
	}
	return buf.String(), nil
}

// check drives one viewport. The returned state is valid when err is nil or
// when the page loaded but failed checks.
func check(ctx context.Context, c cli, url, outDir string, v viewport, wait time.Duration, fit bool, local installation) (st state, shot string, probs []string, err error) {
	cfgPath := filepath.Join(outDir, v.Name+".playwright.json")
	cfg, err := playwrightConfig(v)
	if err != nil {
		return st, "", nil, err
	}
	if err := os.WriteFile(cfgPath, cfg, 0o644); err != nil {
		return st, "", nil, err
	}
	var registration string
	if local.binary != "" {
		data, err := os.MkdirTemp("", "schematic-smoke-")
		if err != nil {
			return st, "", nil, err
		}
		defer os.RemoveAll(data)
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		server, editor, err := localServer(ctx, local.binary, data, local.ui)
		if err != nil {
			return st, "", nil, err
		}
		url = editor
		registration, err = inviteFile(ctx, local.binary, data)
		if err != nil {
			return st, "", nil, err
		}
		if err := server.Start(); err != nil {
			return st, "", nil, err
		}
		defer func() { cancel(); server.Wait() }()
		if err := waitServer(ctx, url); err != nil {
			return st, "", nil, err
		}
	}
	// Close only our own session, whatever happens.
	defer func() { _, _ = c.run(context.WithoutCancel(ctx), "close") }()

	if _, err := c.run(ctx, "open", url, "--config="+cfgPath); err != nil {
		return st, "", nil, err
	}
	if registration != "" {
		if err := c.onboard(ctx, v.Name, registration); err != nil {
			return st, "", nil, err
		}
	}
	out, err := c.run(ctx, "--raw", "run-code", fmt.Sprintf(waitForFrame, wait.Milliseconds()))
	if err != nil {
		return st, "", []string{"page never reported a first frame: " + firstLine(err.Error())}, nil
	}
	if st, err = parseState(out); err != nil {
		return st, "", nil, err
	}
	shot = filepath.Join(outDir, v.Name+".png")
	if _, err := c.run(ctx, "screenshot", "--filename="+shot); err != nil {
		return st, "", nil, err
	}
	cons, err := c.run(ctx, "console", "error")
	if err != nil {
		return st, shot, nil, err
	}
	n, err := errorCount(cons)
	if err != nil {
		return st, shot, nil, err
	}
	probs = problems(st, n)
	if fit {
		probs = append(probs, fitProblems(st)...)
	}
	return st, shot, probs, nil
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}

func main() {
	url := flag.String("url", "http://localhost:8080/", "base URL of a running server")
	var local installation
	flag.StringVar(&local.binary, "local-binary", "", "start this schematic binary per viewport (requires -ui-dir, excludes -url)")
	flag.StringVar(&local.ui, "ui-dir", "", "built UI directory for -local-binary")
	out := flag.String("out", "", "output directory for screenshots (required)")
	session := flag.String("session", "schematic-smoke", "playwright-cli session name; only this session is closed")
	wait := flag.Duration("wait", 30*time.Second, "how long to wait for the first frame")
	fit := flag.Bool("fit", false, "also require every block to lie fully inside the visible canvas (cameraBounds, issue #72)")
	flag.Parse()
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "url" && local.binary != "" {
			fmt.Fprintln(os.Stderr, "smoke: choose -url or -local-binary, not both")
			os.Exit(2)
		}
	})
	if (local.binary == "") != (local.ui == "") {
		fmt.Fprintln(os.Stderr, "smoke: supply -local-binary and -ui-dir together")
		os.Exit(2)
	}
	if *out == "" {
		fmt.Fprintln(os.Stderr, "smoke: -out is required")
		os.Exit(2)
	}
	dir, err := filepath.Abs(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, "smoke:", err)
		os.Exit(2)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "smoke:", err)
		os.Exit(2)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	c := cli{session: *session, dir: dir}
	failed := false
	for _, v := range viewports {
		st, shot, probs, err := check(ctx, c, *url, dir, v, *wait, *fit, local)
		label := fmt.Sprintf("%s %dx%d", v.Name, v.W, v.H)
		switch {
		case err != nil:
			failed = true
			fmt.Printf("FAIL %s: %v\n", label, err)
		case len(probs) > 0:
			failed = true
			fmt.Printf("FAIL %s first-frame=%.0fms: %s (screenshot %s)\n", label, st.FirstFrameMs, strings.Join(probs, "; "), shot)
		default:
			fmt.Println(passLine(label, st, shot))
		}
	}
	if failed {
		os.Exit(1)
	}
}
