// Package openai is the llm.Provider for the OpenAI Responses API, written
// over net/http. It uses the public API and an operator API key.
//
// Every request sets store:false and stream:true, sends the whole history in
// `input`, and never sends previous_response_id. A turn succeeds only when
// the server sends response.completed (docs/stack.md section 4).
package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/lawzava/schematic/llm"
	"github.com/lawzava/schematic/llm/internal/httpx"
	"github.com/lawzava/schematic/llm/internal/sse"
)

const responsesURL = "https://api.openai.com/v1/responses"

var ErrInputLimit = errors.New("openai: input exceeds 256 KiB")

// APIKeyCapabilities is what an API key can do on the Responses API.
var APIKeyCapabilities = llm.Capabilities{
	Temperature:     true,
	MaxOutputTokens: true,
	Tools:           true,
	ToolChoice:      true,
}

// Config configures a Provider.
type Config struct {
	APIKey llm.Secret
	// BeforeRequest reserves a call after validation, immediately before dispatch.
	BeforeRequest func() error
	// Capabilities overrides APIKeyCapabilities, for credentials that accept
	// fewer parameters.
	Capabilities *llm.Capabilities
	// HTTPClient defaults to a client without a total timeout (streams are
	// long); use contexts to bound a turn.
	HTTPClient *http.Client
	// Logger receives debug lines that never contain credentials or
	// prompts. Nil disables logging.
	Logger *slog.Logger
}

// Provider implements llm.Provider.
type Provider struct {
	key           llm.Secret
	beforeRequest func() error
	caps          llm.Capabilities
	hc            *http.Client
	log           *slog.Logger
}

var _ llm.Provider = (*Provider)(nil)

// New builds a Provider.
func New(cfg Config) (*Provider, error) {
	if cfg.APIKey == "" {
		return nil, errors.New("openai: API key required")
	}
	p := &Provider{
		key:           cfg.APIKey,
		beforeRequest: cfg.BeforeRequest,
		caps:          APIKeyCapabilities,
		hc:            cfg.HTTPClient,
		log:           cfg.Logger,
	}
	if cfg.Capabilities != nil {
		p.caps = *cfg.Capabilities
	}
	p.caps.PriorResponseIDs = false
	p.hc = httpx.NoRedirect(p.hc) // a copy: never forwards the credential
	return p, nil
}

// String, GoString: no credential-bearing state is printed.
func (p *Provider) String() string   { return "openai.Provider{}" }
func (p *Provider) GoString() string { return p.String() }

// Capabilities implements llm.Provider.
func (p *Provider) Capabilities() llm.Capabilities { return p.caps }

func (p *Provider) debug(msg string, args ...any) {
	if p.log != nil {
		p.log.Debug(msg, args...)
	}
}

// wire types

type toolDef struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
	Strict      bool            `json:"strict"`
}

