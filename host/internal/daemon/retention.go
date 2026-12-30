//go:build darwin || linux

package daemon

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	machines "github.com/acentricai/projects/internal/link"
)

// DefaultCommandRetention is how long a new daemon keeps a finished command.
const DefaultCommandRetention = 7 * 24 * time.Hour

// The first sweep waits so the application can set its own retention and a
// short-lived daemon removes nothing. Tests shorten both.
var sweepDelay, sweepInterval = time.Minute, time.Hour

// SetCommandRetention sets how long the daemon keeps a finished command's
// record, output and files, counted from when it finished. Zero keeps them
// until ForgetCommand. Running commands are never removed. The daemon removes
// expired commands a minute after it opens and then hourly, so set this
// right after opening.
func (d *Daemon) SetCommandRetention(keep time.Duration) error {
	if keep < 0 {
		return fmt.Errorf("%w: negative command retention", machines.ErrInvalid)
	}
	d.keep.Store(int64(keep))
	return nil
}

func (d *Daemon) sweep(delay, interval time.Duration) {
	defer close(d.swept)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	for {
		select {
		case <-d.stop:
			return
		case <-timer.C:
		}
		if keep := time.Duration(d.keep.Load()); keep > 0 {
			d.expireCommands(time.Now().Add(-keep))
		}
		timer.Reset(interval)
	}
}

// expireCommands forgets finished commands last written before cutoff and
// completes removals that an earlier run left behind. Each step is
// independent, so a failure waits for the next sweep.
func (d *Daemon) expireCommands(cutoff time.Time) {
	entries, _ := os.ReadDir(d.root)
	for _, entry := range entries {
		select {
		case <-d.stop:
			return
		default:
		}
		path := filepath.Join(d.root, entry.Name())
		if strings.HasSuffix(entry.Name(), goneSuffix) {
			_ = removeTree(path)
			continue
		}
		if !entry.IsDir() || len(entry.Name()) != sha256.Size*2 {
			continue
		}
		j := job(path)
		if written, err := j.written(); err != nil || written.After(cutoff) {
			continue
		}
		// A record whose supervisor died becomes lost now and expires later.
		_, _ = j.snapshot()
		_ = j.forget(cutoff)
	}
}
