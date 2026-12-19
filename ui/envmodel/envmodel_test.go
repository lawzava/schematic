package envmodel

import (
	"strings"
	"testing"
)

const listBody = `{"values":[
 {"name":"API_TOKEN","secret":true,"set":true,"hint":"…ab12"},
 {"name":"MAIL_KEY","secret":true,"set":true},
 {"name":"SENDER","secret":false,"set":true,"value":"app@example.test"}]}`

func TestParseListAndNames(t *testing.T) {
	list, err := ParseList([]byte(listBody))
	if err != nil || len(list) != 3 || !list[0].Secret || list[2].Value != "app@example.test" {
		t.Fatalf("ParseList = %+v, %v", list, err)
	}
	if got := strings.Join(Names(list), ","); got != "API_TOKEN,MAIL_KEY,SENDER" {
		t.Fatalf("Names = %s", got)
	}
	for _, bad := range []string{`nope`, `{"values":[{"name":"","set":true}]}`, `{"values":[{"name":"A B","set":true}]}`} {
		if _, err := ParseList([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if list, err := ParseList([]byte(`{"values":[]}`)); err != nil || len(list) != 0 {
		t.Fatalf("empty = %+v, %v", list, err)
	}
}

func TestLineNeverShowsMoreThanTheAPIGave(t *testing.T) {
	list, _ := ParseList([]byte(listBody))
	want := []string{"Secret · set · …ab12", "Secret · set", "Value · app@example.test"}
	for i, e := range list {
		if got := Line(e); got != want[i] {
			t.Errorf("Line(%s) = %q, want %q", e.Name, got, want[i])
		}
	}
	// A long plain value is cut for the row.
	long := Entry{Name: "LONG", Value: strings.Repeat("x", 300), Set: true}
	if got := Line(long); len([]rune(got)) > 90 {
		t.Errorf("long line = %d runes", len([]rune(got)))
	}
}

func TestPathsAndBody(t *testing.T) {
	if got := ListPath("p 1"); got != "/api/projects/p%201/environments/draft/values" {
		t.Fatalf("ListPath = %s", got)
	}
	if got := ValuePath("p", "MAIL_KEY"); got != "/api/projects/p/environments/draft/values/MAIL_KEY" {
		t.Fatalf("ValuePath = %s", got)
	}
	if got := string(SetBody("tab-1", "a\"b", true)); got != `{"actor":{"type":"user","session":"tab-1"},"value":"a\"b","secret":true}` {
		t.Fatalf("SetBody = %s", got)
	}
	if got := string(SetBody("tab-1", "x", false)); got != `{"actor":{"type":"user","session":"tab-1"},"value":"x","secret":false}` {
		t.Fatalf("SetBody = %s", got)
	}
}

func TestDeleteBodyCarriesTheUserActor(t *testing.T) {
	if got := string(DeleteBody("tab-1")); got != `{"actor":{"type":"user","session":"tab-1"}}` {
		t.Fatalf("DeleteBody = %s", got)
	}
}

func TestValidate(t *testing.T) {
	for _, ok := range []string{"A", "MAIL_KEY", "a1_b2", strings.Repeat("A", 64)} {
		if r := Validate(ok, "v", false); r != "" {
			t.Errorf("Validate(%q) = %q", ok, r)
		}
	}
	for _, bad := range []string{"", "1A", "A-B", "A B", strings.Repeat("A", 65)} {
		if Validate(bad, "v", false) == "" {
			t.Errorf("Validate(%q) accepted", bad)
		}
	}
	if Validate("OK", "", true) == "" {
		t.Error("an empty secret was accepted")
	}
	if Validate("OK", "", false) != "" {
		t.Error("an empty plain value was refused")
	}
}

func TestErrorMessageNamesNoValue(t *testing.T) {
	if got := ErrorMessage(503, `{"error":"this server has no encryption key, so it cannot keep secrets"}`); !strings.Contains(got, "encryption key") {
		t.Fatalf("message = %q", got)
	}
	if got := ErrorMessage(0, ""); !strings.Contains(got, "Cannot reach") {
		t.Fatalf("message = %q", got)
	}
}
