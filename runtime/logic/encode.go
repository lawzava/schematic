package logic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// One bounded serializer for every run value that leaves the evaluator: a
// respond body, a respond header, a step.call request body or filter, and a
// value handed to another logic block.
//
// An expression can build a value that is small in memory and enormous as
// JSON, because arrays and maps may share references: doubling a list thirty
// times takes thirty steps and has a billion leaves. The encoder writes into a
// buffer that fails as soon as it passes a byte cap, so the work is bounded by
// the cap, limits the depth, and checks the run's context while it walks, so
// it cannot outlive the deadline. Errors say what was too large, not the value.

const (
	// maxEncodeBytes caps a respond body and a step payload.
	maxEncodeBytes = 1 << 20
	// maxHeaderBytes caps one header value or one key or filter text.
	maxHeaderBytes = 8 << 10
	// maxEncodeDepth caps nesting.
	maxEncodeDepth = 100
	// ctxCheckEvery is how many values the walk visits between context checks.
	ctxCheckEvery = 256
)

var (
	errTooLarge = errors.New("value is too large to send")
	errTooDeep  = errors.New("value is nested too deeply to send")
)

type encoder struct {
	ctx   context.Context
	buf   bytes.Buffer
	max   int
	count int
}

// encodeJSON returns v as JSON, or an error once the output passes max bytes,
// the nesting passes maxEncodeDepth, or ctx ends.
func encodeJSON(ctx context.Context, v any, max int) ([]byte, error) {
	e := &encoder{ctx: ctx, max: max}
	if err := e.write(v, 0); err != nil {
		return nil, err
	}
	return e.buf.Bytes(), nil
}

// headerText renders a value for a header or a query: scalars as text,
// anything else as bounded JSON.
func headerText(ctx context.Context, v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "", nil
	case string:
		if len(x) > maxHeaderBytes {
			return "", errTooLarge
		}
		return x, nil
	case bool, int, int64, float64:
		return fmt.Sprint(x), nil
	}
	b, err := encodeJSON(ctx, v, maxHeaderBytes)
	return string(b), err
}

func (e *encoder) room(n int) error {
	if e.buf.Len()+n > e.max {
		return errTooLarge
	}
	return nil
}

func (e *encoder) raw(s string) error {
	if err := e.room(len(s)); err != nil {
		return err
	}
	e.buf.WriteString(s)
	return nil
}

func (e *encoder) write(v any, depth int) error {
	if e.count++; e.count%ctxCheckEvery == 0 {
		if err := e.ctx.Err(); err != nil {
			return err
		}
	}
	if depth > maxEncodeDepth {
		return errTooDeep
	}
	switch x := v.(type) {
	case nil:
		return e.raw("null")
	case bool:
		return e.raw(strconv.FormatBool(x))
	case string:
		return e.str(x)
	case int:
		return e.raw(strconv.FormatInt(int64(x), 10))
	case int64:
		return e.raw(strconv.FormatInt(x, 10))
	case float64:
		return e.float(x)
	case json.Number:
		return e.raw(x.String())
	case []any:
		if err := e.raw("["); err != nil {
			return err
		}
		for i, item := range x {
			if i > 0 {
				if err := e.raw(","); err != nil {
					return err
				}
			}
			if err := e.write(item, depth+1); err != nil {
				return err
			}
		}
		return e.raw("]")
	case map[string]any:
		return e.object(len(x), func(yield func(string, any) error) error {
			for _, k := range sortedKeys(x) {
				if err := yield(k, x[k]); err != nil {
					return err
				}
			}
			return nil
		}, depth)
	}
	return e.reflected(reflect.ValueOf(v), depth)
}

func (e *encoder) float(f float64) error {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return errors.New("a number cannot be sent as JSON")
	}
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	return e.raw(string(b))
}

func (e *encoder) str(s string) error {
	// Escaping can grow a string six-fold; refuse before allocating.
	if err := e.room(len(s) + 2); err != nil {
		return err
	}
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return e.raw(string(b))
}

