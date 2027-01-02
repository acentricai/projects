package claude

import (
	"crypto/sha256"
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

//go:embed host.mjs models.mjs package.json package-lock.json
var files embed.FS

// Files holds what SDKDir needs apart from node_modules, whose contents
// package-lock.json lists. With it an application can install them itself.
func Files() fs.FS { return files }

// SDKDir gives our scripts a private view of this version's node_modules.
// A bridge update must not change the cached SDK or a previous release.
func SDKDir(sdk string) (string, error) {
	h := sha256.New()
	for _, name := range []string{"host.mjs", "models.mjs"} {
		data, err := files.ReadFile(name)
		if err != nil {
			return "", err
		}
		h.Write(data)
	}
	dir := sdk + fmt.Sprintf(".bridge-%x", h.Sum(nil))
	if info, err := os.Stat(dir); err == nil && info.IsDir() {
		return dir, nil
	}
	root := filepath.Dir(sdk)
	if err := os.MkdirAll(root, 0700); err != nil {
		return "", err
	}
	temp, err := os.MkdirTemp(root, ".bridge-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(temp)
	if err = os.CopyFS(temp, files); err != nil {
		return "", err
	}
	if err = os.Symlink(filepath.Join(sdk, "node_modules"), filepath.Join(temp, "node_modules")); err != nil {
		return "", err
	}
	return dir, os.Rename(temp, dir)
}
