package model

import (
	"encoding/json"
	"testing"
)

type emptyObjectDefault struct{ NopValidator }

func (emptyObjectDefault) ValidateNode(n Node, _ ModelView) (json.RawMessage, error) {
	return json.RawMessage(`{"explicit":null,"options":{}}`), nil
}
func TestM3NormalizedEmptyObjectDefault(t *testing.T) {
	f := newFixture(t, WithValidator(emptyObjectDefault{}))
	f.addBlock(user, tid(1), "test", `{"explicit":null}`)
	sources := f.sources(tid(1))
	if sources["/options"].Source != SourceDefault || sources["/explicit"].Source != SourceUser {
		t.Fatalf("sources=%+v", sources)
	}
}