func (e *encoder) object(n int, each func(yield func(string, any) error) error, depth int) error {
	if err := e.raw("{"); err != nil {
		return err
	}
	first := true
	err := each(func(k string, v any) error {
		if !first {
			if err := e.raw(","); err != nil {
				return err
			}
		}
		first = false
		// JSON turns invalid UTF-8 into U+FFFD, so two distinct invalid keys
		// would collide in the output.
		if !utf8.ValidString(k) {
			return errors.New("a map key is not valid UTF-8")
		}
		if err := e.str(k); err != nil {
			return err
		}
		if err := e.raw(":"); err != nil {
			return err
		}
		return e.write(v, depth+1)
	})
	if err != nil {
		return err
	}
	return e.raw("}")
}

// reflected handles the slice and map types the standard library produces
// (for example []string from a builtin) without trusting their size.
func (e *encoder) reflected(rv reflect.Value, depth int) error {
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		if err := e.raw("["); err != nil {
			return err
		}
		for i := 0; i < rv.Len(); i++ {
			if i > 0 {
				if err := e.raw(","); err != nil {
					return err
				}
			}
			if err := e.write(rv.Index(i).Interface(), depth+1); err != nil {
				return err
			}
		}
		return e.raw("]")
	case reflect.Map:
		type entry struct {
			key string
			val any
		}
		entries := make([]entry, 0, rv.Len())
		iter := rv.MapRange()
		for iter.Next() {
			key, err := keyText(iter.Key())
			if err != nil {
				return err
			}
			entries = append(entries, entry{key, iter.Value().Interface()})
		}
		slices.SortStableFunc(entries, func(a, b entry) int { return strings.Compare(a.key, b.key) })
		// Keys that print the same (1 and "1") would make the object
		// ambiguous and its content depend on map order.
		for i := 1; i < len(entries); i++ {
			if entries[i].key == entries[i-1].key {
				return errors.New("two map keys print the same JSON key")
			}
		}
		return e.object(len(entries), func(yield func(string, any) error) error {
			for _, en := range entries {
				if err := yield(en.key, en.val); err != nil {
					return err
				}
			}
			return nil
		}, depth)
	case reflect.Struct:
		// Exported fields, named by their json tag when they have one.
		type field struct {
			name string
			val  any
		}
		var fields []field
		t := rv.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if f.PkgPath != "" {
				continue
			}
			name := f.Name
			if tag, _, _ := strings.Cut(f.Tag.Get("json"), ","); tag == "-" {
				continue
			} else if tag != "" {
				name = tag
			}
			fields = append(fields, field{name, rv.Field(i).Interface()})
		}
		return e.object(len(fields), func(yield func(string, any) error) error {
			for _, f := range fields {
				if err := yield(f.name, f.val); err != nil {
					return err
				}
			}
			return nil
		}, depth)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return e.raw(strconv.FormatInt(rv.Int(), 10))
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return e.raw(strconv.FormatUint(rv.Uint(), 10))
	case reflect.Float32, reflect.Float64:
		return e.float(rv.Float())
	case reflect.String:
		return e.str(rv.String())
	case reflect.Bool:
		return e.raw(strconv.FormatBool(rv.Bool()))
	case reflect.Pointer, reflect.Interface:
		if rv.IsNil() {
			return e.raw("null")
		}
		// One level per hop, so a pointer cycle ends at the depth cap.
		return e.write(rv.Elem().Interface(), depth+1)
	}
	return errors.New("a value of this kind cannot be sent as JSON")
}

// keyText is the JSON object key for a scalar map key. It unwraps one
// interface level and never follows pointers, so a key cannot form a cycle.
func keyText(k reflect.Value) (string, error) {
	if k.Kind() == reflect.Interface {
		if k.IsNil() {
			return "", errors.New("a nil map key cannot be sent as JSON")
		}
		k = k.Elem()
	}
	switch k.Kind() {
	case reflect.String:
		if !utf8.ValidString(k.String()) {
			return "", errors.New("a map key is not valid UTF-8")
		}
		return k.String(), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(k.Int(), 10), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return strconv.FormatUint(k.Uint(), 10), nil
	case reflect.Float32, reflect.Float64:
		return strconv.FormatFloat(k.Float(), 'f', -1, 64), nil
	case reflect.Bool:
		return strconv.FormatBool(k.Bool()), nil
	}
	return "", errors.New("a map key of this kind cannot be sent as JSON")
}

// isScalar reports whether v prints as a single short value.
func isScalar(v any) bool {
	if v == nil {
		return true
	}
	switch reflect.TypeOf(v).Kind() {
	case reflect.Bool, reflect.String, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return true
	}
	return false
}
