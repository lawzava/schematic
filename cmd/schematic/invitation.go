package main

import (
	"encoding/json/v2"
	"errors"
	"io"
	"net/url"
	"os"
	"strings"

	"github.com/lawzava/schematic/internal/builderaccess"
	"github.com/lawzava/schematic/internal/invitations"
)

// Keep file paths, parse errors and control credentials out of startup logs.
func (c *config) configurePool(path string, getenv func(string) string) error {
	invalid := errors.New("SCHEMATIC_INVITE_POOL requires hosted mode and a private 0600 JSON file of distinct guest editors and tokens")
	info, err := os.Lstat(path)
	if !c.Hosted || err != nil || info.Mode() != 0600 {
		return invalid
	}
	f, err := os.Open(path)
	if err != nil {
		return invalid
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) || actual.Mode() != 0600 {
		return invalid
	}
	const size = 64 << 10
	data, err := io.ReadAll(io.LimitReader(f, size+1))
	var pool invitations.Pool
	if err != nil || len(data) > size || json.Unmarshal(data, &pool, json.RejectUnknownMembers(true)) != nil || len(pool) == 0 || len(pool) > 64 {
		return invalid
	}
	hosts := map[string]bool{}
	keys := map[string]bool{getenv("SCHEMATIC_MCP_TOKEN"): true, strings.TrimSpace(getenv("SCHEMATIC_OPENAI_API_KEY")): true}
	for _, slot := range pool {
		// Apply the guest's own canonical DNS, credential and host separation rules.
		if _, err := builderaccess.NewGuestConfig(slot.Token, slot.Origin, c.EditorURL, c.AppsURL, c.ProdURL); err != nil {
			return invalid
		}
		u, _ := url.Parse(slot.Origin)
		if hosts[u.Hostname()] || keys[slot.Token] {
			return invalid
		}
		hosts[u.Hostname()] = true
		keys[slot.Token] = true
	}
	c.pool = pool
	return nil
}
