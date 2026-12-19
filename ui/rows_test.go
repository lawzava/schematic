package main

import (
	"net/url"
	"testing"
)

func TestRowTablesUseStableIDs(t *testing.T) {
	tables := rowTables([]byte(`{"tables":[{"id":"one","name":"signups"},{"name":"missing"},{"id":"two","name":"ballots"}]}`))
	if len(tables) != 2 || tables[0] != (rowTable{"one", "signups"}) || tables[1].ID != "two" {
		t.Fatalf("tables: %+v", tables)
	}
}

func TestRowsPreserveCursorAndValues(t *testing.T) {
	for _, cursor := range []string{`9007199254740993`, `"a&b+"`, `""`, `0`} {
		p, err := decodeRows(`{"rows":[{"email":"<b>\n&","id":9007199254740993}],"next":` + cursor + `}`)
		if err != nil || p.Next == nil || cellText(p.Rows[0]["id"]) != "9007199254740993" || cellText(p.Rows[0]["email"]) != "<b>\n&" {
			t.Fatalf("page %+v: %v", p, err)
		}
		u, err := url.Parse(rowsURL("prod", "block", "table+&", p.Next))
		if err != nil || u.Query().Get("table") != "table+&" || !u.Query().Has("after") || u.Query().Get("after") != cellText([]byte(cursor)) {
			t.Fatalf("query: %v %v", u, err)
		}
	}
	p, err := decodeRows(`{"rows":[]}`)
	if err != nil || p.Next != nil {
		t.Fatal("missing last page")
	}
	for _, bad := range []string{`{}`, `{"rows":null}`, `{"rows":[null]}`, `{"rows":[],"next":{}}`} {
		if _, err := decodeRows(bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}
