package show

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/acentricai/projects/internal/link/show"
)

// Capture runs entirely on the Machine. The daemon supplies a different private
// directory to each supervised command, including when Core is disconnected.
func Capture(dir string, paths []string) error {
	if len(paths) == 0 {
		return errors.New("expected at least one image path")
	}
	if len(paths) > show.MaxImages {
		return errors.New("at most 16 images per command")
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || dir == "/" {
		return errors.New("run show inside a supervised command")
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return errors.New("command result directory is unavailable")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.New("cannot open command result directory")
	}
	defer root.Close()

	// Multiple show processes in one shell can publish concurrently. The
	// directory itself is the lock, so no bookkeeping files enter the result.
	lock, err := root.Open(".")
	if err != nil {
		return errors.New("cannot open command result directory")
	}
	defer lock.Close()
	if held, err := lock.Stat(); err != nil || !os.SameFile(held, info) {
		return errors.New("command result directory changed")
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return errors.New("cannot lock command result directory")
	}
	var used show.Budget
	next, err := nextBatch(root, &used)
	if err != nil {
		return err
	}
	tmp := ".show-tmp-" + rand.Text()
	if err := root.Mkdir(tmp, 0700); err != nil {
		return errors.New("cannot prepare image result")
	}
	defer root.RemoveAll(tmp)
	for i, path := range paths {
		im, err := source(path, &used)
		if err != nil {
			return fmt.Errorf("%q: %w", path, err)
		}
		name := filepath.Join(tmp, im.Name(i+1))
		if err := root.WriteFile(name, im.Data, 0600); err != nil {
			return errors.New("cannot write image result")
		}
	}
	// Publish one whole call or none of it. Interrupted staging directories
	// are invisible to Core and expire with the command.
	if err := root.Rename(tmp, next); err != nil {
		return errors.New("cannot publish image result")
	}
	return nil
}

func nextBatch(root *os.Root, used *show.Budget) (string, error) {
	for n := 1; n <= show.MaxImages; n++ {
		name := show.BatchName(n)
		info, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			return name, nil
		}
		if err != nil || !info.IsDir() {
			return "", errors.New("invalid image result directory")
		}
		files, err := fs.ReadDir(root.FS(), name)
		if err != nil || len(files) == 0 {
			return "", errors.New("invalid image result directory")
		}
		for _, entry := range files {
			stat, err := entry.Info()
			if err != nil || !stat.Mode().IsRegular() || !show.ValidName(entry.Name()) {
				return "", errors.New("invalid existing image result")
			}
			if err := used.Add(stat.Size()); err != nil {
				return "", err
			}
		}
	}
	return "", errors.New("at most 16 images per command")
}

func source(path string, used *show.Budget) (show.Image, error) {
	// A FIFO without a writer must fail immediately rather than hang Bash.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return show.Image{}, errors.New("cannot open image file")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return show.Image{}, errors.New("expected a regular file")
	}
	return used.Read(f, info.Size())
}
