package launchmodel

import (
	"encoding/json"
	"errors"

	"github.com/lawzava/schematic/ui/form"
	"github.com/lawzava/schematic/ui/starter"
)

// Page identifies the exact response shown when editing began.
type Page struct {
	Parent, ID, Kind, Text string
	body                   string
}

// KeepDraft preserves even a reversion until the previous save is settled.
func (p Page) KeepDraft(text, unconfirmed string) bool {
	return text != p.Text || unconfirmed != ""
}

func FindPage(m form.Model, parent string) Page {
	var page Page
	if b := m.Nodes[parent]; b.Kind != "logic" || b.Parent != "" {
		return page
	}
	for _, step := range m.Nodes {
		if step.Parent != parent || step.Kind != "step.respond" {
			continue
		}
		var config struct {
			Body string `json:"body"`
		}
		if json.Unmarshal(step.Config, &config) != nil {
			continue
		}
		if kind, text, ok := starter.PageText(config.Body); ok {
			if page.ID != "" {
				return Page{} // no unambiguous target
			}
			page = Page{parent, step.ID, kind, text, config.Body}
		}
	}
	return page
}

func (p Page) Edit(m form.Model, text string) ([]form.Op, error) {
	if p.ID == "" || FindPage(m, p.Parent) != p {
		return nil, errors.New("The page changed elsewhere. Discard your edit to see the latest version.")
	}
	body, err := starter.WithPageText(p.body, text)
	if err != nil {
		return nil, err
	}
	patch, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return nil, err
	}
	return []form.Op{form.Configure(p.ID, patch)}, nil
}
