package logic

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"

	appruntime "github.com/lawzava/schematic/runtime"
	incall "github.com/lawzava/schematic/runtime/internal/caller"
)

// callError is a failed step.call. Transient errors are retried.
type callError struct {
	Status    int
	Msg       string
	Transient bool
}

func (e *callError) Error() string { return e.Msg }

// call runs a step.call. The target must be a block the logic block has an
// edge to (docs/block-catalog-and-model.md section 4); anything else is
// refused before a request is made. Data calls then go through the Data API
// handler, which enforces the edge's tables and mode a second time.
func (rs *runState) call(ctx context.Context, s *Step, input any) (any, error) {
	// targetId and actionId are the IDs of the block and the trigger, which
	// stay when they are renamed; the compiler keeps them only while they
	// name a block of the graph (kinds/call_target.go).
	var cfg struct {
		Target, Port, Action, Table string
		TargetID                    string `json:"targetId"`
		ActionID                    string `json:"actionId"`
		Input                       map[string]any
	}
	if err := json.Unmarshal(s.Config, &cfg); err != nil {
		return nil, err
	}
	switch cfg.Port {
	case "", "data-api", "call", "outbound":
	case "objects":
		return nil, fmt.Errorf("calls through the %s port are not supported yet", cfg.Port)
	default:
		return nil, fmt.Errorf("unknown port %q; calls support data-api, call and outbound", cfg.Port)
	}
	link, err := rs.b.linkByID(cfg.Port, cfg.TargetID, cfg.Target)
	if err != nil {
		return nil, err
	}
	in := map[string]any{}
	if cfg.Input != nil {
		v, err := rs.template(cfg.Input, input)
		if err != nil {
			return nil, err
		}
		in = v.(map[string]any)
	}
	switch link.Kind {
	case "data":
		return rs.callData(ctx, link, cfg.Action, cfg.Table, in)
	case "logic":
		return rs.callLogic(ctx, link, cmp.Or(cfg.ActionID, cfg.Action), in)
	case "integration":
		return rs.callOutbound(ctx, link, cfg.Action, in)
	}
	return nil, fmt.Errorf("calls to %s blocks are not supported yet", link.Kind)
}

func (rs *runState) callLogic(ctx context.Context, link Link, action string, in map[string]any) (any, error) {
	depth, _ := ctx.Value(keyCallDepth).(int)
	if depth >= DefaultMaxCallDepth {
		return nil, fmt.Errorf("logic blocks call each other more than %d levels deep", DefaultMaxCallDepth)
	}
	target := rs.m.Logics[link.Target]
	if target == nil {
		return nil, fmt.Errorf("logic block %q is not applied yet", link.Slug)
	}
	trig, err := target.trigger(action)
	if err != nil {
		return nil, err
	}
	// The input of the called block is bounded like any other payload.
	if _, err := encodeJSON(ctx, in, maxEncodeBytes); err != nil {
		return nil, fmt.Errorf("input for %s: %w", target.label(), err)
	}
	ctx = context.WithValue(ctx, keyCallDepth, depth+1)
	res, err := rs.e.run(ctx, rs.m, target, trig, in, true)
	if err != nil {
		return nil, fmt.Errorf("%s failed: %w", target.label(), err)
	}
	if res.Response != nil {
		return res.Response.Body, nil
	}
	return res.Output, nil
}

// dataRequest describes one Data API call.
type dataRequest struct {
	method string
	path   string
	query  url.Values
	body   map[string]any
}

