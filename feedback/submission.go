// Package feedback stores bug and idea reports sent from the UI. A report is
// a note, an optional canvas screenshot, an optional JSON snapshot of UI state
// and a description of the device. MVP 1 moves the store into SQLite; keep
// the Store interface small.
package feedback

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Limits on what a submission may carry. The HTTP layer caps the whole body
// separately.
const (
	MaxNoteBytes       = 20_000
	MaxStateBytes      = 1 << 20
	MaxStateDepth      = 64
	MaxScreenshotBytes = 8 << 20
	maxUserAgentBytes  = 1024
	maxPointerTypes    = 8
	maxPointerTypeLen  = 32
	maxViewportDim     = 100_000
	maxDPR             = 16
	maxTouchPoints     = 1000
)

var (
	// ErrInvalid wraps every validation failure.
	ErrInvalid = errors.New("invalid feedback")
	// ErrNotFound means no such bundle or screenshot.
	ErrNotFound = errors.New("feedback not found")
)

const pngDataURLPrefix = "data:image/png;base64,"

var pngMagic = []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}

// Viewport is the browser viewport in CSS pixels.
type Viewport struct {
	W int `json:"w"`
	H int `json:"h"`
}

// Device describes the browser that sent the report.
type Device struct {
	UserAgent      string   `json:"userAgent"`
	Viewport       Viewport `json:"viewport"`
	DPR            float64  `json:"dpr"`
	MaxTouchPoints int      `json:"maxTouchPoints"`
	PointerTypes   []string `json:"pointerTypes"`
}

// Submission is the request body of POST /api/feedback.
type Submission struct {
	Note string `json:"note"`
	// Screenshot is a PNG data URL. Optional.
	Screenshot string `json:"screenshot,omitempty"`
	// ScreenshotUnavailable is set by a client that tried and failed to
	// capture the canvas.
	ScreenshotUnavailable bool            `json:"screenshotUnavailable,omitempty"`
	State                 json.RawMessage `json:"state,omitempty"`
	Device                Device          `json:"device"`
}

// Bundle is a stored report. The screenshot is kept beside it as a PNG.
type Bundle struct {
	ID                    string          `json:"id"`
	CreatedAt             time.Time       `json:"createdAt"`
	Note                  string          `json:"note"`
	HasScreenshot         bool            `json:"hasScreenshot"`
	ScreenshotUnavailable bool            `json:"screenshotUnavailable,omitempty"`
	State                 json.RawMessage `json:"state,omitempty"`
	Device                Device          `json:"device"`
}

// Summary is one row of the list endpoint.
type Summary struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"createdAt"`
	Note      string    `json:"note"`
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Validate checks every field. It does not decode the screenshot into pixels.
func (s Submission) Validate() error {
	if strings.TrimSpace(s.Note) == "" {
		return invalid("note is empty")
	}
	if len(s.Note) > MaxNoteBytes {
		return invalid("note is longer than %d bytes", MaxNoteBytes)
	}
	if len(s.State) > MaxStateBytes {
		return invalid("state is larger than %d bytes", MaxStateBytes)
	}
	if len(s.State) > 0 && !json.Valid(s.State) {
		return invalid("state is not valid JSON")
	}
	if jsonDepth(s.State) > MaxStateDepth {
		return invalid("state is nested deeper than %d levels", MaxStateDepth)
	}
	if _, err := s.ScreenshotPNG(); err != nil {
		return err
	}
	d := s.Device
	switch {
	case len(d.UserAgent) > maxUserAgentBytes:
		return invalid("device.userAgent is longer than %d bytes", maxUserAgentBytes)
	case d.Viewport.W < 0 || d.Viewport.H < 0 || d.Viewport.W > maxViewportDim || d.Viewport.H > maxViewportDim:
		return invalid("device.viewport is out of range")
	case d.DPR < 0 || d.DPR > maxDPR || d.DPR != d.DPR:
		return invalid("device.dpr is out of range")
	case d.MaxTouchPoints < 0 || d.MaxTouchPoints > maxTouchPoints:
		return invalid("device.maxTouchPoints is out of range")
	case len(d.PointerTypes) > maxPointerTypes:
		return invalid("device.pointerTypes has more than %d entries", maxPointerTypes)
	}
	for _, p := range d.PointerTypes {
		if len(p) > maxPointerTypeLen {
			return invalid("device.pointerTypes entry is too long")
		}
	}
	return nil
}

// jsonDepth returns the deepest array/object nesting of valid JSON. Brackets
// inside strings do not count.
func jsonDepth(b []byte) int {
	depth, deepest := 0, 0
	inString, escaped := false, false
	for _, c := range b {
		switch {
		case inString:
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
		case c == '"':
			inString = true
		case c == '[' || c == '{':
			depth++
			deepest = max(deepest, depth)
		case c == ']' || c == '}':
			depth--
		}
	}
	return deepest
}

// ScreenshotPNG decodes the screenshot data URL. It returns nil, nil when the
// submission has no screenshot.
func (s Submission) ScreenshotPNG() ([]byte, error) {
	if s.Screenshot == "" {
		return nil, nil
	}
	enc, ok := strings.CutPrefix(s.Screenshot, pngDataURLPrefix)
	if !ok {
		return nil, invalid("screenshot is not a PNG data URL")
	}
	if base64.StdEncoding.DecodedLen(len(enc)) > MaxScreenshotBytes {
		return nil, invalid("screenshot is larger than %d bytes", MaxScreenshotBytes)
	}
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return nil, invalid("screenshot is not valid base64")
	}
	if !bytes.HasPrefix(b, pngMagic) {
		return nil, invalid("screenshot is not a PNG image")
	}
	return b, nil
}
