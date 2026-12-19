package code_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/lawzava/schematic/runtime/code"
)

const outboundSource = `package main

import (
	"encoding/json"

	"github.com/lawzava/schematic/sdk/schematic"
)

type In struct{ Kind string }

func Run(ctx schematic.Ctx, in In) (json.RawMessage, error) {
	if in.Kind == "send" {
		return ctx.Send("mail", map[string]any{"to": []string{"ann@example.test"}, "subject": "hi"})
	}
	return ctx.Request("api", map[string]any{"method": "POST", "url": "https://api.example.test/x"})
}
`

// M9 at the host-function level: without an edge to an integration block the
// outbound function does not exist; with it, the node's email and HTTP leave
// only through the host callback (the egress path) and come back as ordinary
// answers or errors.
func TestM9OutboundIsAHostFunctionOnlyWithAnEdge(t *testing.T) {
	e := newEngine(t, nil)
	m := build(t, e, outboundSource)

	_, err := run(t, e, m, `{"Kind":"send"}`, code.Host{}, 20*time.Second)
	wantClass(t, err, code.ClassHost)
	if !strings.Contains(err.Error(), "integration") {
		t.Fatalf("message = %q", err)
	}
	if e.HasHostFunction(code.Caps{Data: true}, "call_outbound") || !e.HasHostFunction(code.Caps{Outbound: true}, "call_outbound") {
		t.Fatal("call_outbound does not follow the Outbound capability")
	}
	if e.HasHostFunction(code.Caps{Outbound: true}, "call_data") {
		t.Fatal("an outbound edge granted the data function")
	}

	var seen []map[string]any
	h := code.Host{Outbound: func(ctx context.Context, req []byte) ([]byte, error) {
		var r map[string]any
		if err := json.Unmarshal(req, &r); err != nil {
			return nil, err
		}
		seen = append(seen, r)
		if r["action"] == "request" {
			return nil, errors.New("egress: prod egress is refused")
		}
		return []byte(`{"captured":true,"id":1}`), nil
	}}
	res, err := run(t, e, m, `{"Kind":"send"}`, h, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if string(res.Output) != `{"captured":true,"id":1}` || res.HostCalls != 1 {
		t.Fatalf("result = %s, calls = %d", res.Output, res.HostCalls)
	}
	if seen[0]["target"] != "mail" || seen[0]["action"] != "send" || seen[0]["input"].(map[string]any)["subject"] != "hi" {
		t.Fatalf("host saw %v", seen[0])
	}
	_, err = run(t, e, m, `{"Kind":"request"}`, h, 20*time.Second)
	wantClass(t, err, code.ClassCode)
	if !strings.Contains(err.Error(), "refused") || seen[1]["action"] != "request" {
		t.Fatalf("err = %v, host saw %v", err, seen[1])
	}
}
