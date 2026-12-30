// Package show defines the published image format shared by Host capture
// and Core collection. Both sides independently validate the complete batch.
package show

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"path"
	"regexp"
	"strings"

	_ "golang.org/x/image/webp"
)

const (
	// Match provider limits so a command result can be used
	// as one tool result. Validate again when collecting from a Machine.
	MaxImages = 16
	MaxBytes  = 5 << 20
	maxTotal  = 10 << 20
)

type Image struct {
	MIMEType string
	Data     []byte
}

// Fixed-width names preserve call order and argument order in the Host's
// path-sorted file list. User-supplied names never determine output paths.
var batchName = regexp.MustCompile(`^\.tools-show-[0-9]{2}$`)
var imageName = regexp.MustCompile(`^[0-9]{2}\.(png|jpeg|webp)$`)

func BatchName(n int) string       { return fmt.Sprintf(".tools-show-%02d", n) }
func (im Image) Name(n int) string { return fmt.Sprintf("%02d.%s", n, im.Extension()) }
func (im Image) Extension() string { return strings.TrimPrefix(im.MIMEType, "image/") }
func ValidName(name string) bool   { return imageName.MatchString(name) }

// Marked ignores interrupted staging and unrelated files.
// This only recognizes a name, not whether the path is safe to open.
func Marked(file string) bool {
	return batchName.MatchString(path.Base(path.Dir(file))) && ValidName(path.Base(file))
}

// A Budget accounts for the complete result, including earlier batches.
// The zero value starts an empty result.
type Budget struct{ count, total int }

func (b *Budget) Add(size int64) error {
	switch {
	case size <= 0:
		return errors.New("empty image")
	case size > MaxBytes:
		return errors.New("image exceeds 5 MiB")
	case b.count >= MaxImages:
		return errors.New("at most 16 images per command")
	case b.total+int(size) > maxTotal:
		return errors.New("images exceed 10 MiB per command")
	}
	b.count++
	b.total += int(size)
	return nil
}

// Read charges this image against the budget, then fully decodes it.
func (b *Budget) Read(r io.Reader, size int64) (Image, error) {
	if err := b.Add(size); err != nil {
		return Image{}, err
	}
	data, err := io.ReadAll(io.LimitReader(r, size+1))
	if err != nil || int64(len(data)) != size {
		return Image{}, errors.New("could not read the complete image")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || (format != "png" && format != "jpeg" && format != "webp") {
		return Image{}, errors.New("expected a valid PNG, JPEG or WebP image")
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > 8000 || cfg.Height > 8000 || cfg.Width*cfg.Height > 16_000_000 {
		return Image{}, fmt.Errorf("unsupported dimensions %dx%d (maximum 8000 per side and 16 megapixels)", cfg.Width, cfg.Height)
	}
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return Image{}, errors.New("damaged or incomplete image")
	}
	return Image{MIMEType: "image/" + format, Data: data}, nil
}
