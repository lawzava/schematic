// Package caller carries the one fact the Data API cannot learn from a request:
// that the request is an in-process call made by a logic block. It is a
// context value under an unexported key. No HTTP request can carry it, because
// net/http builds the context of every request it receives and no header is
// read into it. Go's internal rule limits who can set it to packages under
// runtime/: the logic executor (runtime/logic) sets it on its step.call data
// requests, which code nodes' data host function also uses, and the Data API
// (runtime) reads it.
package caller

import "context"

type logicKey struct{}

// WithLogic marks ctx as a call by the logic block with the given node ID. The
// Data API then treats that block as the consumer, whatever the consumer
// header says, and lets it reach logic-only tables through its edges.
func WithLogic(ctx context.Context, logicID string) context.Context {
	return context.WithValue(ctx, logicKey{}, logicID)
}

// Logic returns the logic block that made the call, if ctx is marked.
func Logic(ctx context.Context) (string, bool) {
	id, ok := ctx.Value(logicKey{}).(string)
	return id, ok && id != ""
}
