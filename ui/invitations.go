package main

import (
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Only accept a single canonical rand.Text fragment. Discard mixed fragments
// rather than passing their contents to either invitation flow.
func joinFragment(hash string) (string, bool) {
	raw := strings.TrimPrefix(hash, "#")
	for _, field := range strings.Split(raw, "&") {
		key, _, _ := strings.Cut(field, "=")
		if key == "join" {
			token, ok := strings.CutPrefix(raw, "join=")
			if ok && len(token) == 26 && strings.Trim(token, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") == "" {
				return token, true
			}
			return "", true
		}
	}
	return "", false
}

func guestDestination(origin, home string) bool {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || origin != "https://"+u.Host || u.User != nil {
		return false
	}
	return !strings.EqualFold(strings.TrimSuffix(origin, ":443"), strings.TrimSuffix(home, ":443"))
}

func joinFailure(code string) string {
	switch code {
	case "invalid":
		return "This link is invalid. Ask for a new invitation."
	case "inactive":
		return "This invitation has expired or was revoked. Ask for a new link."
	case "full":
		return "This invitation is full. Ask for a new link."
	case "capacity":
		return "No workspaces are available. Ask the person who invited you for more space."
	case "suspended":
		return "Your workspace is suspended. Ask the person who invited you to resume access."
	case "retired":
		return "This workspace has been retired. Ask for a new invitation."
	case "cookie":
		return "Allow cookies, reopen the invitation and try again."
	case "busy":
		return "Too many join requests. Wait a minute and try again."
	default:
		return "Could not reach your workspace. Please try again in this browser."
	}
}

type invitationLink struct {
	ID, Label        string
	MaxUses, Uses    int
	ExpiresAt        time.Time
	Revoked, Expired bool
}

func (l invitationLink) state() string {
	switch {
	case l.Revoked:
		return "Revoked"
	case l.Expired:
		return "Expired"
	case l.MaxUses > 0 && l.Uses >= l.MaxUses:
		return "Full"
	default:
		return "Active"
	}
}

func (l invitationLink) usage() string {
	if l.MaxUses == 0 {
		return fmt.Sprintf("%d used · all available", l.Uses)
	}
	return fmt.Sprintf("%d of %d used", l.Uses, l.MaxUses)
}

type invitationMember struct {
	ID, Name, Origin, LinkID, State string
	DailyCalls, MaxDailyCalls       int
}

type invitationDashboard struct {
	Capacity struct{ Total, Available int }
	Links    []invitationLink
	Members  []invitationMember
}
