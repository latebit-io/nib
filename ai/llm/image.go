package llm

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
)

// Image is a picture for the model to look at.
type Image struct {
	// MediaType is its type, such as "image/png".
	MediaType string
	// Data is the file's bytes, not encoded.
	Data []byte
}

// imageTokens is one image's count in an estimate.
const imageTokens = 1500

// toolImagesNote names the call each tool-result image came from.
func toolImagesNote(from []string) string {
	var parts []string
	for i := 0; i < len(from); {
		n := 1
		for i+n < len(from) && from[i+n] == from[i] {
			n++
		}
		parts = append(parts, fmt.Sprintf("%d from call %s", n, from[i]))
		i += n
	}
	return "The images the tool calls above returned, in order: " + strings.Join(parts, ", ") + "."
}

// dataURL is the image as a data: URL.
func (i Image) dataURL() string {
	var b strings.Builder
	b.Grow(len("data:;base64,") + len(i.MediaType) + base64.StdEncoding.EncodedLen(len(i.Data)))
	b.WriteString("data:" + i.MediaType + ";base64,")
	enc := base64.NewEncoder(base64.StdEncoding, &b)
	_, _ = enc.Write(i.Data) // write result dropped
	_ = enc.Close()          // close error dropped
	return b.String()
}

// contentParts lays out text, then images, as message parts.
func contentParts[P any](text string, images []Image, textPart func(string) P, imagePart func(Image) P) []P {
	parts := make([]P, 0, len(images)+1)
	if text != "" || len(images) == 0 {
		parts = append(parts, textPart(text))
	}
	for _, img := range images {
		parts = append(parts, imagePart(img))
	}
	return parts
}

// hasImages reports whether any message carries one.
func hasImages(messages []Message) bool {
	return slices.ContainsFunc(messages, func(m Message) bool { return len(m.Images) > 0 })
}

// hoistToolImages moves tool-result images into a following user message.
func hoistToolImages(messages []Message) []Message {
	if !slices.ContainsFunc(messages, func(m Message) bool { return m.Role == "tool" && len(m.Images) > 0 }) {
		return messages
	}
	out := make([]Message, 0, len(messages)+1)
	var held []Image
	var from []string
	flush := func() {
		if len(held) > 0 {
			out = append(out, Message{Role: "user", Content: toolImagesNote(from), Images: held})
			held, from = nil, nil
		}
	}
	for _, m := range messages {
		if m.Role != "tool" {
			flush()
			out = append(out, m)
			continue
		}
		held = append(held, m.Images...)
		for range m.Images {
			from = append(from, m.ToolCallID)
		}
		m.Images = nil
		out = append(out, m)
	}
	flush()
	return out
}
