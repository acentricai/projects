//go:build darwin || linux

// Package record stores one private, atomically replaceable record.
package record

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	machines "github.com/acentricai/projects/internal/link"
)

// Store is a private record in a single-purpose state subdirectory.
type Store struct{ dir string }

// Open creates the record directory if necessary. Resolve the path once
// so that subsequent process working directory changes cannot retarget it.
func Open(stateDir, name string) (Store, error) {
	dir, err := filepath.Abs(filepath.Join(stateDir, name))
	if err != nil {
		return Store{}, err
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return Store{}, err
	}
	return Store{dir: dir}, nil
}

// Read loads a record without creating its directory.
func Read(ctx context.Context, stateDir, name string) ([]byte, error) {
	return Store{dir: filepath.Join(stateDir, name)}.Load(ctx)
}

func (s Store) checkDir() error {
	fi, err := os.Lstat(s.dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() || fi.Mode().Perm()&0077 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return fmt.Errorf("%w: state directory must be private and owned by this user", machines.ErrDenied)
	}
	return nil
}

func (s Store) Load(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.checkDir(); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, "record.json"), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, fmt.Errorf("%w: state record must be a private file owned by this user", machines.ErrDenied)
	}
	return io.ReadAll(f)
}

// Serialize read-modify-write across processes. The lock stays on a separate
// inode so that replacing the record never invalidates the lock.
func (s Store) Update(ctx context.Context, change func([]byte) ([]byte, error)) error {
	if err := s.checkDir(); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(s.dir, "lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	for {
		err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	current, err := s.Load(ctx)
	if err != nil {
		return err
	}
	next, err := change(current)
	if err != nil || next == nil {
		return err
	}
	tmp, err := os.CreateTemp(s.dir, ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(next); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.dir, "record.json"))
}
