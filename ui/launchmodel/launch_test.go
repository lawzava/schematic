package launchmodel

import (
	"net"
	"reflect"
	"testing"
)

func TestLocalOnlyLinks(t *testing.T) {
	for _, host := range []string{"localhost", "app.LOCALHOST.", net.IPv4(127, 0, 0, 2).String(), "[" + net.IPv6loopback.String() + "]"} {
		if !(Link{URL: "http://" + host + ":8001/prod/poll"}).LocalOnly() {
			t.Errorf("missing device warning for %s", host)
		}
	}
	for _, dest := range []string{"", "https://localhost.example/prod", "https://app.example/prod/localhost"} {
		if (Link{URL: dest}).LocalOnly() {
			t.Errorf("incorrect device warning for %q", dest)
		}
	}
}

func TestPublishPrefersLiveLinksEvenAfterPreview(t *testing.T) {
	if !reflect.DeepEqual(Environments(false), []string{"draft", "prod"}) ||
		!reflect.DeepEqual(Environments(true), []string{"prod", "draft"}) {
		t.Fatal("preview should lead before publishing, live after publishing")
	}
}

func TestEmptyHintOnlyWithoutWelcomeOrContent(t *testing.T) {
	c := Canvas{Connected: true, Ready: true, Selecting: true}
	if c.EmptyHint() != "" {
		t.Fatal("hint behind welcome")
	}
	c.Dismissed = true
	if c.EmptyHint() != "No blocks yet. Choose Add to start." {
		t.Fatal("missing next action after dismissal")
	}
	c.Ink = true
	if c.EmptyHint() != "" {
		t.Fatal("hint over ink")
	}
}

func TestPublishedLinks(t *testing.T) {
	list := Listing{AppsOrigin: "https://apps.example/", ProdOrigin: "http://live.example:9000",
		Routes: []Route{
			{"draft", "/draft/poll/vote", "GET"}, {"prod", "/prod/poll/vote", "GET"},
			{"draft", "/draft/poll/yes", "POST"}, {"draft", "/draft/poll/{id}", "GET"},
			{"draft", "/prod/poll/vote", "GET"}, {"draft", "//other.example", "GET"},
			{"draft", "/draft/../prod/web/", "GET"}, {"prod", "/prod/web/", "GET"},
		}}
	draft := list.Links("https://editor.example", "draft")
	prod := list.Links("https://editor.example", "prod")
	if len(draft) != 1 || draft[0].URL != "https://apps.example/draft/poll/vote" ||
		len(prod) != 2 || prod[0].URL != "http://live.example:9000/prod/poll/vote" || prod[1].URL != "http://live.example:9000/prod/web/" {
		t.Fatalf("draft %+v, prod %+v", draft, prod)
	}
}

func TestOriginHints(t *testing.T) {
	local := net.IPv4(127, 0, 0, 1).String()
	for _, host := range []string{"localhost", local, "[" + net.IPv6loopback.String() + "]"} {
		if got := origin("http://"+host+":8080", ":8001"); got != "http://"+host+":8001" {
			t.Errorf("local host %s: %q", host, got)
		}
	}
	for _, editor := range []string{"https://localhost", "http://localhost.example", "http://editor.example", "https://editor.example"} {
		if got := origin(editor, ":8001"); got != "" {
			t.Errorf("guessed %q from %q", got, editor)
		}
	}
	for _, hint := range []string{"", ":0", ":65536", ":x", ":8001/", "//apps.example", "ftp://apps.example", "https://apps.example/base", "https://apps.example?x", "https://apps.example:70000", "https://apps.example#x", "https://user@apps.example", "https://[example]"} {
		if got := origin("http://localhost", hint); got != "" {
			t.Errorf("accepted %q as %q", hint, got)
		}
	}
}

func TestMissingOriginKeepsPathButNeverInventsALink(t *testing.T) {
	list := Listing{AppsOrigin: ":8001", Routes: []Route{{"draft", "/draft/poll/vote", "GET"}}}
	links := list.Links("https://editor.example", "draft")
	if len(links) != 1 || links[0].Path != "/draft/poll/vote" || links[0].URL != "" {
		t.Fatalf("remote editor got %+v", links)
	}
	if prod := list.Links("http://localhost", "prod"); len(prod) != 0 {
		t.Fatalf("unpublished prod got %+v", prod)
	}
}

func TestWelcomeOnlyOnConnectedBlankCanvas(t *testing.T) {
	blank := Canvas{Connected: true, Ready: true, Selecting: true}
	if !blank.Welcome() || blank.Apps() {
		t.Fatal("expected welcome, no apps")
	}
	for _, change := range []func(*Canvas){
		func(c *Canvas) { c.Connected = false }, func(c *Canvas) { c.Ready = false },
		func(c *Canvas) { c.Selecting = false }, func(c *Canvas) { c.Ink = true },
		func(c *Canvas) { c.Blocks = true }, func(c *Canvas) { c.Dismissed = true },
	} {
		c := blank
		change(&c)
		if c.Welcome() || c.Apps() != c.Blocks {
			t.Fatalf("wrong visibility: %+v", c)
		}
	}
	if !(Canvas{Prod: true}).Apps() {
		t.Fatal("empty draft hid published prod")
	}
}