func buildBody(req llm.Request) ([]byte, error) {
	body := map[string]any{
		"model":  req.Model,
		"store":  false,
		"stream": true,
	}
	if req.System != "" {
		body["instructions"] = req.System
	}
	if req.MaxOutputTokens > 0 {
		body["max_output_tokens"] = req.MaxOutputTokens
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	items := []map[string]any{}
	for i, m := range req.Messages {
		switch m.Role {
		case llm.RoleUser:
			items = append(items, map[string]any{"role": "user", "content": m.Text})
		case llm.RoleAssistant:
			if m.Text != "" {
				items = append(items, map[string]any{"role": "assistant", "content": m.Text})
			}
			for _, c := range m.ToolCalls {
				args := string(c.Args)
				if args == "" {
					args = "{}"
				}
				items = append(items, map[string]any{"type": "function_call", "call_id": c.ID, "name": c.Name, "arguments": args})
			}
		case llm.RoleTool:
			// Output must be present even when empty.
			items = append(items, map[string]any{"type": "function_call_output", "call_id": m.ToolCallID, "output": m.Text})
		default:
			return nil, fmt.Errorf("openai: message %d has unknown role %q", i, m.Role)
		}
	}
	body["input"] = items

	if len(req.Tools) > 0 {
		var tools []toolDef
		for _, t := range req.Tools {
			td := toolDef{Type: "function", Name: t.Name, Description: t.Description, Parameters: t.Schema}
			if len(td.Parameters) == 0 {
				td.Parameters = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools = append(tools, td)
		}
		body["tools"] = tools
		switch req.ToolChoice.Mode {
		case llm.ToolChoiceNone:
			body["tool_choice"] = "none"
		case llm.ToolChoiceRequired:
			body["tool_choice"] = "required"
		case llm.ToolChoiceTool:
			body["tool_choice"] = map[string]any{"type": "function", "name": req.ToolChoice.Name}
		}
	}
	return json.Marshal(body)
}

// sanitize strips the credential from a transport error.
func sanitize(err error, secret llm.Secret) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errors.New(llm.Redact(err.Error(), secret))
}

// Turn implements llm.Provider.
func (p *Provider) Turn(ctx context.Context, req llm.Request, onDelta func(llm.Delta)) (*llm.Result, error) {
	req, err := p.caps.Apply(req)
	if err != nil {
		return nil, err
	}
	body, err := buildBody(req)
	if err != nil {
		return nil, err
	}
	if len(body) > 256<<10 {
		return nil, ErrInputLimit
	}
	secret := p.key
	hr, err := http.NewRequestWithContext(ctx, http.MethodPost, responsesURL, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	hr.Header.Set("Authorization", "Bearer "+secret.Reveal())
	// A replay must come back through BeforeRequest for a new reservation.
	hr.GetBody = nil
	hr.Header.Set("Content-Type", "application/json")
	hr.Header.Set("Accept", "text/event-stream")
	p.debug("llm turn start", "provider", "openai", "model", req.Model,
		"messages", len(req.Messages), "tools", len(req.Tools))

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if p.beforeRequest != nil {
		if err := p.beforeRequest(); err != nil {
			return nil, err
		}
	}
	resp, err := p.hc.Do(hr)
	if err != nil {
		err = sanitize(err, secret)
		p.debug("llm transport failed", "provider", "openai")
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		err := apiError(resp, raw, secret)
		p.debug("llm turn failed", "provider", "openai", "status", resp.StatusCode)
		return nil, err
	}
	res, err := consume(io.LimitReader(resp.Body, 8<<20), onDelta, secret)
	if err != nil {
		p.debug("llm stream failed", "provider", "openai")
		return nil, err
	}
	p.debug("llm turn done", "provider", "openai", "stop", res.Stop,
		"input_tokens", res.Usage.InputTokens, "output_tokens", res.Usage.OutputTokens)
	return res, nil
}

type respError struct {
	Code    any    `json:"code"`
	Type    string `json:"type"`
	Message string `json:"message"`
	Param   string `json:"param"`
}

func (e *respError) code() string {
	switch c := e.Code.(type) {
	case string:
		return c
	case float64:
		return fmt.Sprintf("%d", int(c))
	}
	return ""
}

type wireItem struct {
	Type      string `json:"type"`
	ID        string `json:"id"`
	CallID    string `json:"call_id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	Status    string `json:"status"`
	Refusal   string `json:"refusal"` // for an item of type "refusal"
	Content   []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"content"`
}

type wireResponse struct {
	Model  string     `json:"model"`
	Status string     `json:"status"`
	Output []wireItem `json:"output"`
	Usage  *struct {
		InputTokens        int `json:"input_tokens"`
		OutputTokens       int `json:"output_tokens"`
		InputTokensDetails struct {
			CachedTokens int `json:"cached_tokens"`
		} `json:"input_tokens_details"`
		OutputTokensDetails struct {
			ReasoningTokens int `json:"reasoning_tokens"`
		} `json:"output_tokens_details"`
	} `json:"usage"`
	Error             *respError `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

type wireEvent struct {
	Type      string        `json:"type"`
	Delta     string        `json:"delta"`
	ItemID    string        `json:"item_id"`
	Item      *wireItem     `json:"item"`
	Response  *wireResponse `json:"response"`
	Code      any           `json:"code"`
	Message   string        `json:"message"`
	Param     string        `json:"param"`
	ErrorBody *respError    `json:"error"`
}

// consume reads the event stream to its terminal event.
func consume(body io.Reader, onDelta func(llm.Delta), secret llm.Secret) (*llm.Result, error) {
	var (
		text      strings.Builder
		refusal   strings.Builder
		calls     []llm.ToolCall
		fragIndex = map[string]int{} // function_call item ID -> fragment index
		nFrag     int
	)
	emit := func(d llm.Delta) {
		if onDelta != nil {
			onDelta(d)
		}
	}
	rd := sse.NewReader(body)
	for rd.Next() {
		data := rd.Event().Data
		if strings.TrimSpace(data) == "" || strings.HasPrefix(data, "[DONE]") {
			continue
		}
		var ev wireEvent
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return nil, fmt.Errorf("%w: unreadable stream event", llm.ErrIncomplete)
		}
		if ev.ErrorBody != nil && ev.Type == "" {
			return nil, streamErr(ev.ErrorBody, secret)
		}
		switch ev.Type {
		case "response.output_text.delta":
			text.WriteString(ev.Delta)
			emit(llm.Delta{Text: ev.Delta})
		case "response.refusal.delta":
			refusal.WriteString(ev.Delta)
			emit(llm.Delta{Text: ev.Delta})
		case "response.output_item.added":
			if ev.Item != nil && ev.Item.Type == "function_call" {
				idx := nFrag
				nFrag++
				fragIndex[ev.Item.ID] = idx
				emit(llm.Delta{ToolCall: &llm.ToolCallDelta{Index: idx, ID: ev.Item.CallID, Name: ev.Item.Name}})
			}
		case "response.function_call_arguments.delta":
			idx, ok := fragIndex[ev.ItemID]
			if !ok {
				idx = nFrag
				nFrag++
				fragIndex[ev.ItemID] = idx
			}
			emit(llm.Delta{ToolCall: &llm.ToolCallDelta{Index: idx, Args: ev.Delta}})
		case "response.output_item.done":
			if ev.Item != nil && ev.Item.Type == "function_call" {
				if ev.Item.Status == "incomplete" {
					return nil, errTruncatedCall
				}
				calls = append(calls, toolCall(*ev.Item))
			}
		case "response.completed":
			if ev.Response == nil {
				return nil, fmt.Errorf("%w: completed event without a response", llm.ErrIncomplete)
			}
			return finish(*ev.Response, text.String(), refusal.String(), calls)
		case "response.failed":
			e := &respError{}
			if ev.Response != nil && ev.Response.Error != nil {
				e = ev.Response.Error
			}
			return nil, streamErr(e, secret)
		case "response.incomplete":
			reason := ""
			if ev.Response != nil && ev.Response.IncompleteDetails != nil {
				reason = ev.Response.IncompleteDetails.Reason
			}
			return nil, llm.NewIncompleteError(reason, secret)
		case "error":
			return nil, streamErr(&respError{Code: ev.Code, Message: ev.Message, Param: ev.Param}, secret)
		}
	}
	if err := rd.Err(); err != nil {
		return nil, fmt.Errorf("%w: %s", llm.ErrIncomplete, llm.Redact(err.Error(), secret))
	}
	return nil, fmt.Errorf("%w: stream ended without response.completed", llm.ErrIncomplete)
}

func streamErr(e *respError, secret llm.Secret) error {
	code := e.code()
	if llm.IsUsageLimitCode(code) {
		return llm.NewUsageLimitError(code, e.Message, "", secret)
	}
	return llm.NewIncompleteError(llm.JoinDetail(code, e.Message), secret)
}

func toolCall(it wireItem) llm.ToolCall {
	args := it.Arguments
	if args == "" {
		args = "{}"
	}
	return llm.ToolCall{ID: it.CallID, Name: it.Name, Args: json.RawMessage(args)}
}

// errTruncatedCall: a tool call cut off mid-arguments is never executable.
var errTruncatedCall = llm.NewIncompleteError("a tool call was cut off")

func finish(r wireResponse, streamed, streamedRefusal string, calls []llm.ToolCall) (*llm.Result, error) {
	for _, it := range r.Output {
		if it.Type == "function_call" && it.Status == "incomplete" {
			return nil, errTruncatedCall
		}
	}
	res := &llm.Result{Text: streamed, ToolCalls: calls, Model: r.Model}
	if res.Text == "" || len(calls) == 0 {
		// The final object is the fallback when the stream carried no
		// fragments for a part.
		var finalText strings.Builder
		var finalCalls []llm.ToolCall
		for _, it := range r.Output {
			switch it.Type {
			case "message":
				for _, c := range it.Content {
					if c.Type == "output_text" {
						finalText.WriteString(c.Text)
					}
				}
			case "function_call":
				finalCalls = append(finalCalls, toolCall(it))
			}
		}
		if res.Text == "" {
			res.Text = finalText.String()
		}
		if len(calls) == 0 {
			res.ToolCalls = finalCalls
		}
	}
	if r.Usage != nil {
		res.Usage = llm.Usage{
			InputTokens:       r.Usage.InputTokens,
			OutputTokens:      r.Usage.OutputTokens,
			CachedInputTokens: r.Usage.InputTokensDetails.CachedTokens,
			ReasoningTokens:   r.Usage.OutputTokensDetails.ReasoningTokens,
		}
	}
	res.Stop = llm.StopEnd
	if len(res.ToolCalls) > 0 {
		res.Stop = llm.StopToolCalls
		return res, nil
	}
	// A refusal is reported as such, never as an empty successful answer.
	refusal := streamedRefusal
	if refusal == "" {
		var b strings.Builder
		for _, it := range r.Output {
			b.WriteString(it.Refusal)
			for _, c := range it.Content {
				if c.Type == "refusal" {
					b.WriteString(c.Refusal)
				}
			}
		}
		refusal = b.String()
	}
	if refusal != "" {
		res.Text += refusal
		res.Stop = llm.StopRefusal
	}
	return res, nil
}

// apiError builds the error for a non-2xx answer. A usage-limit code becomes
// *llm.UsageLimitError.
func apiError(resp *http.Response, raw []byte, secret llm.Secret) error {
	if err := httpx.RedirectError(resp); err != nil {
		return err
	}
	var v struct {
		Error *respError `json:"error"`
	}
	_ = json.Unmarshal(raw, &v)
	var code, typ, param, msg string
	if v.Error != nil {
		code, typ, param, msg = v.Error.code(), v.Error.Type, v.Error.Param, v.Error.Message
	}
	if msg == "" {
		msg = detail(raw) // direct admission: {"detail": "..."}
	}
	reqID := resp.Header.Get("x-request-id")
	if llm.IsUsageLimitCode(code) {
		return llm.NewUsageLimitError(code, msg, reqID, secret)
	}
	return llm.NewAPIError(resp.StatusCode, code, typ, param, msg, reqID, secret)
}

// detail extracts the text of a non-standard error body.
func detail(body []byte) string {
	var v struct {
		Detail  any    `json:"detail"`
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &v) == nil {
		if s, ok := v.Detail.(string); ok && s != "" {
			return s
		}
		if v.Message != "" {
			return v.Message
		}
	}
	s := strings.TrimSpace(string(body))
	if len(s) > 500 {
		s = s[:500]
	}
	return s
}
