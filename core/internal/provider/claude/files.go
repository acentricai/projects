package claude

import (
	"embed"
	"io/fs"
)

// Version is the Claude Agent SDK release that this package works with.
const Version = sdkVersion

//go:embed host.mjs models.mjs package.json package-lock.json
var files embed.FS

// Files holds what SDKDir needs apart from node_modules, whose contents
// package-lock.json lists. With it an application can install them itself.
func Files() fs.FS { return files }
