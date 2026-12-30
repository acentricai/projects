package team

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"errors"
	"image/png"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

type Avatar struct {
	Gradient int
	Version  string
	PNG      []byte
}

// NewAvatar runs before the write transaction. Bound the allocation before
// decoding, then keep only the pixels. A new picture gets a fresh address.
func NewAvatar(gradient *int, data []byte) (Avatar, error) {
	invalid := problem.Invalid.Errorf("choose a gradient from 0 to 5 or a 256×256 PNG up to 320 KiB")
	if gradient != nil && *gradient >= 0 && *gradient <= 5 && data == nil {
		return Avatar{Gradient: *gradient}, nil
	}
	if gradient != nil || len(data) == 0 || len(data) > 320<<10 {
		return Avatar{}, invalid
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width != 256 || cfg.Height != 256 {
		return Avatar{}, invalid
	}
	img, err := png.Decode(bytes.NewReader(data))
	if err != nil {
		return Avatar{}, invalid
	}
	var clean bytes.Buffer
	if err := png.Encode(&clean, img); err != nil {
		return Avatar{}, err
	}
	return Avatar{Version: rand.Text(), PNG: clean.Bytes()}, nil
}

func ProjectPicture(tx *store.Tx, p id.Project, version string) (data []byte, err error) {
	err = tx.QueryRow(`SELECT picture FROM projects WHERE id=? AND avatar=? AND picture IS NOT NULL`, p, version).Scan(&data)
	if errors.Is(err, sql.ErrNoRows) {
		err = problem.NotFound.Errorf("no such picture")
	}
	return data, err
}
