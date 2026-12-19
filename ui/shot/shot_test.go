package shot

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func encode(t *testing.T, img image.Image) string {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes())
}

func solid(w, h int, c color.NRGBA) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = c.R, c.G, c.B, c.A
	}
	return img
}

func TestIsBlank(t *testing.T) {
	paper := color.NRGBA{0xfa, 0xf7, 0xf0, 0xff}
	drawn := solid(64, 48, paper)
	drawn.SetNRGBA(63, 47, color.NRGBA{0x20, 0x20, 0x20, 0xff}) // one dark pixel, last in scan order

	cases := []struct {
		name string
		img  image.Image
		want bool
	}{
		{"transparent", image.NewNRGBA(image.Rect(0, 0, 64, 48)), true},
		{"all black", solid(64, 48, color.NRGBA{0, 0, 0, 0xff}), true},
		{"one flat colour", solid(64, 48, paper), true},
		{"empty", image.NewNRGBA(image.Rect(0, 0, 0, 0)), true},
		{"has content", drawn, false},
	}
	for _, c := range cases {
		if got := IsBlank(c.img); got != c.want {
			t.Errorf("%s: IsBlank = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestCheckDataURL(t *testing.T) {
	paper := color.NRGBA{0xfa, 0xf7, 0xf0, 0xff}
	drawn := solid(32, 32, paper)
	drawn.SetNRGBA(5, 5, color.NRGBA{1, 2, 3, 0xff})

	if err := CheckDataURL(encode(t, drawn)); err != nil {
		t.Fatalf("drawn image rejected: %v", err)
	}
	if err := CheckDataURL(encode(t, solid(32, 32, paper))); err == nil {
		t.Fatal("blank image accepted")
	}
	for _, bad := range []string{"", "data:,", "data:image/png;base64,@@@", "data:image/png;base64,AAAA"} {
		if err := CheckDataURL(bad); err == nil {
			t.Errorf("CheckDataURL(%q) accepted", bad)
		}
	}
}
