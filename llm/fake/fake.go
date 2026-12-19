// Package fake is a scripted llm.Provider. Tests use it to drive the edit-time
// loop without a network, and the server can run it behind a flag so the UI can
// be tried and checked without an account. It never makes a network call.
package fake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/lawzava/schematic/llm"
)

// Script answers one turn. It sees the whole request, so it can tell how far
// the conversation has come (see Stage) and read tool results.
type Script func(req llm.Request) (*llm.Result, error)

// Provider is an llm.Provider that answers from a Script.
type Provider struct {
	// Script answers each Turn. A nil Script ends every turn with empty text.
	Script Script
	// Caps is what Capabilities returns. The default supports tools.
	Caps *llm.Capabilities

	mu       sync.Mutex
	requests []llm.Request
}

var _ llm.Provider = (*Provider)(nil)

// New returns a Provider that answers from script.
func New(script Script) *Provider { return &Provider{Script: script} }

// Turn records the request, asks the script and replays the answer as a
// stream: the text in small pieces, then the tool calls.
func (p *Provider) Turn(ctx context.Context, req llm.Request, onDelta func(llm.Delta)) (*llm.Result, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	if p.Script == nil {
		return &llm.Result{Stop: llm.StopEnd, Model: req.Model}, nil
	}
	res, err := p.Script(req)
	if err != nil {
		return nil, err
	}
	if res == nil {
		res = &llm.Result{}
	}
	out := *res
	if out.Stop == "" {
		out.Stop = llm.StopEnd
		if len(out.ToolCalls) > 0 {
			out.Stop = llm.StopToolCalls
		}
	}
	if out.Model == "" {
		out.Model = req.Model
	}
	if onDelta != nil {
		runes := []rune(out.Text)
		for len(runes) > 0 {
			n := min(24, len(runes))
			onDelta(llm.Delta{Text: string(runes[:n])})
			runes = runes[n:]
		}
		for i, c := range out.ToolCalls {
			onDelta(llm.Delta{ToolCall: &llm.ToolCallDelta{Index: i, ID: c.ID, Name: c.Name, Args: string(c.Args)}})
		}
	}
	return &out, nil
}

// Capabilities reports tool support unless Caps says otherwise.
func (p *Provider) Capabilities() llm.Capabilities {
	if p.Caps != nil {
		return *p.Caps
	}
	return llm.Capabilities{Tools: true, ToolChoice: true, MaxOutputTokens: true}
}

// Requests returns a copy of every request seen so far, oldest first.
func (p *Provider) Requests() []llm.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.requests)
}

// Stage is the number of assistant turns already in the conversation: 0 on the
// first call of a prompt, 1 after the first answer, and so on.
func Stage(req llm.Request) int {
	n := 0
	for _, m := range req.Messages {
		if m.Role == llm.RoleAssistant {
			n++
		}
	}
	return n
}

// Prompt returns the text of the first user message.
func Prompt(req llm.Request) string {
	for _, m := range req.Messages {
		if m.Role == llm.RoleUser {
			return m.Text
		}
	}
	return ""
}

// Call builds a tool call with JSON arguments from v.
func Call(id, name string, v any) llm.ToolCall {
	b, err := json.Marshal(v)
	if err != nil {
		panic(fmt.Sprintf("fake: tool call %s: %v", name, err))
	}
	return llm.ToolCall{ID: id, Name: name, Args: b}
}

// ToolResults returns the tool messages of the last round, in call order: the
// results of the tool calls the previous assistant message made.
func ToolResults(req llm.Request) []llm.Message {
	var out []llm.Message
	for i := len(req.Messages) - 1; i >= 0; i-- {
		m := req.Messages[i]
		if m.Role != llm.RoleTool {
			break
		}
		out = append(out, m)
	}
	slices.Reverse(out)
	return out
}

// Usage returns plausible token counts for a request and an answer, so tests
// and the dev server show non-zero numbers.
func Usage(req llm.Request, res *llm.Result) llm.Usage {
	in := len(req.System) / 4
	for _, m := range req.Messages {
		in += len(m.Text) / 4
		for _, c := range m.ToolCalls {
			in += len(c.Args) / 4
		}
	}
	out := len(res.Text) / 4
	for _, c := range res.ToolCalls {
		out += len(c.Args) / 4
	}
	return llm.Usage{InputTokens: max(in, 1), OutputTokens: max(out, 1)}
}

// ContainsFold reports whether s contains sub, ignoring case.
func ContainsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}
