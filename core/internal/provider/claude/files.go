package claude

import (
	"embed"
	"io/fs"
)

//go:embed host.mjs models.mjs package.json package-lock.json
var files embed.FS

// Files holds what SDKDir needs apart from node_modules, whose contents
// package-lock.json lists. With it an application can install them itself.
func Files() fs.FS { return files }
