package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lawzava/schematic/model"
)

func TestM1_11TimelineLatestAndOlderPages(t *testing.T) {
	e := newEnv(t)
	for i := range 7 {
		e.addNode(fmt.Sprintf("node-%d", i))
	}
	var page struct {
		Items []timelineItem
		Next  int64
		More  bool
	}
	e.get("/timeline?before=0&limit=3", &page)
	if len(page.Items) != 3 || !page.More || page.Items[0].ID != 5 || page.Next != 5 {
		t.Fatalf("latest=%+v", page)
	}
	e.get("/timeline?before=5&limit=3", &page)
	if len(page.Items) != 3 || !page.More || page.Items[0].ID != 2 || page.Next != 2 {
		t.Fatalf("older=%+v", page)
	}
	e.get("/timeline?before=2&limit=3", &page)
	if len(page.Items) != 1 || page.More || page.Items[0].ID != 1 || page.Next != 1 {
		t.Fatalf("oldest=%+v", page)
	}
	for _, query := range []string{"before=-1", "before=no", "before=0&after=1"} {
		r := httptest.NewRequest("GET", "/api/projects/"+e.project+"/timeline?"+query, nil)
		w := httptest.NewRecorder()
		New(Config{Model: e.store, Live: e.live}).ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", query, w.Code, w.Body.String())
		}
	}
}

func TestM1_11EventOperationsCarryTimelineIdentity(t *testing.T) {
	e := newEnv(t)
	node := e.addNode("block")
	e.must(e.change(tabUser, e.head(), model.NodeSetIntent{ID: node, Text: "reason"}))
	events, resync, err := e.live.backlog(context.Background(), e.project, 0, e.live.Seq())
	if err != nil || resync {
		t.Fatalf("backlog: %v %v", resync, err)
	}
	for _, event := range events {
		var got struct {
			Actor     model.Actor
			CreatedAt string
			Ops       []struct {
				ID   int64
				Type string
			}
		}
		if err := json.Unmarshal(event.Data, &got); err != nil {
			t.Fatal(err)
		}
		if len(got.Ops) != 1 || got.Ops[0].ID <= 0 || got.Actor.Session != tabUser.Session || got.CreatedAt == "" {
			t.Fatalf("event=%s", event.Data)
		}
	}
}

func TestM1_11DisconnectKeepsOwnerOutsideLoadedPage(t *testing.T) {
	e := newEnv(t)
	from, to := e.addNode("from"), e.addNode("to")
	connected := e.must(e.change(tabUser, e.head(), model.EdgeConnect{From: from, FromPort: "out", To: to, ToPort: "in"}))
	e.must(e.change(tabUser, e.head(), model.EdgeDisconnect{ID: connected.IDs[0]}))
	var page struct {
		Items []struct{ Type, Owner string }
	}
	e.get("/timeline?before=0&limit=1", &page)
	if len(page.Items) != 1 || page.Items[0].Type != "edge.disconnect" || page.Items[0].Owner != from {
		t.Fatalf("bounded disconnect=%+v", page)
	}
	events, _, err := e.live.backlog(context.Background(), e.project, 0, e.live.Seq())
	if err != nil {
		t.Fatal(err)
	}
	var event struct{ Ops []struct{ Owner string } }
	if err := json.Unmarshal(events[len(events)-1].Data, &event); err != nil {
		t.Fatal(err)
	}
	if len(event.Ops) != 1 || event.Ops[0].Owner != from {
		t.Fatal("SSE lost disconnected edge owner")
	}
}
