// Command schematic runs the server: the JSON API and the canvas UI.
package main

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"syscall"

	"github.com/lawzava/schematic/internal/builderaccess"
	"github.com/lawzava/schematic/webui"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := runWithBrowser(ctx, os.Args[1:], os.Getenv, openBrowser); err != nil {
		fmt.Fprintln(os.Stderr, "schematic:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, runOpts ...runOption) error {
	return runWithBrowser(ctx, args, getenv, nil, runOpts...)
}

func runWithBrowser(ctx context.Context, args []string, getenv func(string) string, launch func(string) error, runOpts ...runOption) error {
	if len(args) > 0 && (args[0] == "invite" || args[0] == "recover") {
		if getenv("SCHEMATIC_GUEST_TOKEN") != "" || getenv("SCHEMATIC_OPERATOR_ORIGIN") != "" {
			if args[0] == "recover" {
				return recoverGuest(args[1:], getenv, os.Stdout)
			}
			return fmt.Errorf("guest enrollment requires the operator")
		}
		return enrollment(args[0], args[1:], getenv, os.Stdout)
	}
	if len(args) > 0 && args[0] == "landing" {
		return runLanding(ctx, args[1:], getenv)
	}
	if len(args) > 0 && args[0] == "waitlist" {
		return runWaitlist(ctx, args[1:], getenv, os.Stdout)
	}
	if len(args) > 0 && args[0] == "restore" {
		return runRestore(ctx, args[1:], getenv, os.Stdout)
	}
	if len(args) > 0 && args[0] == "report" {
		return runReport(ctx, args[1:], getenv, os.Stdout)
	}
	var cfg config
	var err error
	if len(args) > 0 && args[0] == "pilot" {
		cfg, err = parsePilot(args[1:], getenv)
	} else {
		cfg, err = parseConfig(args, getenv)
	}
	if err != nil {
		return err
	}
	ver := buildVersion()
	opts := defaultRunOptions()
	for _, o := range runOpts {
		o(&opts)
	}
	log := opts.logger
	log.Info("starting schematic", "version", ver, "addr", cfg.Addr, "data", cfg.DataDir)

	var ui fs.FS = webui.FS()
	if cfg.UIDir != "" {
		log.Info("serving UI from disk", "dir", cfg.UIDir)
		ui = os.DirFS(cfg.UIDir)
	}
	outer, err := cfg.installation()
	if err != nil {
		return err
	}
	if cfg.guest != nil {
		cfg.guest.MaxDailyCalls = guestMaximum(cfg, opts.environ)
	}
	access, err := builderaccess.Open(builderaccess.Config{DataDir: cfg.DataDir, EditorOrigin: cfg.EditorURL, PreviewOrigin: cfg.AppsURL, MCPDigest: cfg.mcpDigest, Guest: cfg.guest, Local: cfg.local})
	if err != nil {
		return err
	}
	defer access.Close()
	if len(cfg.pool) > 0 {
		cfg.invitations, err = cfg.pool.Open(cfg.DataDir)
		if err != nil {
			return err
		}
		defer cfg.invitations.Close()
	}
	if cfg.guest != nil {
		cfg.workspaceLimit = access.DailyCalls
	}
	app, err := newApp(ctx, cfg, ver, ui, opts)
	if err != nil {
		return err
	}
	defer app.close()
	log.Info("model ready", "project", app.project, "editor", cfg.EditorURL)

	servers := outer.servers(cfg, access, app.handler)
	servers[0].RegisterOnShutdown(app.live.Shutdown)
	return serveWorkspace(ctx, servers, func() {
		cfg.browserReady(log, launch)
	})
}
