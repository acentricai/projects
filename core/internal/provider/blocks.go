package provider

import (
	"strings"
	"unicode/utf8"
)

// InputBlock is one text item followed by its own inline images.
type InputBlock struct {
	Text   string
	Images []Image `json:",omitempty"`
}

// InputLayout preserves block boundaries in a single native turn. The event
// log still uses readable text (two newlines between items) and one ordered
// image digest. Receipts store only sizes, never prompts or image data.
type InputLayout []InputSpan
type InputSpan struct {
	TextBytes  int
	ImageCount int
}

// PackInput constructs the Input (or SteerRequest.Text), Images and Layout
// fields for one submission. A single block uses the original wire format.
func PackInput(blocks []InputBlock) (string, []Image, InputLayout) {
	var text strings.Builder
	var images []Image
	var layout InputLayout
	for i, b := range blocks {
		if i > 0 {
			text.WriteString("\n\n")
		}
		text.WriteString(b.Text)
		images = append(images, b.Images...)
		if len(blocks) > 1 {
			layout = append(layout, InputSpan{len(b.Text), len(b.Images)})
		}
	}
	return text.String(), images, layout
}

// Split checks byte and image boundaries without parsing message contents.
func (l InputLayout) Split(text string, images []Image) ([]InputBlock, error) {
	if len(l) == 0 {
		return []InputBlock{{text, images}}, nil
	}
	if len(l) < 2 {
		return nil, ErrInvalidRequest
	}
	blocks := make([]InputBlock, 0, len(l))
	for i, s := range l {
		if i > 0 {
			var ok bool
			text, ok = strings.CutPrefix(text, "\n\n")
			if !ok {
				return nil, ErrInvalidRequest
			}
		}
		if s.TextBytes <= 0 || s.TextBytes > len(text) || s.ImageCount < 0 || s.ImageCount > len(images) {
			return nil, ErrInvalidRequest
		}
		body := text[:s.TextBytes]
		if !utf8.ValidString(body) || strings.TrimSpace(body) == "" {
			return nil, ErrInvalidRequest
		}
		blocks = append(blocks, InputBlock{body, images[:s.ImageCount:s.ImageCount]})
		text, images = text[s.TextBytes:], images[s.ImageCount:]
	}
	if len(text) != 0 || len(images) != 0 {
		return nil, ErrInvalidRequest
	}
	return blocks, nil
}
