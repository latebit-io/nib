package mcp

import (
	"fmt"
	"strings"

	"github.com/latebit-io/nib/ai/llm"
	"github.com/latebit-io/nib/kit/internal/picture"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// renderResult turns a tool result's blocks into text and the images a
// model can be shown. An image that cannot be shown stays a note.
func renderResult(blocks []sdk.Content) (string, []llm.Image) {
	var images []llm.Image
	parts := make([]string, 0, len(blocks))
	for _, block := range blocks {
		if b, ok := block.(*sdk.ImageContent); ok {
			img, err := picture.New(b.Data)
			if err == nil {
				err = picture.Fits(append(images[:len(images):len(images)], img))
			}
			if err != nil {
				// Said to the model: it knows a picture is missing, and why.
				parts = append(parts, fmt.Sprintf("[image, %s, %d bytes, not shown: %v]", b.MIMEType, len(b.Data), err))
				continue
			}
			images = append(images, img)
			parts = append(parts, fmt.Sprintf("[image %d, %s, %d bytes]", len(images), img.MediaType, len(img.Data)))
			continue
		}
		if text := renderBlock(block); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n"), images
}

// renderBlock renders one content block.
func renderBlock(block sdk.Content) string {
	switch b := block.(type) {
	case *sdk.TextContent:
		return b.Text
	case *sdk.ImageContent:
		return fmt.Sprintf("[image, %s, %d bytes, not shown]", b.MIMEType, len(b.Data))
	case *sdk.AudioContent:
		return fmt.Sprintf("[audio, %s, %d bytes, not shown]", b.MIMEType, len(b.Data))
	case *sdk.ResourceLink:
		return fmt.Sprintf("[resource %s: %s]", b.Name, b.URI)
	case *sdk.EmbeddedResource:
		if b.Resource == nil {
			return ""
		}
		return renderResource(b.Resource)
	}
	return ""
}

// renderResource renders a resource's contents: its text, or a line
// naming binary data.
func renderResource(r *sdk.ResourceContents) string {
	if r.Text != "" || len(r.Blob) == 0 {
		return r.Text
	}
	return fmt.Sprintf("[binary resource %s, %s, %d bytes, not shown]", r.URI, r.MIMEType, len(r.Blob))
}
