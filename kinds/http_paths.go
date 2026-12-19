package kinds

import (
	"encoding/json"
	"fmt"

	"github.com/lawzava/schematic/internal/routepath"
	"github.com/lawzava/schematic/model"
)

type httpRoute struct{ Method, Path string }

func httpRouteOf(n model.Node) httpRoute {
	var r httpRoute
	_ = json.Unmarshal(n.Config, &r)
	return r
}

// checkHTTPPath checks a trigger.http node that the change writes: its path
// must parse as a pattern (internal/routepath), and no other HTTP trigger of
// the same logic block with the same method may match a path it matches.
// nodes is the final graph of the change. A trigger whose method and path did
// not change is not checked, so a model stored before this check keeps
// loading; the problem lands on the trigger the change wrote.
func checkHTTPPath(n model.Node, nodes []model.Node, before ModelView) []Problem {
	if n.Kind != "trigger.http" {
		return nil
	}
	mine := httpRouteOf(n)
	if b, ok := before.Node(n.ID); ok && b.Kind == n.Kind && httpRouteOf(b) == mine {
		return nil
	}
	pattern, err := routepath.Parse(mine.Path)
	if err != nil {
		return []Problem{{NodeID: n.ID, Path: "/path", Message: err.Error()}}
	}
	for _, other := range nodes {
		if other.ID == n.ID || other.Kind != "trigger.http" || other.ParentID != n.ParentID {
			continue
		}
		theirs := httpRouteOf(other)
		if theirs.Method != mine.Method {
			continue
		}
		p, err := routepath.Parse(theirs.Path)
		if err != nil || !routepath.Overlaps(pattern, p) {
			continue
		}
		return []Problem{{NodeID: n.ID, Path: "/path", Message: fmt.Sprintf(
			"%s %s overlaps trigger %s (%s %s): two HTTP triggers of one logic block with the same method cannot match the same path.",
			mine.Method, mine.Path, other.Slug, theirs.Method, theirs.Path)}}
	}
	return nil
}
