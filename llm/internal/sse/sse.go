// Package sse reads server-sent events (text/event-stream), as much of the
// format as the LLM APIs use: "event:" and "data:" fields, comment lines,
// and a blank line after each event.
package sse

import (
	"bufio"
	"io"
	"strings"
)

// Event is one dispatched event.
type Event struct {
	Type string // the "event:" field, empty if absent
	Data string // "data:" lines joined with "\n"
}

// Reader yields events from a stream.
type Reader struct {
	sc  *bufio.Scanner
	cur Event
}

// NewReader reads r. A single line may be up to 8 MiB.
func NewReader(r io.Reader) *Reader {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 8<<20)
	return &Reader{sc: sc}
}

// Next advances to the next event and reports whether there is one. An event
// still open when the stream ends is delivered.
func (r *Reader) Next() bool {
	var (
		typ   string
		data  []string
		fresh = true
	)
	for r.sc.Scan() {
		line := strings.TrimRight(r.sc.Text(), "\r")
		if line == "" {
			if fresh {
				continue
			}
			r.cur = Event{Type: typ, Data: strings.Join(data, "\n")}
			return true
		}
		if strings.HasPrefix(line, ":") {
			continue // comment or keep-alive
		}
		name, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch name {
		case "event":
			typ, fresh = value, false
		case "data":
			data, fresh = append(data, value), false
		}
	}
	if !fresh {
		r.cur = Event{Type: typ, Data: strings.Join(data, "\n")}
		return true
	}
	return false
}

// Event returns the current event.
func (r *Reader) Event() Event { return r.cur }

// Err returns the read error, if any.
func (r *Reader) Err() error { return r.sc.Err() }
