package logic

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Event is a row event raised by a write through the Data API: the in-process
// event bus of M4.2. Name is "<table>.created", "<table>.updated" or
// "<table>.deleted"; Source is the ID of the data block that owns the table.
// Depth counts the logic runs that led to the event, which stops a handler
// that writes the table it listens to from looping.
type Event struct {
	Source  string
	Name    string
	Payload map[string]any
	Depth   int
}

// Publish delivers an event to the trigger.event triggers that name its
// source and match its name, each as its own run. It returns at once; Wait
// blocks until the runs finish.
func (e *Executor) Publish(ev Event) {
	if ev.Depth > DefaultMaxEventDepth {
		e.log.Warn("logic: event dropped, handlers keep raising events", "event", ev.Name, "depth", ev.Depth)
		return
	}
	m := e.model.Load()
	for _, b := range m.Logics {
		for _, t := range b.Triggers {
			if t.Kind != TriggerEvent || t.Source == "" || t.Source != ev.Source || !eventMatches(t.Event, ev.Name) {
				continue
			}
			// Admission is a try: nothing waits to be admitted, so a burst
			// cannot pile up goroutines that hold payloads. An admitted run
			// waits for a run slot under the deadline it got at admission.
			select {
			case e.admit <- struct{}{}:
			default:
				e.reject(b, t)
				continue
			}
			// The deadline starts now, not when a slot frees up: waiting in
			// the queue counts against the run's timeout.
			admitted := e.cfg.Now().UTC()
			ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), keyEventDepth, ev.Depth), e.runTimeout(b))
			e.wg.Add(1)
			go func() {
				defer e.wg.Done()
				defer cancel()
				defer func() { <-e.admit }()
				select {
				case e.sem <- struct{}{}:
				case <-ctx.Done():
					e.expire(b, t, admitted)
					return
				}
				defer func() { <-e.sem }()
				if ctx.Err() != nil { // both were ready: the deadline wins
					e.expire(b, t, admitted)
					return
				}
				_, _ = e.run(ctx, m, b, t, ev.Payload, false)
			}()
		}
	}
}

// reject records an event that found no free slot. The record carries no
// payload.
func (e *Executor) reject(b *Block, t *Trigger) {
	now := e.cfg.Now().UTC()
	e.record(Run{
		ID: "r" + strconv.FormatInt(e.seq.Add(1), 10), Block: b.ID, Trigger: t.ID, TriggerKind: t.Kind,
		Status: StatusRejected, Error: "event dropped: too many event runs are running or waiting",
		StartedAt: now, EndedAt: now, Steps: []StepRun{},
	})
	e.log.Debug("logic: event dropped, event runs are full", "block", b.ID, "trigger", t.ID)
}

// expire records an event whose deadline passed while it waited for a run
// slot. Nothing ran.
func (e *Executor) expire(b *Block, t *Trigger, admitted time.Time) {
	now := e.cfg.Now().UTC()
	e.record(Run{
		ID: "r" + strconv.FormatInt(e.seq.Add(1), 10), Block: b.ID, Trigger: t.ID, TriggerKind: t.Kind,
		Status: StatusTimeout, Error: "the run's deadline passed while it waited for a free slot",
		StartedAt: admitted, EndedAt: now, DurationMS: now.Sub(admitted).Milliseconds(), Steps: []StepRun{},
	})
}

// eventMatches compares a trigger's event with a raised one. A "*" table in the
// trigger matches every table.
func eventMatches(pattern, name string) bool {
	if pattern == name {
		return true
	}
	table, verb, ok := strings.Cut(pattern, ".")
	if !ok || table != "*" {
		return false
	}
	_, nameVerb, ok := strings.Cut(name, ".")
	return ok && nameVerb == verb
}

// tap wraps the Data API: a successful write raises a row event. Reads and
// failed writes pass through untouched.
func (e *Executor) tap(next http.Handler) http.Handler {
	if next == nil {
		return nil
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		verb := ""
		switch r.Method {
		case http.MethodPost:
			verb = "created"
		case http.MethodPatch:
			verb = "updated"
		case http.MethodDelete:
			verb = "deleted"
		default:
			next.ServeHTTP(w, r)
			return
		}
		cw := &captureWriter{ResponseWriter: w}
		next.ServeHTTP(cw, r)
		if cw.status < 200 || cw.status > 299 {
			return
		}
		rest, ok := strings.CutPrefix(r.URL.EscapedPath(), "/tables/")
		if !ok {
			return
		}
		tableSeg, idSeg, _ := strings.Cut(rest, "/")
		table, err := url.PathUnescape(tableSeg)
		if err != nil {
			return
		}
		source := e.model.Load().tables[table]
		if source == "" {
			return
		}
		payload := map[string]any{"table": table, "event": verb}
		if id, err := url.PathUnescape(idSeg); err == nil && id != "" {
			payload["id"] = id
		}
		if cw.body.Len() > 0 && !cw.truncated {
			var row map[string]any
			if json.Unmarshal(cw.body.Bytes(), &row) == nil {
				payload["row"] = row
			}
		}
		depth, _ := r.Context().Value(keyEventDepth).(int)
		e.Publish(Event{Source: source, Name: table + "." + verb, Payload: payload, Depth: depth + 1})
	})
}

// captureWriter forwards a response and keeps a bounded copy of its body.
type captureWriter struct {
	http.ResponseWriter
	status    int
	body      bytes.Buffer
	truncated bool
}

const maxCapture = 64 << 10

func (c *captureWriter) WriteHeader(code int) {
	if c.status == 0 {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

func (c *captureWriter) Write(b []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	if c.body.Len()+len(b) > maxCapture {
		c.truncated = true
	} else {
		c.body.Write(b)
	}
	return c.ResponseWriter.Write(b)
}

func (c *captureWriter) Flush() {
	if f, ok := c.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
