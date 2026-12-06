// Package picture decides which images go to a model.
package picture

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif" // registered for image.DecodeConfig
	_ "image/jpeg"
	_ "image/png"
	"slices"

	_ "golang.org/x/image/webp" // likewise

	"github.com/latebit-io/nib/ai/llm"
)

const (
	// MaxBytes is the largest image passed on, in bytes.
	MaxBytes = 5_000_000 * 3 / 4
	// MaxSide caps an image's longer side, in pixels.
	MaxSide = 8000
	// MaxCount caps images per message or tool result.
	MaxCount = 20
	// MaxTotalBytes bounds one message's images together.
	MaxTotalBytes = 20 << 20
)

// ErrNotImage reports data that is not a supported image.
var ErrNotImage = errors.New("not a PNG, JPEG, GIF or WebP image")

// types are the image types every provider takes.
var types = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// Allowed reports whether a model takes images of mediaType.
func Allowed(mediaType string) bool { return slices.Contains(types, mediaType) }

// New wraps data as an image typed by its bytes.
func New(data []byte) (llm.Image, error) {
	switch {
	case len(data) == 0:
		return llm.Image{}, errors.New("the image is empty")
	case len(data) > MaxBytes:
		return llm.Image{}, fmt.Errorf("the image is %d bytes, over the %d a model takes", len(data), MaxBytes)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || !Allowed("image/"+format) {
		return llm.Image{}, ErrNotImage
	}
	if side := max(cfg.Width, cfg.Height); side > MaxSide {
		return llm.Image{}, fmt.Errorf("the image is %d pixels on its longer side, over the %d a model takes", side, MaxSide)
	}
	return llm.Image{MediaType: "image/" + format, Data: data}, nil
}

// Fits returns why images exceed one message, or nil.
func Fits(images []llm.Image) error {
	total := 0
	for _, img := range images {
		total += len(img.Data)
	}
	switch {
	case len(images) > MaxCount:
		return fmt.Errorf("%d images; a message takes at most %d", len(images), MaxCount)
	case total > MaxTotalBytes:
		return fmt.Errorf("the images are %d bytes together; a message takes at most %d", total, MaxTotalBytes)
	}
	return nil
}
