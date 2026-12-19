package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type installation struct{ binary, ui string }

func localCommand(ctx context.Context, binary, data string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, binary, args...)
	// Without HOME, Caddy can write its instance UUID in the working directory.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + data}
	return cmd
}

func localServer(ctx context.Context, binary, data, ui string) (*exec.Cmd, string, error) {
	var args []string
	var editor string
	for _, flag := range []string{"-addr", "-apps-addr", "-prod-addr"} {
		ln, err := net.Listen("tcp4", "localhost:0")
		if err != nil {
			return nil, "", err
		}
		defer ln.Close() // Reserve all three ports together.
		args = append(args, flag, ln.Addr().String())
		if flag == "-addr" {
			editor = fmt.Sprintf("http://localhost:%d/", ln.Addr().(*net.TCPAddr).Port)
		}
	}
	args = append(args, "-data", data, "-ui-dir", ui)
	return localCommand(ctx, binary, data, args...), editor, nil
}

func waitServer(ctx context.Context, editor string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	client := http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, editor+"api/ready", nil)
	if err != nil {
		return err
	}
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("local server not ready: %w", ctx.Err())
		case <-tick.C:
		}
	}
}

// Keep the invite out of argv, screenshots and diagnostics. Only the private
// temporary installation holds the Playwright expression with the code.
func inviteFile(ctx context.Context, binary, data string) (string, error) {
	out, err := localCommand(ctx, binary, data, "invite", "-data", data).Output()
	if err != nil {
		return "", fmt.Errorf("issue local invite: %w", err)
	}
	code := strings.TrimSpace(string(out))
	if code == "" {
		return "", errors.New("empty local invite")
	}
	path := filepath.Join(data, "register")
	expr := fmt.Sprintf(`async page => {await page.locator("#sc-invite").fill(%q);await page.locator("#sc-sign-in").click()}`, code)
	return path, os.WriteFile(path, []byte(expr), 0600)
}

const virtualPasskey = `async page => {const c=await page.context().newCDPSession(page);await c.send("WebAuthn.enable");await c.send("WebAuthn.addVirtualAuthenticator",{options:{protocol:"ctap2",transport:"internal",hasResidentKey:true,hasUserVerification:true,isUserVerified:true,automaticPresenceSimulation:true}})}`

func (c cli) onboard(ctx context.Context, name, registration string) error {
	for _, step := range []struct{ label, code string }{
		{"passkey", virtualPasskey},
		{"signin", `async page => await page.locator("#sc-sign-in").waitFor()`},
		{"invite", `async page => await page.locator("#sc-access button[type=button]").click()`},
		{"register", "--filename=" + registration},
		{"starter", `async page => await page.getByRole("form",{name:"Build your first app"}).waitFor()`},
		{"apps", `async page => {await page.getByRole("button",{name:"Create poll"}).click();await page.locator("#sc-apps").waitFor()}`},
		{"account", `async page => {await page.locator("#sc-apps-close").click();await page.locator("#sc-more-toggle").click();await page.locator("#sc-account-toggle").click();await page.locator("#sc-account").waitFor()}`},
		{"close", `async page => {await page.locator("#sc-account-close").click();await page.locator("#sc-account").waitFor({state:"hidden"})}`},
	} {
		out, err := c.run(ctx, "run-code", step.code)
		if err != nil || strings.Contains(out, "### Error") {
			return fmt.Errorf("local onboarding failed at %s", step.label)
		}
		switch step.label {
		case "signin", "starter", "apps", "account":
			shot := filepath.Join(c.dir, name+"-"+step.label+".png")
			if out, err := c.run(ctx, "screenshot", "--filename="+shot); err != nil || strings.Contains(out, "### Error") {
				return fmt.Errorf("local screenshot failed at %s", step.label)
			}
		}
	}
	return nil
}
