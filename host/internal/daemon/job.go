//go:build darwin || linux

package daemon

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unicode/utf8"

	machines "github.com/acentricai/projects/internal/link"
)

// A job owns a single directory. IDs are opaque, even when they contain slashes.
type job string

func (d *Daemon) job(id machines.CommandID) job {
	sum := sha256.Sum256([]byte(id))
	var name [sha256.Size * 2]byte
	hex.Encode(name[:], sum[:])
	return job(d.root + "/" + string(name[:]))
}

// Job directories are absolute and clean. All filenames are internal.
func (j job) path(name string) string { return string(j) + "/" + name }

// Only a fingerprint of the request is retained. Never serialize the invocation
// itself to disk. The worker holds the job lock through the final rename.
type record struct {
	Fingerprint [32]byte
	Command     machines.Command
}

func (j job) save(r record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	tmp := j.path("state.tmp")
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, j.path("state.json"))
}

func (j job) read() (record, error) {
	var r record
	data, err := os.ReadFile(j.path("state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return r, machines.ErrNotFound
	}
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, err
	}
	return r, r.Command.Validate()
}

// tryLock returns nil, nil when a launcher or supervisor owns this job and
// ErrNotFound when the job has no directory. Closing the last inherited
// descriptor releases the lock, even after a crash.
func (j job) tryLock() (*os.File, error) {
	for {
		f, err := os.OpenFile(j.path("lock"), os.O_CREATE|os.O_RDWR, 0600)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, machines.ErrNotFound
		}
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, nil
			}
			return nil, err
		}
		// Forgetting a job moves its lock away. Hold the one that is there now.
		held, err := f.Stat()
		if err == nil {
			var current fs.FileInfo
			if current, err = os.Stat(j.path("lock")); err == nil && os.SameFile(held, current) {
				return f, nil
			}
		}
		f.Close()
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
}

// written reports when the record last changed. A directory that holds no
// record reports its own time.
func (j job) written() (time.Time, error) {
	info, err := os.Stat(j.path("state.json"))
	if errors.Is(err, fs.ErrNotExist) {
		info, err = os.Stat(string(j))
	}
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

// forget removes a job that no launcher or supervisor owns. With a cutoff it
// keeps a record that is unfinished or was written after it. Without one it
// leaves a directory that holds no record, since a launch may be about to
// claim it. The directory moves aside first, so its ID is free at once and a
// failure leaves nothing half removed under that ID.
func (d *Daemon) forget(j job, cutoff time.Time) error {
	lock, err := j.tryLock()
	if err != nil {
		return err
	}
	if lock == nil {
		return fmt.Errorf("%w: command is running", machines.ErrConflict)
	}
	defer lock.Close()
	r, readErr := j.read()
	if _, live := d.supervisors.Load(j); live && readErr == nil && !r.Command.State.Done() {
		return fmt.Errorf("%w: command is running", machines.ErrConflict)
	}
	if cutoff.IsZero() {
		if errors.Is(readErr, machines.ErrNotFound) {
			return readErr
		}
	} else {
		written, err := j.written()
		if err != nil || written.After(cutoff) || readErr == nil && !r.Command.State.Done() {
			return err
		}
	}
	gone := string(j) + goneSuffix
	if err := removeTree(gone); err != nil {
		return err
	}
	if err := os.Rename(string(j), gone); err != nil {
		return err
	}
	return removeTree(gone)
}

// goneSuffix marks a job directory that is being removed.
const goneSuffix = ".gone"

// removeTree also removes directories that a command left read-only.
func removeTree(path string) error {
	if err := os.RemoveAll(path); err == nil {
		return nil
	}
	_ = filepath.WalkDir(path, func(name string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() {
			_ = os.Chmod(name, 0700)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// A supervisor we launched can still be writing even if its file lock
// appears free after a cold resume. After a daemon restart the inherited
// lock alone protects the command. Re-read under it before declaring loss.
func (d *Daemon) snapshot(j job) (record, error) {
	r, err := j.read()
	if err != nil || r.Command.State.Done() {
		return r, err
	}
	if _, live := d.supervisors.Load(j); live {
		return r, nil
	}
	lock, err := j.tryLock()
	if err != nil || lock == nil {
		return r, err
	}
	defer lock.Close()
	r, err = j.read()
	if err != nil || r.Command.State.Done() {
		return r, err
	}
	r.Command.State = machines.Lost
	r.Command.Result, err = summarize(j.path("combined.log"), logCounts{})
	if errors.Is(err, fs.ErrNotExist) {
		r.Command.Result = &machines.CommandResult{}
		err = nil
	}
	if err != nil {
		return r, err
	}
	r.Command.Result.Files = j.files()
	return r, j.save(r)
}

// files lists the regular files a command left in its directory, in path
// order. The record is JSON, so it cannot hold a name that is not UTF-8.
func (j job) files() []machines.CommandFile {
	var files []machines.CommandFile
	_ = filepath.WalkDir(j.path("files"), func(path string, entry fs.DirEntry, err error) error {
		if err != nil || !entry.Type().IsRegular() || !utf8.ValidString(path) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		files = append(files, machines.CommandFile{Path: path, Size: info.Size()})
		if len(files) == machines.MaxCommandFiles {
			return fs.SkipAll
		}
		return nil
	})
	return files
}
