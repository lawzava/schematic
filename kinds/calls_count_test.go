package kinds_test

import "testing"

func TestM6CountRequiresReadGrant(t *testing.T) {
	for _, mode := range []string{"read", "readwrite", "write"} {
		f := graph(t)
		f.ok(node(1, "data", 0, m6Data), node(2, "logic", 0, `{}`),
			edge(20, 2, "data-api", 1, "data-api", `{"mode":"`+mode+`"}`))
		count := node(11, "step.call", 2, `{"target":"n1","action":"count","table":"orders"}`)
		if mode == "write" {
			f.invalid(`reads table "orders" (count)`, count)
		} else {
			f.ok(count)
		}
	}
}
