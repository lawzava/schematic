package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"time"

	"github.com/lawzava/schematic/internal/landing"
)

func landingFlags(name string, getenv func(string) string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	return fs, fs.String("data", cmp.Or(getenv("SCHEMATIC_DATA"), "./data"), "waitlist directory")
}

func landingConfig(args []string, getenv func(string) string) (string, string, error) {
	fs, data := landingFlags("landing", getenv)
	fallback := net.JoinHostPort(net.IPv4(127, 0, 0, 1).String(), "8080")
	addr := fs.String("addr", cmp.Or(getenv("SCHEMATIC_ADDR"), fallback), "listen address")
	if err := fs.Parse(args); err != nil {
		return "", "", err
	}
	if fs.NArg() != 0 || *addr == "" || *data == "" {
		return "", "", errors.New("usage: schematic landing [-addr address] [-data directory]")
	}
	return *addr, *data, nil
}

func runLanding(ctx context.Context, args []string, getenv func(string) string) error {
	addr, dir, err := landingConfig(args, getenv)
	if err != nil {
		return err
	}
	site, err := landing.Open(dir)
	if err != nil {
		return err
	}
	defer site.Close()
	srv := &http.Server{
		Addr: addr, Handler: site,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    16 << 10,
	}
	done := make(chan error, 1)
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdown)
	}
}

func runWaitlist(ctx context.Context, args []string, getenv func(string) string, out io.Writer) error {
	fs, data := landingFlags("waitlist", getenv)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *data == "" {
		return errors.New("usage: schematic waitlist [-data directory]")
	}
	return landing.Export(ctx, *data, out)
}
