// Package llm is the one interface the product uses to talk to a language
// model. The editor uses OpenAI Responses. Tests can use llm/fake.
//
// compile, reconcile and runtime never import this package (decision #20,
// boundary_test.go): the LLM runs at edit time only.
package llm

import (
	"context"
	"encoding/json"
)

// Provider is a language model backend.
type Provider interface {
	// Turn runs one model turn: the request goes out, the model answers with
	// text and/or tool calls. onDelta, if not nil, receives streaming
	// fragments as they arrive, on the calling goroutine; the returned Result
	// is the complete answer. A turn that does not finish cleanly returns an
	// error, never a partial Result.
	//
	// An error wrapping ErrUsageLimit means the operator's quota is
	// exhausted. Callers show it; they must not retry on, or fall back to,
	// another provider or billing path.
	Turn(ctx context.Context, req Request, onDelta func(Delta)) (*Result, error)

	// Capabilities reports what this adapter and credential can do. Turn
	// drops parameters the capabilities do not cover instead of sending them.
	Capabilities() Capabilities
}

// Role is the author of a Message.
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
	// RoleTool carries the result of one tool call back to the model.
	RoleTool Role = "tool"
)

// Message is one history entry.
type Message struct {
	Role Role
	// Text is the user or assistant text, or the tool result for RoleTool.
	Text string
	// ToolCalls are the calls an assistant message made (RoleAssistant).
	ToolCalls []ToolCall
	// ToolCallID names the call a RoleTool message answers.
	ToolCallID string
	// IsError marks a RoleTool result as a failed call. Wire formats without
	// an error flag send the text unchanged.
	IsError bool
}

// ToolCall is a function call the model made.
type ToolCall struct {
	ID   string
	Name string
	// Args is the raw JSON object of arguments, exactly as the model wrote it.
	Args json.RawMessage
}

// Tool is a function the model may call.
type Tool struct {
	Name        string
	Description string
	// Schema is the JSON Schema of the arguments (an object schema).
	Schema json.RawMessage
}

// ToolChoiceMode selects how the model may use tools.
type ToolChoiceMode string

const (
	ToolChoiceAuto     ToolChoiceMode = ""         // the model decides (default)
	ToolChoiceNone     ToolChoiceMode = "none"     // no tool calls
	ToolChoiceRequired ToolChoiceMode = "required" // some tool call
	ToolChoiceTool     ToolChoiceMode = "tool"     // the tool named in Name
)

// ToolChoice constrains tool use. The zero value is automatic.
type ToolChoice struct {
	Mode ToolChoiceMode
	Name string
}

// Request is one turn's input.
type Request struct {
	Model    string
	System   string
	Messages []Message
	Tools    []Tool
	// ToolChoice applies only when Tools is not empty.
	ToolChoice ToolChoice
	// MaxOutputTokens of 0 means the adapter default.
	MaxOutputTokens int
	// Temperature nil means the provider default.
	Temperature *float64
}

// Delta is one streaming fragment. Exactly one field is set.
type Delta struct {
	Text     string
	ToolCall *ToolCallDelta
}

// ToolCallDelta is a fragment of a tool call. ID and Name are set on the
// first fragment of a call; Args holds a piece of the raw JSON arguments.
type ToolCallDelta struct {
	Index int
	ID    string
	Name  string
	Args  string
}

// StopReason says why the model stopped.
type StopReason string

const (
	StopEnd       StopReason = "end"        // the model finished its answer
	StopToolCalls StopReason = "tool_calls" // the model wants tool results
	StopMaxTokens StopReason = "max_tokens" // output limit reached
	StopRefusal   StopReason = "refusal"    // the model declined; Text holds the refusal, if any
	StopOther     StopReason = "other"
)

// Usage counts tokens for one or more turns.
type Usage struct {
	InputTokens       int
	OutputTokens      int
	CachedInputTokens int // part of InputTokens served from cache
	ReasoningTokens   int // part of OutputTokens spent reasoning
}

// Total is input plus output tokens.
func (u Usage) Total() int { return u.InputTokens + u.OutputTokens }

// Add returns the sum of two usages.
func (u Usage) Add(o Usage) Usage {
	return Usage{
		InputTokens:       u.InputTokens + o.InputTokens,
		OutputTokens:      u.OutputTokens + o.OutputTokens,
		CachedInputTokens: u.CachedInputTokens + o.CachedInputTokens,
		ReasoningTokens:   u.ReasoningTokens + o.ReasoningTokens,
	}
}

// Result is a finished turn.
type Result struct {
	Text      string
	ToolCalls []ToolCall
	Stop      StopReason
	Usage     Usage
	// Model is the model that answered, as the server reported it.
	Model string
}

// Capabilities records what an adapter, with its credential, supports. The
// zero value supports nothing optional.
type Capabilities struct {
	Temperature     bool // Request.Temperature is sent
	MaxOutputTokens bool // Request.MaxOutputTokens is sent
	Tools           bool // function tools and tool results
	ToolChoice      bool // Request.ToolChoice other than auto
	// PriorResponseIDs is always false: history travels in every request and
	// no adapter uses server-side conversation state (docs/stack.md section 4).
	PriorResponseIDs bool
}

// Apply returns req with every parameter the capabilities do not cover
// removed, so adapters never send it. It returns ErrUnsupported when the
// request needs tools and the provider has none, because dropping tools would
// silently change what the caller asked for. req itself is not modified.
func (c Capabilities) Apply(req Request) (Request, error) {
	if !c.Temperature {
		req.Temperature = nil
	}
	if !c.MaxOutputTokens {
		req.MaxOutputTokens = 0
	}
	if len(req.Tools) > 0 && !c.Tools {
		return req, errUnsupported("tools")
	}
	if !c.ToolChoice {
		req.ToolChoice = ToolChoice{}
	}
	return req, nil
}
