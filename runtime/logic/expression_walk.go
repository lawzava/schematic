package logic

import (
	"errors"
	"reflect"

	"github.com/expr-lang/expr/builtin"
)

// Builtins that walk a whole value. A value built with shared references is
// small in memory and huge when walked, so these are charged to the operation
// budget, check the context, and cap their output.

// guardString is string(): scalars as the stock builtin renders them, lists
// and maps as bounded JSON. The stock builtin prints a whole value, and a value
// with shared references prints exponentially large.
func guardString(b *budget, args []any) (any, error) {
	if len(args) != 1 {
		return nil, errors.New("expression failed")
	}
	if s, ok := args[0].(string); ok {
		return s, nil
	}
	if isScalar(args[0]) {
		f := builtin.Builtins[builtin.Index["string"]]
		return f.Fast(args[0]), nil
	}
	// Everything else is walked by the bounded encoder; the stock formatter
	// is never used on it. What the encoder cannot walk is an error.
	out, err := encodeJSON(b.ctx, args[0], maxValueBytes)
	if err != nil {
		if b.err == nil && b.ctx.Err() == nil {
			b.err = errSize
		}
		return nil, errSize
	}
	if err := b.build(int64(len(out))); err != nil {
		return nil, err
	}
	return string(out), nil
}

// guardFlatten is flatten() with the walk charged to the operation budget and
// the result capped, so a shared structure cannot be expanded.
func guardFlatten(b *budget, args []any) (any, error) {
	if len(args) != 1 {
		return nil, errors.New("expression failed")
	}
	out := []any{}
	var walk func(v any, depth int) error
	walk = func(v any, depth int) error {
		if err := b.spend(1); err != nil {
			return err
		}
		if depth > maxEncodeDepth {
			b.err = errSize
			return b.err
		}
		rv := reflect.ValueOf(v)
		if v == nil || (rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array) {
			if len(out) >= maxValueItems {
				b.err = errSize
				return b.err
			}
			out = append(out, v)
			return nil
		}
		for i := 0; i < rv.Len(); i++ {
			if err := walk(rv.Index(i).Interface(), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	rv := reflect.ValueOf(args[0])
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil, errors.New("expression failed")
	}
	for i := 0; i < rv.Len(); i++ {
		if err := walk(rv.Index(i).Interface(), 1); err != nil {
			return nil, err
		}
	}
	return out, nil
}
