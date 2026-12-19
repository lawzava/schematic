package model

import (
	"encoding/json"
	"fmt"
)

// NodeReplaceConfig replaces a node's whole config, which a merge patch
// cannot always do (it cannot set a member to null). It is only valid inside
// ApplyReplacement: a restore uses it so that a node it keeps is never
// removed and re-added, which would drop its notes. It is not part of the
// wire format.
type NodeReplaceConfig struct {
	ID     string          `json:"id"`
	Config json.RawMessage `json:"config"`
}

func (NodeReplaceConfig) Type() string        { return "node.replaceConfig" }
func (NodeReplaceConfig) semantic() bool      { return true }
func (o NodeReplaceConfig) target() string    { return o.ID }
func (o NodeReplaceConfig) touches() []string { return []string{nodeKey(o.ID) + "/config"} }

func (o NodeReplaceConfig) check() error {
	if err := checkRef("node", o.ID); err != nil {
		return err
	}
	return checkObject("config", o.Config)
}

func (o NodeReplaceConfig) apply(a *applier) error {
	if a.rep == nil {
		return fmt.Errorf("%w: node.replaceConfig is only valid in a whole-model replacement", ErrInvalid)
	}
	n, err := a.node(o.ID)
	if err != nil {
		return err
	}
	cfg, _ := parseObject(o.Config) // checked by check()
	o.Config = canonicalJSON(cfg)
	a.resolved = o
	normalized, err := a.validateNode(n, o.Config) // deferred to validateFinal
	if err != nil {
		return err
	}
	if err := a.exec(`UPDATE node SET config = ? WHERE id = ?`, string(normalized), n.id); err != nil {
		return err
	}
	// The whole config is new: its provenance starts over.
	if err := a.exec(`DELETE FROM field_source WHERE owner_id = ?`, n.id); err != nil {
		return err
	}
	leaves, err := a.newConfigLeaves(n.id, cfg, normalized)
	if err != nil {
		return err
	}
	return a.recordNormalized(n.id, map[string]any{}, leaves, o.Config, normalized)
}
