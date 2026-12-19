package form

import (
	"encoding/json"
	"strings"
)

// Fingerprint identifies what a pointer points at, so that an edit made for one
// item of a list is not sent for another after the list shifted: the "id" of
// every array element on the path, and with withValue the value found there
// (an absent value differs from an empty one).
func Fingerprint(config json.RawMessage, path string, withValue bool) string {
	cur, err := decode(config)
	var sb strings.Builder
	if err == nil {
		for _, t := range Tokens(path) {
			switch c := cur.(type) {
			case map[string]any:
				cur = c[t]
			case []any:
				i, ok := atoiIndex(t, len(c))
				if !ok {
					cur = nil
					break
				}
				cur = c[i]
				if m, isObj := cur.(map[string]any); isObj {
					if id, has := m["id"].(string); has {
						sb.WriteString("#" + id + ";")
					}
				}
			default:
				cur = nil
			}
		}
	}
	if withValue {
		if v, ok := Lookup(config, path); ok {
			sb.WriteString("=" + string(v))
		} else {
			sb.WriteString("\x00absent")
		}
	}
	return sb.String()
}

func atoiIndex(s string, n int) (int, bool) {
	i := 0
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		i = i*10 + int(r-'0')
	}
	return i, i < n
}
