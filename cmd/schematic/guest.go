package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/lawzava/schematic/internal/builderaccess"
)

func recoverGuest(args []string, getenv func(string) string, out io.Writer) error {
	fs := flag.NewFlagSet("recover", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	dir := fs.String("data", getenv("SCHEMATIC_DATA"), "workspace directory")
	confirmed := fs.Bool("confirm-identity", false, "manually verified the builder's identity")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *dir == "" {
		return errors.New("usage: schematic recover -data <workspace directory>")
	}
	if !*confirmed {
		return errors.New("manually verify the builder's identity outside Schematic, then pass -confirm-identity to revoke all passkeys and sessions")
	}
	code, err := builderaccess.RecoverGuest(*dir)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, code)
	return err
}

func (c *config) configureGuest(getenv func(string) string) error {
	token, operator := getenv("SCHEMATIC_GUEST_TOKEN"), getenv("SCHEMATIC_OPERATOR_ORIGIN")
	if token == "" && operator == "" {
		return nil
	}
	if !c.Hosted || getenv("SCHEMATIC_INVITE_POOL") != "" {
		return errors.New("guest requires hosted mode without an invitation pool")
	}
	guest, err := builderaccess.NewGuestConfig(token, operator, c.EditorURL, c.AppsURL, c.ProdURL)
	if err != nil {
		return err
	}
	c.guest = guest
	c.mcpDigest = [32]byte{}
	return nil
}
