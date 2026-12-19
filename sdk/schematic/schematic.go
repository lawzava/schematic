// Package schematic is the SDK that Go code nodes import
// (docs/block-catalog-and-model.md section 9.1). A code node is one file:
//
//	package main
//
//	import "github.com/lawzava/schematic/sdk/schematic"
//
//	type In struct{ Numbers []float64 }
//	type Out struct{ Sum float64 }
//
//	func Run(ctx schematic.Ctx, in In) (Out, error) { ... }
//
// The platform adds a generated main that reads the step input as JSON, calls
// Run and writes the result back. The guest has no file system, no network and
// no environment. The only way out of it is the host functions that the
// platform grants for each edge of the logic block: Ctx.Data reaches a
// connected data block, Ctx.Call a connected logic block, and Ctx.Send and
// Ctx.Request an integration block (email and HTTP, which in draft are
// captured and never sent). A logic block
// without such an edge has no such function at all, so a node that uses it
// does not even start.
//
// The package builds for the host as well, for editors and tests; there every
// host call answers ErrNoHost.
package schematic

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
)

// Ctx gives a code node its host functions. The zero value is ready to use.
type Ctx struct{ _ struct{} }

// ErrNoHost is returned by host calls when the code runs outside the platform.
var ErrNoHost = errors.New("schematic: host functions are not available here")

// Data calls a connected data block, like a step.call to it. action is list,
// count, get, create, update or delete; input takes id, values, limit, after
// and where. Count uses list's optional where filter and returns {"count":N}
// across all matching rows, without pagination.
func (Ctx) Data(action, table string, input map[string]any) (json.RawMessage, error) {
	return hostCall(invokeData, map[string]any{"action": action, "table": table, "input": input})
}

// Call runs a trigger of a connected logic block, like a step.call to it, and
// returns its output as JSON. target is the block's slug or ID.
func (Ctx) Call(target, action string, input map[string]any) (json.RawMessage, error) {
	return hostCall(invokeLogic, map[string]any{"target": target, "action": action, "input": input})
}

// Send sends an email through a connected email integration block. In the draft
// environment nothing is delivered: the message lands in the capture inbox. The
// block sets the sender (and the default reply-to), so input takes to, cc, bcc,
// replyTo, subject, text, html and headers. target is the block's slug or ID.
// It returns the JSON receipt: captured, id and stubbed (no draft key is set).
func (Ctx) Send(target string, input map[string]any) (json.RawMessage, error) {
	return hostCall(invokeOutbound, map[string]any{"target": target, "action": "send", "input": input})
}

// Request makes an HTTP request through a connected http-api integration block.
// The path is relative to the block's base URL; the block adds its default
// headers and its authentication, so the node never holds a credential. In the
// draft environment the request is recorded and, unless its host is on the
// draft allowlist (or a credential is missing), not sent: the answer then says
// it was captured. input takes method, path, query, headers and body (text, or
// any JSON value that is sent as JSON). It returns the JSON answer: status,
// headers, body, captured and stubbed.
func (Ctx) Request(target string, input map[string]any) (json.RawMessage, error) {
	return hostCall(invokeOutbound, map[string]any{"target": target, "action": "request", "input": input})
}

func hostCall(invoke func([]byte) ([]byte, error), req any) (json.RawMessage, error) {
	raw, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("schematic: encode request: %w", err)
	}
	out, err := invoke(raw)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(out), nil
}

// maxInput bounds what Serve reads; the host bounds it as well.
const maxInput = 8 << 20

// envelope is what Serve writes to standard output.
type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
}

// Serve is called by the generated main. It reads the input as JSON, calls
// run, and writes {"ok":true,"result":...} or {"ok":false,"error":"..."}.
func Serve[T, U any](run func(Ctx, T) (U, error)) {
	os.Exit(serve(os.Stdin, os.Stdout, run))
}

func serve[T, U any](in io.Reader, out io.Writer, run func(Ctx, T) (U, error)) int {
	reply := func(e envelope) int {
		raw, err := json.Marshal(e)
		if err != nil {
			raw = []byte(`{"ok":false,"error":"the result cannot be encoded"}`)
		}
		if _, err := out.Write(raw); err != nil {
			return 1
		}
		return 0
	}
	data, err := io.ReadAll(io.LimitReader(in, maxInput+1))
	if err != nil || len(data) > maxInput {
		return reply(envelope{Error: "the input is unreadable or too large"})
	}
	var v T
	if len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, &v); err != nil {
			return reply(envelope{Error: "the input does not fit the type of Run's second argument: " + err.Error()})
		}
	}
	res, err := run(Ctx{}, v)
	if err != nil {
		return reply(envelope{Error: err.Error()})
	}
	raw, err := json.Marshal(res)
	if err != nil {
		return reply(envelope{Error: "the result cannot be encoded: " + err.Error()})
	}
	return reply(envelope{OK: true, Result: raw})
}
