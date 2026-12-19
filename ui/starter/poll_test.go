package starter

import (
	"strings"
	"testing"
)

func TestPollQuestion(t *testing.T) {
	for _, q := range []string{"  ", "one\ntwo", "x\x00", "\xff", strings.Repeat("界", 121)} {
		if body, err := Poll("tab", "key", 0, q, func() string { return "id" }); err == nil || body != nil {
			t.Errorf("accepted %q", q)
		}
	}
}
