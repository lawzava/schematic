package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/lawzava/schematic/model"
	appruntime "github.com/lawzava/schematic/runtime"
)

func editorRows(draft, prod *appruntime.DataAPI) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		fail := func(status int, msg string) {
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
		}
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", "GET")
			fail(405, "use GET")
			return
		}
		if len(r.URL.RawQuery) > 8192 {
			fail(400, "invalid rows query")
			return
		}
		p, err := url.ParseQuery(r.URL.RawQuery)
		block, table, env := p.Get("block"), p.Get("table"), p.Get("env")
		if err != nil || !model.ValidID(block) || strings.TrimSpace(table) == "" || (env != "draft" && env != "prod") {
			fail(400, "invalid rows query")
			return
		}
		var after *string
		for k, vs := range p {
			if len(vs) != 1 || !utf8.ValidString(vs[0]) || strings.IndexFunc(vs[0], unicode.IsControl) >= 0 {
				fail(400, "invalid rows query")
				return
			}
			switch k {
			case "env", "block", "table":
			case "after":
				after = &vs[0]
			default:
				fail(400, "invalid rows query")
				return
			}
		}
		api := draft
		if env == "prod" {
			api = prod
		}
		api.ServeEditorRows(w, r, block, table, after)
	}
}
