package messages

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

// disk is a Machine whose home is a directory of the test.
type disk struct {
	*linktest.Machine
	root   string
	before func(op, path string) error // Runs before an operation and can refuse it.
}

func (o *office) disk(who team.Subject) *disk { return o.disks[id.Host(who.Agent)] }

func (o *office) Machine(h id.Host) (link.Machine, error) { return o.disks[h], nil }
func (o *office) Ready(h id.Host) (int64, bool)           { return 1, o.disks[h].Info().Online }

func (d *disk) at(op, path string) (string, error) {
	if d.before != nil {
		if err := d.before(op, path); err != nil {
			return "", err
		}
	}
	return d.path(path), nil
}

func (d *disk) path(path string) string {
	if rest, ok := strings.CutPrefix(path, "~"); ok {
		return d.root + rest
	}
	return path
}

func failure(err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return errors.Join(link.ErrNotFound, err)
	case errors.Is(err, fs.ErrExist):
		return errors.Join(link.ErrConflict, err)
	}
	return err
}

func describe(i fs.FileInfo) link.FileInfo {
	return link.FileInfo{Name: i.Name(), Size: i.Size(), Mode: i.Mode(), ModTime: i.ModTime()}
}

func (d *disk) OpenFile(_ context.Context, path string, _ int64) (io.ReadCloser, error) {
	p, err := d.at("open", path)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	return f, failure(err)
}

func (d *disk) WriteFile(_ context.Context, path string, src io.Reader, _ link.WriteOptions) (link.FileInfo, error) {
	p, err := d.at("write", path)
	if err != nil {
		return link.FileInfo{}, err
	}
	data, err := io.ReadAll(src)
	if err != nil {
		return link.FileInfo{}, err
	}
	return link.FileInfo{Size: int64(len(data))}, failure(os.WriteFile(p, data, 0600))
}

func (d *disk) Stat(_ context.Context, path string) (link.FileInfo, error) {
	p, err := d.at("stat", path)
	if err != nil {
		return link.FileInfo{}, err
	}
	i, err := os.Lstat(p)
	if err != nil {
		return link.FileInfo{}, failure(err)
	}
	return describe(i), nil
}

func (d *disk) ReadDir(_ context.Context, path string) (list []link.FileInfo, err error) {
	entries, err := os.ReadDir(d.path(path))
	for _, e := range entries {
		i, err := e.Info()
		if err != nil {
			return nil, err
		}
		list = append(list, describe(i))
	}
	return list, failure(err)
}

func (d *disk) Mkdir(_ context.Context, path string) error {
	p, err := d.at("mkdir", path)
	if err != nil {
		return err
	}
	return failure(os.Mkdir(p, 0700))
}

func (d *disk) Rename(_ context.Context, from, to string) error {
	if _, err := d.at("rename", to); err != nil {
		return err
	}
	return failure(os.Rename(d.path(from), d.path(to)))
}

func (d *disk) Remove(_ context.Context, path string) error { return failure(os.Remove(d.path(path))) }

func (d *disk) write(t *testing.T, path, text string) {
	t.Helper()
	check(t, os.MkdirAll(filepath.Dir(d.path(path)), 0700))
	check(t, os.WriteFile(d.path(path), []byte(text), 0600))
}

func (d *disk) read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(d.path(path))
	check(t, err)
	return string(data)
}
