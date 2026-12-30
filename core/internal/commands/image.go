package commands

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"regexp"

	_ "golang.org/x/image/webp"
)

const (
	// Match provider limits so a command result can be used
	// as one tool result. Validate again when collecting from a Machine.
	maxImages = 16
	maxBytes  = 5 << 20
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

type budget struct{ count, total int }

func (b *budget) add(size int64) error {
	switch {
	case size <= 0:
		return errors.New("empty image")
	case size > maxBytes:
		return errors.New("image exceeds 5 MiB")
	case b.count >= maxImages:
		return errors.New("at most 16 images per command")
	case b.total+int(size) > maxTotal:
		return errors.New("images exceed 10 MiB per command")
	}
	b.count++
	b.total += int(size)
	return nil
}

func readImage(r io.Reader, size int64, b *budget) (Image, error) {
	if err := b.add(size); err != nil {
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
