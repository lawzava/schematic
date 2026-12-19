package main

import (
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

func (c config) browserReady(log *slog.Logger, launch func(string) error) {
	if !c.local {
		return
	}
	url := c.EditorURL + "/"
	log.Info("open Schematic locally", "url", url)
	if launch != nil {
		if err := launch(url); err != nil {
			log.Warn("open the editor manually", "url", url, "error", err)
		}
	}
}

func browserOpener(platform string, getenv func(string) string) string {
	for _, k := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY", "CI", "HEADLESS"} {
		if getenv(k) != "" {
			return ""
		}
	}
	switch platform {
	case "linux":
		if getenv("DISPLAY") != "" || getenv("WAYLAND_DISPLAY") != "" {
			return "xdg-open"
		}
	case "darwin":
		if getenv("TERM_PROGRAM") != "" {
			return "/usr/bin/open"
		}
	case "windows":
		if strings.EqualFold(getenv("SESSIONNAME"), "Console") {
			return "explorer.exe"
		}
	}
	return ""
}

func openBrowser(url string) error {
	opener := browserOpener(runtime.GOOS, os.Getenv)
	if opener == "" {
		return nil
	}
	cmd := exec.Command(opener, url)
	if err := cmd.Start(); err != nil {
		return err
	}
	// Some launchers wait for the browser to exit.
	go cmd.Wait()
	return nil
}
