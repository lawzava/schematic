package egress

import (
	"strings"
	"testing"
)

// A non-file multipart part with its own content type (nested multipart,
// JSON, anything but plain text) cannot be redacted reliably, so the whole
// body is not stored.
func TestNestedMultipartIsNotStored(t *testing.T) {
	pw := "hunter" + "2"
	body := "--outer\r\n" +
		"Content-Disposition: form-data; name=\"group\"\r\n" +
		"Content-Type: multipart/form-data; boundary=inner\r\n\r\n" +
		"--inner\r\nContent-Disposition: form-data; name=\"password\"\r\n\r\n" + pw + "\r\n--inner--\r\n" +
		"\r\n--outer--\r\n"
	text, _, stored := recordBody("multipart/form-data; boundary=outer", []byte(body), 1<<16)
	if stored || strings.Contains(text, pw) {
		t.Fatalf("nested multipart stored=%v text=%q", stored, text)
	}
}

// A form body Go's parser rejects is not stored: a semicolon hides the
// second pair from the name check.
func TestMalformedFormIsNotStored(t *testing.T) {
	pw := "hunter" + "2"
	text, _, stored := recordBody("application/x-www-form-urlencoded", []byte("user=ann;password="+pw), 1<<16)
	if stored || strings.Contains(text, pw) {
		t.Fatalf("malformed form stored=%v text=%q", stored, text)
	}
	text, _, stored = recordBody("application/x-www-form-urlencoded", []byte("user=ann&password="+pw), 1<<16)
	if !stored || strings.Contains(text, pw) || !strings.Contains(text, "user=ann") {
		t.Fatalf("valid form stored=%v text=%q", stored, text)
	}
}
