package picture

import (
	"bytes"
	"errors"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"

	"github.com/latebit-io/nib/ai/llm"
)

// encode returns a w×h image in the given format.
func encode(t *testing.T, format string, w, h int) []byte {
	t.Helper()
	pic := image.NewGray(image.Rect(0, 0, w, h))
	var b bytes.Buffer
	var err error
	switch format {
	case "png":
		err = png.Encode(&b, pic)
	case "jpeg":
		err = jpeg.Encode(&b, pic, nil)
	case "gif":
		err = gif.Encode(&b, pic, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestNew: the type is read from the bytes, whatever the image was
// labelled; text, a cut header, an image too large or too wide are not
// passed on.
func TestNew(t *testing.T) {
	for _, format := range []string{"png", "jpeg", "gif"} {
		if img, err := New(encode(t, format, 2, 2)); err != nil || img.MediaType != "image/"+format {
			t.Errorf("New(%s) = %q, %v", format, img.MediaType, err)
		}
	}
	// A one-pixel lossless WebP, and the header of one with no picture.
	webp := []byte("RIFF\x1a\x00\x00\x00WEBPVP8L\x0d\x00\x00\x00\x2f\x00\x00\x00\x10\x07\x10\x11\x11\x88\x88\xfe\x07\x00")
	if img, err := New(webp); err != nil || img.MediaType != "image/webp" {
		t.Errorf("New(webp) = %q, %v", img.MediaType, err)
	}
	if _, err := New([]byte("RIFF\x00\x00\x00\x00WEBP")); !errors.Is(err, ErrNotImage) {
		t.Errorf("a WebP header alone = %v; want ErrNotImage", err)
	}
	for name, data := range map[string]string{"text": "hello", "cut png": "\x89PNG\r\n\x1a\n", "bmp": "BM\x00\x00"} {
		if _, err := New([]byte(data)); !errors.Is(err, ErrNotImage) {
			t.Errorf("New(%s) = %v; want ErrNotImage", name, err)
		}
	}
	for name, data := range map[string][]byte{
		"empty":     nil,
		"too large": []byte(strings.Repeat("x", MaxBytes+1)),
		"too wide":  encode(t, "png", MaxSide+1, 1),
	} {
		if _, err := New(data); err == nil || errors.Is(err, ErrNotImage) {
			t.Errorf("New(%s) = %v; want its own reason", name, err)
		}
	}
}

// TestFits: a message takes a bounded number and size of images.
func TestFits(t *testing.T) {
	one := llm.Image{Data: make([]byte, MaxBytes)}
	if err := Fits([]llm.Image{one, one}); err != nil {
		t.Errorf("two images: %v", err)
	}
	if err := Fits(make([]llm.Image, MaxCount+1)); err == nil {
		t.Error("too many images fit")
	}
	if err := Fits([]llm.Image{one, one, one, one, one, one}); err == nil {
		t.Error("too many bytes fit")
	}
}
