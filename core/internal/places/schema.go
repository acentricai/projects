package places

import (
	"embed"

	"github.com/acentricai/projects/core/internal/store"
)

//go:embed schema
var files embed.FS
var Schema = store.Schema{Module: "places", Files: files}
