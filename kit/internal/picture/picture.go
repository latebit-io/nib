// Package picture decides which images nib passes to a model: the types,
// sizes and dimensions every provider nib speaks to takes.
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

	"github.com/latebit-io/nib/ai/llm"
)

const (
	// MaxBytes is the largest image passed on: Anthropic refuses one whose
	// base64 is over 5 MB, and base64 is four bytes for three.
	MaxBytes = 5_000_000 * 3 / 4
	// MaxSide is the most pixels an image may have on its longer side.
	MaxSide = 8000
	// MaxCount is how many images one message or tool result may carry.
	MaxCount = 20
	// MaxTotalBytes bounds the images of one message together, below the
	// size of a whole request the providers take.
	MaxTotalBytes = 20 << 20
)

// ErrNotImage is data that is not an image of a type a model takes.
var ErrNotImage = errors.New("not a PNG, JPEG, GIF or WebP image")

// types are the image types every provider nib speaks to takes.
var types = []string{"image/png", "image/jpeg", "image/gif", "image/webp"}

// Allowed reports whether a model takes images of mediaType.
func Allowed(mediaType string) bool { return slices.Contains(types, mediaType) }

// New returns data as an image a model can be shown, or why it cannot.
// Its type is read from its bytes: a label given with it may be wrong,
// and a provider refuses an image whose type does not match.
func New(data []byte) (llm.Image, error) {
	switch {
	case len(data) == 0:
		return llm.Image{}, errors.New("the image is empty")
	case len(data) > MaxBytes:
		return llm.Image{}, fmt.Errorf("the image is %d bytes, over the %d a model takes", len(data), MaxBytes)
	}
	// The standard library has no WebP decoder: its header is checked here.
	if len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP")) {
		return llm.Image{MediaType: "image/webp", Data: data}, nil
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

// Fits reports why images cannot go together in one message, or nil.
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
