package feedback

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// tinyPNG is a valid 1x1 PNG.
var tinyPNG = []byte{
	0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a,
	0, 0, 0, 0x0d, 'I', 'H', 'D', 'R', 0, 0, 0, 1, 0, 0, 0, 1, 8, 6, 0, 0, 0, 0x1f, 0x15, 0xc4, 0x89,
	0, 0, 0, 0x0d, 'I', 'D', 'A', 'T', 0x78, 0x9c, 0x63, 0xf8, 0xcf, 0xc0, 0xf0, 0x1f, 0, 0x05, 0, 0x01, 0xff, 0x89, 0x99, 0x3d, 0x1d,
	0, 0, 0, 0, 'I', 'E', 'N', 'D', 0xae, 0x42, 0x60, 0x82,
}

func dataURL(b []byte) string {
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(b)
}

func validSubmission() Submission {
	return Submission{
		Note: "the arrow is wobbly",
		Device: Device{
			UserAgent:      "test-agent",
			Viewport:       Viewport{W: 390, H: 844},
			DPR:            3,
			MaxTouchPoints: 5,
			PointerTypes:   []string{"touch"},
		},
	}
}

func TestSubmissionValidate(t *testing.T) {
	long := strings.Repeat("x", MaxNoteBytes+1)
	cases := []struct {
		name   string
		mutate func(*Submission)
		ok     bool
	}{
		{"minimal", func(*Submission) {}, true},
		{"with png", func(s *Submission) { s.Screenshot = dataURL(tinyPNG) }, true},
		{"with state", func(s *Submission) { s.State = json.RawMessage(`{"camera":{"zoom":1}}`) }, true},
		{"screenshot unavailable flag", func(s *Submission) { s.ScreenshotUnavailable = true }, true},
		{"empty note", func(s *Submission) { s.Note = "  \n" }, false},
		{"note too long", func(s *Submission) { s.Note = long }, false},
		{"screenshot wrong prefix", func(s *Submission) { s.Screenshot = "http://example.com/x.png" }, false},
		{"screenshot not base64", func(s *Submission) { s.Screenshot = "data:image/png;base64,!!!" }, false},
		{"screenshot not a png", func(s *Submission) { s.Screenshot = dataURL([]byte("GIF89a....")) }, false},
		{"state not json", func(s *Submission) { s.State = json.RawMessage(`{nope`) }, false},
		{"negative viewport", func(s *Submission) { s.Device.Viewport.W = -1 }, false},
		{"absurd dpr", func(s *Submission) { s.Device.DPR = 1000 }, false},
		{"too many pointer types", func(s *Submission) { s.Device.PointerTypes = make([]string, 20) }, false},
		{"user agent too long", func(s *Submission) { s.Device.UserAgent = strings.Repeat("a", 5000) }, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := validSubmission()
			c.mutate(&s)
			err := s.Validate()
			if c.ok && err != nil {
				t.Fatalf("want valid, got %v", err)
			}
			if !c.ok {
				if err == nil {
					t.Fatal("want error, got nil")
				}
				if !errors.Is(err, ErrInvalid) {
					t.Fatalf("error %v does not wrap ErrInvalid", err)
				}
			}
		})
	}
}

func TestStateDepthLimit(t *testing.T) {
	s := validSubmission()
	s.State = nested(MaxStateDepth)
	if err := s.Validate(); err != nil {
		t.Fatalf("depth %d rejected: %v", MaxStateDepth, err)
	}
	s.State = nested(MaxStateDepth + 1)
	if err := s.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("depth %d: err = %v, want ErrInvalid", MaxStateDepth+1, err)
	}
	// Brackets inside strings do not count.
	s.State = json.RawMessage(`{"a":"` + strings.Repeat("[", 500) + `"}`)
	if err := s.Validate(); err != nil {
		t.Fatalf("brackets in a string rejected: %v", err)
	}
}

func TestScreenshotPNG(t *testing.T) {
	s := validSubmission()
	if b, err := s.ScreenshotPNG(); err != nil || b != nil {
		t.Fatalf("no screenshot: got %v, %v", b, err)
	}
	s.Screenshot = dataURL(tinyPNG)
	b, err := s.ScreenshotPNG()
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != string(tinyPNG) {
		t.Fatal("decoded bytes differ")
	}
}
