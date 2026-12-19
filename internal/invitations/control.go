// Package invitations manages an operator's fixed pool of isolated guest installations.
package invitations

import (
	"bytes"
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"time"
)

type Slot struct {
	Origin string `json:"origin"`
	Token  string `json:"token"`
}
type Pool []Slot

func controlClient() *http.Client {
	return &http.Client{
		Transport:     &http.Transport{MaxConnsPerHost: 8, IdleConnTimeout: 30 * time.Second, MaxResponseHeaderBytes: 8192, DisableCompression: true},
		Timeout:       3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type command struct {
	Action     string `json:"action"`
	Assignment string `json:"assignment"`
	DailyCalls int    `json:"dailyCalls"`
}
type status struct {
	Assignment    string `json:"assignment"`
	State         string `json:"state"`
	DailyCalls    int    `json:"dailyCalls"`
	MaxDailyCalls int    `json:"maxDailyCalls"`
	Invite        string `json:"invite"`
}

// Only pool configuration may select an upstream. No browser headers, proxy
// environment, redirects or guest-supplied URLs participate in this exchange.
func (s *Service) control(ctx context.Context, origin string, in command) (status, string) {
	token, ok := s.keys[origin]
	if !ok {
		return status{}, unavailable
	}
	data, err := json.Marshal(in)
	if err != nil {
		return status{}, unavailable
	}
	req, err := http.NewRequestWithContext(ctx, "POST", origin+"/api/guest/control", bytes.NewReader(data))
	if err != nil {
		return status{}, unavailable
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return status{}, unavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == 409 || resp.StatusCode == 400 {
		return status{}, "conflict"
	}
	if resp.StatusCode != 200 {
		return status{}, unavailable
	}
	data, err = io.ReadAll(io.LimitReader(resp.Body, 2049))
	var out status
	if err != nil || len(data) > 2048 || json.Unmarshal(data, &out, json.RejectUnknownMembers(true)) != nil || out.DailyCalls < 0 || out.DailyCalls > out.MaxDailyCalls {
		return status{}, unavailable
	}
	switch out.State {
	case "available":
		if out.Assignment != "" {
			return status{}, unavailable
		}
	case "pending", "joined", "suspended", "retired":
		if out.Assignment == "" {
			return status{}, unavailable
		}
	default:
		return status{}, unavailable
	}
	if in.Action != "status" && out.Assignment != in.Assignment {
		return status{}, unavailable
	}
	if in.Action == "assign" && (out.State != "pending" || !randomText(out.Invite) || out.Invite == in.Assignment) {
		return status{}, unavailable
	}
	return out, ""
}

type probe struct {
	origin string
	status
}

// Keep slow guests off the allocation path for healthy siblings. A buffered
// channel lets workers finish even when the caller takes just one result.
func (s *Service) probe(ctx context.Context, origins []string) <-chan probe {
	results := make(chan probe, len(origins))
	for _, origin := range origins {
		go func() {
			var result status
			select {
			case s.probes <- struct{}{}:
				result, _ = s.control(ctx, origin, command{Action: "status"})
				<-s.probes
			case <-ctx.Done():
			}
			results <- probe{origin, result}
		}()
	}
	return results
}