func (rs *runState) callData(ctx context.Context, link Link, action, table string, in map[string]any) (any, error) {
	if table == "" {
		return nil, errors.New("a call to a data block needs a table")
	}
	owner, ok := rs.m.tables[table]
	if !ok {
		return nil, fmt.Errorf("unknown table %q", table)
	}
	if owner != link.Target {
		return nil, fmt.Errorf("table %q does not belong to %s", table, link.Slug)
	}
	req := dataRequest{path: "/tables/" + url.PathEscape(table), query: url.Values{}}
	idPart := func() (string, error) {
		id, ok := in["id"]
		if !ok || id == nil {
			return "", fmt.Errorf("%s needs input.id", action)
		}
		text, err := scalarText(ctx, id)
		return url.PathEscape(text), err
	}
	values := func() (map[string]any, error) {
		v, ok := in["values"].(map[string]any)
		if !ok {
			return nil, fmt.Errorf("%s needs input.values, an object of column values", action)
		}
		return v, nil
	}
	var err error
	switch action {
	case "list", "count":
		req.method = http.MethodGet
		if action == "count" {
			req.query.Set("count", "true")
		} else {
			for _, k := range []string{"limit", "after"} {
				if v, ok := in[k]; ok && v != nil {
					text, err := scalarText(ctx, v)
					if err != nil {
						return nil, fmt.Errorf("input.%s: %w", k, err)
					}
					req.query.Set(k, text)
				}
			}
		}
		switch w := in["where"].(type) {
		case nil:
		case []any:
			for _, f := range w {
				text, err := scalarText(ctx, f)
				if err != nil {
					return nil, fmt.Errorf("input.where: %w", err)
				}
				req.query.Add("where", text)
			}
		case map[string]any:
			for _, col := range sortedKeys(w) {
				text, err := scalarText(ctx, w[col])
				if err != nil {
					return nil, fmt.Errorf("input.where: %w", err)
				}
				req.query.Add("where", col+":eq:"+text)
			}
		default:
			return nil, errors.New("input.where must be a list of column:op:value or an object of equals")
		}
	case "get", "delete":
		req.method = http.MethodGet
		if action == "delete" {
			req.method = http.MethodDelete
		}
		var id string
		if id, err = idPart(); err != nil {
			return nil, err
		}
		req.path += "/" + id
	case "create":
		req.method = http.MethodPost
		if req.body, err = values(); err != nil {
			return nil, err
		}
	case "update":
		req.method = http.MethodPatch
		var id string
		if id, err = idPart(); err != nil {
			return nil, err
		}
		req.path += "/" + id
		if req.body, err = values(); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unknown data action %q; use list, count, get, create, update or delete", action)
	}
	return rs.serveData(ctx, link, req)
}

// scalarText renders a key, cursor or filter value as request text.
// Anything that is not a scalar is encoded as bounded JSON.
func scalarText(ctx context.Context, v any) (string, error) {
	switch v := v.(type) {
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), nil
	case bool:
		return strconv.FormatBool(v), nil
	}
	return headerText(ctx, v)
}

func (rs *runState) serveData(ctx context.Context, link Link, d dataRequest) (any, error) {
	if rs.e.cfg.Data == nil {
		return nil, errors.New("the Data API is not available")
	}
	var body io.Reader
	if d.body != nil {
		raw, err := encodeJSON(ctx, d.body, maxEncodeBytes)
		if err != nil {
			return nil, fmt.Errorf("input.values: %w", err)
		}
		body = bytes.NewReader(raw)
	}
	target := "http://data.internal" + d.path
	if len(d.query) > 0 {
		target += "?" + d.query.Encode()
	}
	// The consumer is the logic block itself: the Data API checks the edge
	// from this block to the table. The context marks the request as this
	// block's in-process call, which lets the edge reach logic-only tables;
	// no HTTP client can set that mark. The header says the same for logs.
	r, err := http.NewRequestWithContext(incall.WithLogic(ctx, rs.b.ID), d.method, target, body)
	if err != nil {
		return nil, err
	}
	if body != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	r.Header.Set(appruntime.HeaderEnvironment, rs.e.cfg.Env)
	r.Header.Set(appruntime.HeaderConsumer, rs.b.ID)
	w := newRecorder()
	rs.e.data.ServeHTTP(w, r)
	if w.status >= 200 && w.status < 300 {
		if w.body.Len() == 0 {
			return map[string]any{}, nil
		}
		var out any
		if err := json.Unmarshal(w.body.Bytes(), &out); err != nil {
			return nil, errors.New("the Data API answered with something that is not JSON")
		}
		return out, nil
	}
	var e struct{ Error string }
	_ = json.Unmarshal(w.body.Bytes(), &e)
	if e.Error == "" {
		e.Error = http.StatusText(w.status)
	}
	return nil, &callError{
		Status: w.status, Msg: fmt.Sprintf("data call %s refused or failed (%d): %s", d.method, w.status, e.Error),
		Transient: w.status >= 500,
	}
}

// recorder is a minimal http.ResponseWriter that keeps the response in memory.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func newRecorder() *recorder { return &recorder{header: http.Header{}, status: http.StatusOK} }

func (r *recorder) Header() http.Header         { return r.header }
func (r *recorder) WriteHeader(code int)        { r.status = code }
func (r *recorder) Write(b []byte) (int, error) { return r.body.Write(b) }
