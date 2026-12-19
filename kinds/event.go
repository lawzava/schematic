package kinds

import (
	"encoding/json"

	"github.com/lawzava/schematic/model"
)

func eventTrigger(d Definition) Definition {
	d.Check = func(n model.Node, m ModelView) []Problem {
		var cfg struct{ Source string }
		if err := json.Unmarshal(n.Config, &cfg); err != nil {
			return []Problem{{NodeID: n.ID, Message: "Cannot read event source."}}
		}
		// An unconfigured trigger is valid while being drawn. Once selected, source
		// is a block ID, never a slug, and must have an events edge from its logic.
		if cfg.Source == "" {
			return nil
		}
		if target, ok := m.Node(cfg.Source); ok && target.ParentID == "" {
			for _, e := range m.Edges() {
				if e.FromNode == n.ParentID && e.FromPort == "events" && e.ToNode == cfg.Source && e.ToPort == "events" {
					return nil
				}
			}
		}
		return []Problem{{NodeID: n.ID, Path: "/source", Message: "Event source must name a connected block on the parent logic's events port."}}
	}
	return d
}
