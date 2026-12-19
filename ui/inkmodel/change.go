package inkmodel

import (
	"encoding/json"
	"fmt"
)

// AddArgs builds one ink.add operation's arguments. Validate the same encoding
// read from snapshots so a bad sample never enters the ordered write queue.
func AddArgs(id string, s Stroke) (json.RawMessage, error) {
	if len(s.Points) > MaxPoints {
		return nil, fmt.Errorf("ink: more than %d points", MaxPoints)
	}
	b, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	if _, err = Decode(b); err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		ID      string          `json:"id"`
		Strokes json.RawMessage `json:"strokes"`
	}{id, b})
}

// RemoveArgs builds the ink.remove arguments for a known snapshot row.
func RemoveArgs(id string) json.RawMessage {
	b, _ := json.Marshal(struct {
		ID string `json:"id"`
	}{id})
	return b // a string always marshals
}
