package commands

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/acentricai/projects/internal/link"
)

// collect is the Core side of show. Read only published images in the
// completed Host command's own listing, before calling ForgetCommand.
// Other command artifacts, including unmarked images, stay on the Machine.
func collect(ctx context.Context, machine link.Files, cmd link.Command) ([]Image, error) {
	if cmd.Result == nil || !cmd.State.Done() {
		return nil, errors.New("image collection requires a finished command")
	}
	var result []Image
	var used budget
	var lastBatch string
	for _, file := range cmd.Result.Files {
		dir := path.Dir(file.Path)
		if !marked(file.Path) {
			continue
		}
		// The embedded Host keeps files/ alongside the command's log.
		if !path.IsAbs(cmd.LogPath) || path.Clean(file.Path) != file.Path ||
			path.Dir(dir) != path.Join(path.Dir(cmd.LogPath), "files") {
			return nil, errors.New("image outside command result directory")
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// A directory or a file can have been replaced since the Host
		// took its snapshot. Stat describes symlinks without following them.
		if lastBatch == "" {
			if err := checkDir(ctx, machine, path.Dir(dir)); err != nil {
				return nil, err
			}
		}
		if dir != lastBatch {
			if err := checkDir(ctx, machine, dir); err != nil {
				return nil, err
			}
			lastBatch = dir
		}
		im, err := readResult(ctx, machine, file, &used)
		if err != nil {
			return nil, fmt.Errorf("show image %d: %w", len(result)+1, err)
		}
		result = append(result, im)
	}
	return result, nil
}

func checkDir(ctx context.Context, machine link.Files, dir string) error {
	info, err := machine.Stat(ctx, dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("image result directory changed")
	}
	return nil
}

func readResult(ctx context.Context, machine link.Files, file link.CommandFile, used *budget) (Image, error) {
	info, err := machine.Stat(ctx, file.Path)
	if err != nil {
		return Image{}, err
	}
	if !info.Mode.IsRegular() || info.Size != file.Size {
		return Image{}, errors.New("image result changed")
	}
	f, err := machine.OpenFile(ctx, file.Path, 0)
	if err != nil {
		return Image{}, err
	}
	defer f.Close()
	im, err := readImage(f, file.Size, used)
	if err != nil {
		return Image{}, err
	}
	if path.Ext(file.Path) != "."+strings.TrimPrefix(im.MIMEType, "image/") {
		return Image{}, errors.New("image content does not match result type")
	}
	return im, nil
}

func marked(file string) bool {
	return batchName.MatchString(path.Base(path.Dir(file))) && imageName.MatchString(path.Base(file))
}
