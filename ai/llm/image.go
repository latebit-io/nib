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
	// Data is the file's bytes, not encoded. They are shared, not copied,
	// by every message and snapshot that holds the image: not changed once given.
	Data []byte
}

// imageTokens is what one image is counted as in an estimate. Providers
// charge by its size in pixels, which is not known here: this is near
// the most a large one costs.
const imageTokens = 1500

// toolImagesNote is the text of the message that carries tool results'
// images where the provider takes none in a result: which call each came
// from, in order. from holds a call ID for each image.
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

// dataURL is the image as a data: URL, the form OpenAI's APIs take. Built
// in one buffer: an image can be megabytes, and it is sent at every request.
func (i Image) dataURL() string {
	var b strings.Builder
	b.Grow(len("data:;base64,") + len(i.MediaType) + base64.StdEncoding.EncodedLen(len(i.Data)))
	b.WriteString("data:" + i.MediaType + ";base64,")
	enc := base64.NewEncoder(base64.StdEncoding, &b)
	_, _ = enc.Write(i.Data) // a strings.Builder does not fail
	_ = enc.Close()          // likewise
	return b.String()
}

// contentParts lays out a message's text and images as the parts of one
// message, text first. Beside images an empty text is left out: providers
// refuse an empty text part.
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

// hoistToolImages moves the images of tool results into a user message
// after each run of them, for a provider whose tool results are text
// only. Messages without such images are returned as they are.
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
