// Package jsdesc turns what the browser hands to an error handler into a
// short message. A rejection reason or error payload can be any JS value,
// including null and undefined, and calling toString on those throws, which
// panics through syscall/js. The browser build reads a value into Value with
// guarded calls; Describe is the pure part.
package jsdesc

// MaxLen bounds a described value.
const MaxLen = 300

// Kind is the JS type of a value.
type Kind int

const (
	Undefined Kind = iota
	Null
	Boolean
	Number
	String
	Symbol
	Object
	Function
)

// Value is what the browser build read from a JS value.
type Value struct {
	Kind Kind
	// Text is the string, or the rendering of a number or boolean.
	Text string
	// Name and Message are set for Error-like objects.
	Name, Message string
	// JSON is JSON.stringify of an object, empty if it failed.
	JSON string
}

// Describe returns a message for v. It never fails.
func Describe(v Value) string {
	var s string
	switch v.Kind {
	case Undefined:
		s = "undefined"
	case Null:
		s = "null"
	case Boolean, Number:
		s = v.Text
	case String:
		s = v.Text
		if s == "" {
			s = "(empty string)"
		}
	case Symbol:
		s = "[symbol]"
	case Function:
		s = "[function]"
	case Object:
		switch {
		case v.Message != "" && v.Name != "":
			s = v.Name + ": " + v.Message
		case v.Message != "":
			s = v.Message
		case v.JSON != "":
			s = v.JSON
		default:
			s = "[object]"
		}
	default:
		s = "[unknown]"
	}
	if len(s) > MaxLen {
		s = s[:MaxLen] + "..."
	}
	return s
}
