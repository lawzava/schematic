package logic

import (
	"context"
	"errors"
	"fmt"
)

// callOutbound makes one send or request over the edge to an integration
// block. It is the single place where a step or a code node reaches an
// integration preset, and the presets reach runtime/egress only, so draft
// policy (capture, allowlist, redaction, prod refusal) applies to both. The
// edge is the permission: the caller already resolved link from the logic
// block's links, so a block without the edge never gets here and no
// credential is looked up for it.
//
// The preset (runtime/integration) decides what the block fixes (the sender
// of an email, the base URL and the authentication of an HTTP API) and what
// the input may set. The input is bounded here like any payload.
func (rs *runState) callOutbound(ctx context.Context, link Link, action string, in map[string]any) (any, error) {
	if rs.e.cfg.Egress == nil {
		return nil, errors.New("outbound calls are not available: this server has no egress")
	}
	if link.Kind != "integration" {
		return nil, fmt.Errorf("%s is not an integration block", link.Slug)
	}
	preset, ok := rs.m.Integrations[link.Target]
	if !ok {
		return nil, fmt.Errorf("integration block %q is not applied yet", link.Slug)
	}
	raw, err := encodeJSON(ctx, in, maxEncodeBytes)
	if err != nil {
		return nil, fmt.Errorf("input for %s: %w", link.Slug, err)
	}
	owner := rs.b.Slug
	if owner == "" {
		owner = rs.b.ID
	}
	target := link.Slug
	if target == "" {
		target = link.Target
	}
	return rs.e.integ.Do(ctx, preset, action, raw, "logic:"+owner+"/"+target)
}
