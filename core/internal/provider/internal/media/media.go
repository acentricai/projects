// Package media validates inline attachments before a native turn is armed.
package media

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"strings"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/provider"
	"golang.org/x/image/webp"
)

// Bound encoded transport size and decoded memory, including compressed
// images with unusually large dimensions. Providers may impose tighter limits.
const (
	MaxImages = 16
	MaxBytes  = 5 << 20
	MaxTotal  = 10 << 20
)

// ValidateInput classifies only the content submitted by a caller. The
// same image checks on a tool result must not reject the user's message.
func ValidateInput(text string, images []provider.Image, layout provider.InputLayout) error {
	if strings.TrimSpace(text) == "" || !utf8.ValidString(text) {
		return fmt.Errorf("%w: expected nonblank UTF-8", provider.ErrInvalidInput)
	}
	if _, err := layout.Split(text, images); err != nil {
		return fmt.Errorf("%w: inconsistent block layout", provider.ErrInvalidInput)
	}
	if err := Validate(images); err != nil {
		return fmt.Errorf("%w: %w", provider.ErrInvalidInput, err)
	}
	return nil
}

func Validate(images []provider.Image) error {
	if len(images) > MaxImages {
		return fmt.Errorf("%w: at most %d images per message", provider.ErrInvalidRequest, MaxImages)
	}
	total := 0
	for i, im := range images {
		if len(im.Data) == 0 || len(im.Data) > MaxBytes || len(im.Data) > MaxTotal-total {
			return fmt.Errorf("%w: image %d is empty or exceeds attachment size limits", provider.ErrInvalidRequest, i)
		}
		total += len(im.Data)
		var config func(io.Reader) (image.Config, error)
		var decode func(io.Reader) (image.Image, error)
		switch im.MIMEType {
		case "image/png":
			config, decode = png.DecodeConfig, png.Decode
		case "image/jpeg":
			config, decode = jpeg.DecodeConfig, jpeg.Decode
		case "image/webp":
			config, decode = webp.DecodeConfig, webp.Decode
		default:
			return fmt.Errorf("%w: image %d must be PNG, JPEG or WebP", provider.ErrInvalidRequest, i)
		}
		c, err := config(bytes.NewReader(im.Data))
		if err != nil || c.Width <= 0 || c.Height <= 0 || c.Width > 8000 || c.Height > 8000 || c.Width*c.Height > 16_000_000 {
			return fmt.Errorf("%w: image %d has an invalid header or unsupported dimensions", provider.ErrInvalidRequest, i)
		}
		if _, err = decode(bytes.NewReader(im.Data)); err != nil {
			return fmt.Errorf("%w: invalid image %d", provider.ErrInvalidRequest, i)
		}
	}
	return nil
}

func Clone(images []provider.Image) []provider.Image {
	if len(images) == 0 {
		return nil
	}
	out := make([]provider.Image, len(images))
	for i, im := range images {
		out[i] = provider.Image{MIMEType: im.MIMEType, Data: bytes.Clone(im.Data)}
	}
	return out
}
