package invitations

import (
	"context"
	"time"
)

type Dashboard struct {
	Links    []Link   `json:"links"`
	Members  []Member `json:"members"`
	Capacity struct {
		Available int `json:"available"`
		Total     int `json:"total"`
	} `json:"capacity"`
}

type Link struct {
	ID        string    `json:"id"`
	Label     string    `json:"label"`
	Uses      int       `json:"uses"`
	MaxUses   int       `json:"maxUses"`
	ExpiresAt time.Time `json:"expiresAt"`
	Revoked   bool      `json:"revoked"`
	Expired   bool      `json:"expired"`
}
type Member struct {
	ID            string `json:"id"`
	LinkID        string `json:"linkId"`
	Name          string `json:"name"`
	Origin        string `json:"origin"`
	State         string `json:"state"`
	DailyCalls    int    `json:"dailyCalls"`
	MaxDailyCalls int    `json:"maxDailyCalls"`
	assignment    string
}

// Snapshot the local roster before doing network I/O. Never infer a
// successful enrollment or a spending limit from a local reservation.
func (s *Service) dashboard(ctx context.Context) (any, string) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, unavailable
	}
	defer tx.Rollback()
	var d Dashboard
	links := map[string]int{}
	rows, err := tx.QueryContext(ctx, "SELECT id,label,max_uses,expires,revoked FROM links ORDER BY rowid DESC")
	if err != nil {
		return nil, unavailable
	}
	defer rows.Close()
	for rows.Next() {
		var link Link
		var expires int64
		if rows.Scan(&link.ID, &link.Label, &link.MaxUses, &expires, &link.Revoked) != nil {
			return nil, unavailable
		}
		link.ExpiresAt = time.Unix(expires, 0).UTC()
		link.Expired = !link.ExpiresAt.After(s.now())
		links[link.ID] = len(d.Links)
		d.Links = append(d.Links, link)
	}
	if rows.Err() != nil {
		return nil, unavailable
	}
	members := map[string]int{}
	rows, err = tx.QueryContext(ctx, "SELECT id,link,name,origin,assignment FROM members ORDER BY rowid DESC")
	if err != nil {
		return nil, unavailable
	}
	defer rows.Close()
	for rows.Next() {
		m := Member{State: "unreachable"}
		if rows.Scan(&m.ID, &m.LinkID, &m.Name, &m.Origin, &m.assignment) != nil {
			return nil, unavailable
		}
		i, ok := links[m.LinkID]
		if !ok {
			return nil, unavailable
		}
		d.Links[i].Uses++
		members[m.Origin] = len(d.Members)
		d.Members = append(d.Members, m)
	}
	if rows.Err() != nil || tx.Commit() != nil {
		return nil, unavailable
	}
	var origins []string
	for origin := range s.keys {
		origins = append(origins, origin)
	}
	d.Capacity.Total = len(origins)
	results := s.probe(ctx, origins)
	for range origins {
		p := <-results
		if i, ok := members[p.origin]; ok {
			m := &d.Members[i]
			if m.assignment == p.Assignment {
				m.State, m.DailyCalls, m.MaxDailyCalls = p.State, p.DailyCalls, p.MaxDailyCalls
			} else if p.State == "available" {
				m.State = "reserved"
			}
		} else if p.State == "available" {
			d.Capacity.Available++
		}
	}
	return d, ""
}
