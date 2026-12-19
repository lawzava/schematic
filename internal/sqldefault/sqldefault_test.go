package sqldefault

import (
	"encoding/json"
	"strings"
	"testing"
)

func js(v any) json.RawMessage { b, _ := json.Marshal(v); return b }

// Issue #126 item 4: what a person types into Default is read by the
// column's type.
func TestNormalizeByColumnType(t *testing.T) {
	for _, tc := range []struct {
		typ  string
		in   json.RawMessage
		want string // stored JSON; "" means refused
	}{
		{"text", js("unknown"), `"'unknown'"`},
		{"text", js("'unknown'"), `"'unknown'"`},
		{"text", js("O'Brien"), `"'O''Brien'"`},
		{"text", js("'O''Brien'"), `"'O''Brien'"`},
		{"text", js("1.50"), `"'1.50'"`},
		{"text", js(""), `"''"`},
		{"text", js(" two words "), `"' two words '"`},
		{"text", js("NULL"), `"NULL"`},
		{"text", js("null"), `"null"`},
		{"text", json.RawMessage(`null`), `null`},
		{"text", json.RawMessage(`5`), `5`},
		{"text", json.RawMessage(`true`), `true`},
		{"integer", js("5"), `"5"`},
		{"integer", js(" 5 "), `"5"`},
		{"integer", json.RawMessage(`5`), `5`},
		{"integer", js("five"), ``},
		{"integer", js("'5'"), `"'5'"`}, // a quoted literal kept from before
		{"real", js("-1.5e3"), `"-1.5e3"`},
		{"real", js("1,5"), ``},
		{"boolean", js("true"), `true`},
		{"boolean", js(" FALSE "), `false`},
		{"boolean", json.RawMessage(`false`), `false`},
		{"boolean", js("1"), `"1"`},
		{"boolean", js("yes"), ``},
		{"blob", js("'x'"), `"'x'"`},
		{"blob", js("x"), ``},
		{"text", json.RawMessage(`{"a":1}`), ``},
		{"text", json.RawMessage(``), ``},
	} {
		got, err := Normalize(tc.typ, tc.in)
		switch {
		case tc.want == "" && len(tc.in) == 0:
			if err != nil || len(got) != 0 {
				t.Errorf("%s %s: absent default = %s, %v", tc.typ, tc.in, got, err)
			}
		case tc.want == "":
			if err == nil {
				t.Errorf("%s %s = %s, want refused", tc.typ, tc.in, got)
			}
		case err != nil || string(got) != tc.want:
			t.Errorf("%s %s = %s, %v; want %s", tc.typ, tc.in, got, err, tc.want)
		}
	}
}

// Issue #126 item 4: this is an injection-sensitive spot. Whatever is typed,
// the stored default is one SQL literal that SQL accepts, and SQL writes it
// as that literal only: a text default is a single quoted string in which
// every quote is doubled.
func TestNormalizeHostileInputsStayOneLiteral(t *testing.T) {
	for _, in := range []string{
		`x'); DROP TABLE t;--`,
		`'); DROP TABLE t;--`,
		`' || (SELECT 1) || '`,
		`a''b'`,
		`''`,
		`'`,
		`CURRENT_TIMESTAMP`,
		`datetime('now')`,
		`1; DROP TABLE t`,
		`NULL); DROP TABLE t;--`,
		"line\nbreak",
		`"quoted"`,
		`--`,
		`/* c */`,
	} {
		got, err := Normalize("text", js(in))
		if err != nil {
			t.Fatalf("%q refused: %v", in, err)
		}
		lit, err := SQL(got)
		if err != nil {
			t.Fatalf("%q normalized to %s, which SQL refuses: %v", in, got, err)
		}
		if !strings.HasPrefix(lit, "'") || !strings.HasSuffix(lit, "'") || !sqlString.MatchString(lit) {
			t.Fatalf("%q gives %s, not one quoted literal", in, lit)
		}
		// Unquoting gives back exactly what was typed, unless it was already
		// a quoted literal (kept as written).
		if inner := strings.ReplaceAll(lit[1:len(lit)-1], "''", "'"); inner != in && !sqlString.MatchString(in) {
			t.Fatalf("%q round-trips as %q", in, inner)
		}
		for _, typ := range []string{"integer", "real", "boolean", "blob"} {
			if out, err := Normalize(typ, js(in)); err == nil {
				if _, err := SQL(out); err != nil {
					t.Fatalf("%s %q gives %s, which SQL refuses", typ, in, out)
				}
				if !sqlString.MatchString(in) {
					t.Fatalf("%s %q accepted as %s", typ, in, out)
				}
			}
		}
	}
	// NUL would end the DDL statement in the driver: refused everywhere.
	if _, err := Normalize("text", js("a\x00b")); err == nil {
		t.Fatal("NUL accepted")
	}
	if _, err := SQL(js("'a\x00b'")); err == nil {
		t.Fatal("a stored NUL literal accepted")
	}
}

// SQL is the literal rule reconcile/sqlite always had; it does not change.
func TestSQLLiterals(t *testing.T) {
	for in, want := range map[string]string{
		``: ``, `null`: `NULL`, `true`: `1`, `false`: `0`, `5`: `5`, `-1.5e3`: `-1.5e3`,
		`"null"`: `NULL`, `"7"`: `7`, `"'a''b'"`: `'a''b'`,
	} {
		got, err := SQL(json.RawMessage(in))
		if err != nil || got != want {
			t.Errorf("SQL(%s) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{`"x"`, `"'a'b'"`, `[1]`, `{}`, `"CURRENT_TIMESTAMP"`, `"1;"`} {
		if got, err := SQL(json.RawMessage(in)); err == nil {
			t.Errorf("SQL(%s) = %q, want refused", in, got)
		}
	}
}
