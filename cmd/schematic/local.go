package main

import (
	"errors"
	"flag"
	"net/netip"
)

func managedSettings(getenv func(string) string) bool {
	for _, key := range []string{
		"SCHEMATIC_GUEST_TOKEN", "SCHEMATIC_OPERATOR_ORIGIN", "SCHEMATIC_INVITE_POOL",
		"SCHEMATIC_PILOT_HOST", "SCHEMATIC_PILOT_PORTS", "SCHEMATIC_PILOT_PASSWORD", "SCHEMATIC_PILOT_PASSWORD_SHA256",
	} {
		if getenv(key) != "" {
			return true
		}
	}
	return false
}

func flagSet(fs *flag.FlagSet, name string) bool {
	set := false
	fs.Visit(func(f *flag.Flag) { set = set || f.Name == name })
	return set
}

func (c *config) configureLocal(managed bool) error {
	if managed || c.Hosted || c.EditorURL != "" || c.AppsURL != "" || c.ProdURL != "" {
		return errors.New("local access requires a standalone workspace with default browser origins")
	}
	listeners := []string{c.Addr, c.AppsAddr}
	if c.ProdAddr != "" {
		listeners = append(listeners, c.ProdAddr)
	}
	ports := make(map[uint16]bool)
	for _, listen := range listeners {
		ap, err := netip.ParseAddrPort(listen)
		// Browser origins use localhost, not arbitrary aliases in the loopback range.
		if err != nil || ap.Addr().String() != "127.0.0.1" && ap.Addr().String() != "::1" ||
			ap.Port() == 0 || ap.Port() == 80 || ports[ap.Port()] {
			return errors.New("local access requires 127.0.0.1 or [::1] listeners with distinct explicit ports other than 80")
		}
		ports[ap.Port()] = true
	}
	return nil
}
