// Package shot checks canvas screenshots before they are sent. A WebGL canvas
// can give back a blank image when it is read at the wrong moment, and a
// blank screenshot is worse than none.
package shot

import (
	"bytes"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
)

// IsBlank reports whether img carries no picture: it is empty, fully
// transparent, or a single flat colour.
func IsBlank(img image.Image) bool {
	b := img.Bounds()
	if b.Empty() {
		return true
	}
	switch m := img.(type) {
	case *image.NRGBA:
		return blankPix(m.Pix, m.Stride, b.Dx())
	case *image.RGBA:
		return blankPix(m.Pix, m.Stride, b.Dx())
	}
	first := color.NRGBAModel.Convert(img.At(b.Min.X, b.Min.Y)).(color.NRGBA)
	if first.A == 0 {
		// Transparent pixels may differ in RGB but all look the same.
		for y := b.Min.Y; y < b.Max.Y; y++ {
			for x := b.Min.X; x < b.Max.X; x++ {
				if _, _, _, a := img.At(x, y).RGBA(); a != 0 {
					return false
				}
			}
		}
		return true
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			if color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA) != first {
				return false
			}
		}
	}
	return true
}

// blankPix is the fast path for 8-bit RGBA-like buffers. All fully
// transparent pixels count as equal.
func blankPix(pix []byte, stride, width int) bool {
	norm := func(p []byte) [4]byte {
		if p[3] == 0 {
			return [4]byte{}
		}
		return [4]byte{p[0], p[1], p[2], p[3]}
	}
	first := norm(pix[0:4])
	for off := 0; off < len(pix); off += stride {
		row := pix[off : off+width*4]
		for x := 0; x < len(row); x += 4 {
			if norm(row[x:x+4]) != first {
				return false
			}
		}
	}
	return true
}

// CheckDataURL decodes a PNG data URL and returns an error unless it holds a
// real picture.
func CheckDataURL(dataURL string) error {
	enc, ok := strings.CutPrefix(dataURL, "data:image/png;base64,")
	if !ok {
		return errors.New("not a PNG data URL")
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return err
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return err
	}
	if IsBlank(img) {
		return errors.New("screenshot is blank")
	}
	return nil
}
