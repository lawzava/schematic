// Package sqldefault is the one rule for a column default: which stored
// values are SQL literals that reconcile/sqlite writes into DDL (SQL), and how
// kinds turns what a person or an agent typed into such a value (Normalize).
// SQL never builds an expression: a default is a quoted text literal, a
// number, a boolean or NULL, or it is refused. Normalize only ever returns a
// value SQL accepts, so it cannot widen what reaches SQLite.
package sqldefault

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
)

var number = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)
var sqlString = regexp.MustCompile(`^'([^']|'')*'$`)

// ErrNotLiteral is the error of SQL for a value that is not a literal.
var ErrNotLiteral = errors.New("default must be a SQL literal (quoted text, number, boolean or NULL)")

// SQL returns the SQL literal of a stored default: "" for none; NULL for
// JSON null or the string NULL (any case); 1 or 0 for a boolean; a JSON
// number, or a string that is a number or a quoted SQL text literal, as
// written. Anything else, and a NUL character (which would end the DDL
// statement in the driver), is refused.
func SQL(raw json.RawMessage) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}
	if v == nil {
		return "NULL", nil
	}
	switch v := v.(type) {
	case bool:
		if v {
			return "1", nil
		}
		return "0", nil
	case float64:
		if number.Match(raw) {
			return string(raw), nil
		}
	case string:
		upper := strings.ToUpper(v)
		if upper == "NULL" {
			return upper, nil
		}
		if number.MatchString(v) || (sqlString.MatchString(v) && !strings.ContainsRune(v, 0)) {
			return v, nil
		}
	}
	return "", ErrNotLiteral
}

// Normalize turns a default as typed into a stored default for a column of
// type columnType (the kinds column types: text, integer, real, boolean,
// blob). A value SQL already accepts keeps its bytes, with two exceptions: a
// boolean column reads the strings true and false as booleans, and a string
// in a text column that is not NULL or a quoted literal is the text itself,
// quoted with each ' doubled (unknown is stored as 'unknown', 1.50 as
// '1.50'). In a number or boolean column a number loses surrounding spaces.
// Anything else is refused with what the column takes. An absent default
// stays absent. kinds applies it only to defaults a change writes.
func Normalize(columnType string, raw json.RawMessage) (json.RawMessage, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return raw, nil
	}
	var s string
	isString := bytes.TrimSpace(raw)[0] == '"' && json.Unmarshal(raw, &s) == nil
	if isString && columnType == "boolean" {
		switch strings.ToLower(strings.TrimSpace(s)) {
		case "true":
			return json.RawMessage(`true`), nil
		case "false":
			return json.RawMessage(`false`), nil
		}
	}
	// In a text column a string is text, also when it reads as a number
	// ("1.50" stays 1.50, not the number 1.5), unless it is NULL or already
	// a quoted literal.
	textString := isString && columnType == "text" && !strings.EqualFold(s, "NULL") && !sqlString.MatchString(s)
	if _, err := SQL(raw); err == nil && !textString {
		return raw, nil
	}
	if isString {
		var candidate string
		switch columnType {
		case "text":
			candidate = "'" + strings.ReplaceAll(s, "'", "''") + "'"
		case "integer", "real", "boolean":
			candidate = strings.TrimSpace(s)
		}
		if candidate != "" {
			out, _ := json.Marshal(candidate)
			if _, err := SQL(out); err == nil {
				return out, nil
			}
		}
	}
	switch columnType {
	case "text":
		if isString && strings.ContainsRune(s, 0) {
			return nil, errors.New("the default cannot hold a NUL character")
		}
		return nil, errors.New("the default must be text, a number or NULL")
	case "integer", "real":
		return nil, errors.New("the default must be a number, for example 0, or NULL")
	case "boolean":
		return nil, errors.New("the default must be true, false or NULL")
	}
	return nil, errors.New("the default must be a quoted SQL text literal such as 'x', a number or NULL")
}
