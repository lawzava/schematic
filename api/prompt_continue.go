package api

import (
	"time"

	"github.com/lawzava/schematic/llm/edit"
)

// Continuation memory (issue #116): per project and session, the last request
// that stopped before it finished, so the next prompt ("continue") can finish
// it. It lives in memory, like proposals. Abandoned tab sessions must not pile
// up, so entries expire and the store is bounded per project, in total and in
// bytes; the oldest go first.
const (
	continuationTTL            = time.Hour
	maxContinuationsPerProject = 50
	maxContinuations           = 500
	maxContinuationBytes       = 2 << 20
)

type continuation struct {
	project, session string
	prev             edit.Previous
	at               time.Time
	size             int
}

// continuations is not safe for concurrent use; llmRuntime's lock guards it.
type continuations struct {
	now   func() time.Time
	list  []*continuation // oldest first
	bytes int
}

func newContinuations(now func() time.Time) *continuations {
	return &continuations{now: now}
}

func continuationSize(project, session string, p edit.Previous) int {
	n := len(project) + len(session) + len(p.Prompt) + len(p.Stop)
	for _, a := range p.Applied {
		n += len(a)
	}
	return n
}

// put stores p for the session, replacing what it had, then evicts.
func (c *continuations) put(project, session string, p edit.Previous) {
	c.drop(project, session)
	c.expire()
	e := &continuation{project: project, session: session, prev: p, at: c.now(), size: continuationSize(project, session, p)}
	c.list = append(c.list, e)
	c.bytes += e.size
	perProject := 0
	for _, x := range c.list {
		if x.project == project {
			perProject++
		}
	}
	for i := 0; perProject > maxContinuationsPerProject && i < len(c.list); {
		if c.list[i].project == project {
			c.remove(i)
			perProject--
			continue
		}
		i++
	}
	for len(c.list) > 0 && (len(c.list) > maxContinuations || c.bytes > maxContinuationBytes) {
		c.remove(0)
	}
}

// get returns the session's unexpired continuation, if any.
func (c *continuations) get(project, session string) *edit.Previous {
	c.expire()
	for _, x := range c.list {
		if x.project == project && x.session == session {
			p := x.prev
			p.Applied = append([]string(nil), x.prev.Applied...)
			return &p
		}
	}
	return nil
}

func (c *continuations) drop(project, session string) {
	for i, x := range c.list {
		if x.project == project && x.session == session {
			c.remove(i)
			return
		}
	}
}

func (c *continuations) len() int { return len(c.list) }

func (c *continuations) expire() {
	cutoff := c.now().Add(-continuationTTL)
	for len(c.list) > 0 && !c.list[0].at.After(cutoff) {
		c.remove(0)
	}
}

func (c *continuations) remove(i int) {
	c.bytes -= c.list[i].size
	c.list = append(c.list[:i:i], c.list[i+1:]...)
}
