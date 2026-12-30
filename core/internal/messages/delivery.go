package messages

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link"
)

const inbox = "~/.agent/attachments"

// folder is where the attachments of a message go on the Machine of its recipient.
func folder(m id.Message) string {
	return inbox + "/" + strings.TrimPrefix(string(m), m.Prefix())
}

// Paths returns where the recipient finds each attachment, or nil for people. The
// copies may still be on their way.
func (m Message) Paths() []string {
	if m.Delivery == team.ToHuman {
		return nil
	}
	return paths(folder(m.ID), m.Attachments)
}

// paths keeps the names. If two are the same, also for a file system that ignores
// case, every attachment gets a numbered directory.
func paths(dir string, list []Attachment) (out []string) {
	seen := map[string]bool{}
	for _, a := range list {
		seen[strings.ToLower(a.Name)] = true
	}
	for i, a := range list {
		if len(seen) < len(list) {
			out = append(out, dir+"/"+strconv.Itoa(i+1)+"/"+a.Name)
		} else {
			out = append(out, dir+"/"+a.Name)
		}
	}
	return out
}

// signal wakes everybody who waits. Get the channel before looking.
type signal struct {
	mu   sync.Mutex
	next chan struct{}
}

func (s *signal) wait() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.next == nil {
		s.next = make(chan struct{})
	}
	return s.next
}

func (s *signal) wake() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.next != nil {
		close(s.next)
		s.next = nil
	}
}

func (s *Service) deliver() {
	select {
	case s.pending <- struct{}{}:
	default:
	}
}

type delivery struct {
	message id.Message
	number  int64
	agent   id.Agent
}

// Run copies attachments to the Machines of their recipients and removes those
// that nobody can use any more, until ctx ends. After a restart it continues.
func (s *Service) Run(ctx context.Context) error {
	var all sync.WaitGroup
	defer all.Wait()
	active := map[id.Message]bool{}
	done := make(chan id.Message)
	hourly := time.NewTicker(time.Hour)
	defer hourly.Stop()
	sweep := true
	for {
		if sweep {
			sweep = false
			if err := s.files.sweep(ctx, time.Now()); err != nil && ctx.Err() == nil {
				slog.Error("unused attachments could not be removed", "error", err)
			}
		}
		changed := s.log.Next()
		ready, waiting, err := s.deliveries(ctx)
		var again <-chan time.Time
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Error("attachments could not be delivered", "error", err)
			again = time.After(time.Second)
		}
		if !waiting {
			changed = nil
		}
		for _, d := range ready {
			if active[d.message] {
				continue
			}
			active[d.message] = true
			all.Go(func() {
				if err := s.transfer(ctx, d); err != nil && ctx.Err() == nil {
					slog.Error("the end of a delivery could not be saved", "error", err)
					sleep(ctx, time.Second)
				}
				select {
				case done <- d.message:
				case <-ctx.Done():
				}
			})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.pending:
		case m := <-done:
			delete(active, m)
		case <-changed: // Perhaps the Machine is ready or the member is back.
		case <-hourly.C:
			sweep = true
		case <-again:
		}
	}
}

func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// deliveries returns those that can start, and whether others wait for a member or
// its Machine.
func (s *Service) deliveries(ctx context.Context) (ready []delivery, waiting bool, err error) {
	err = s.files.db.Read(ctx, func(tx *store.Tx) error {
		list, err := queued(tx, "")
		if err != nil {
			return err
		}
		for _, d := range list {
			who, err := team.Find(tx, d.agent)
			if err != nil {
				return err
			}
			ok := false
			if !who.Archived {
				if ok, err = s.machines.Ready(tx, who.Machine); err != nil {
					if _, known := problem.Of(err); !known {
						return err
					}
				}
			}
			if ok {
				ready = append(ready, d)
			} else {
				waiting = true
			}
		}
		return nil
	})
	return ready, waiting, err
}

func queued(tx *store.Tx, a id.Agent) (list []delivery, err error) {
	rows, err := tx.Query(`SELECT message, number, agent FROM deliveries WHERE ?='' OR agent=? ORDER BY number`, a, a)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var d delivery
		if err := rows.Scan(&d.message, &d.number, &d.agent); err != nil {
			return nil, err
		}
		list = append(list, d)
	}
	return list, rows.Err()
}

// Settled waits until nothing is on its way to an agent. A failed delivery has
// also ended. It does not wait for a Machine whose setup has failed.
func (s *Service) Settled(ctx context.Context, a id.Agent) error {
	if s.files == nil {
		return nil
	}
	for {
		ended, changed := s.settled.wait(), s.log.Next()
		pending := false
		if err := s.files.db.Read(ctx, func(tx *store.Tx) error {
			list, err := queued(tx, a)
			if err != nil || len(list) == 0 {
				return err
			}
			who, err := team.Find(tx, a)
			if err != nil {
				return err
			}
			_, err = s.machines.Ready(tx, who.Machine)
			_, failed := problem.Of(err)
			if pending = err == nil; failed {
				err = nil
			}
			return err
		}); err != nil || !pending {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ended:
		case <-changed:
		}
	}
}

// transfer copies the attachments of one message. If that fails, the recipient
// learns how to get them later. Only a stop of Core leaves the delivery as it is.
func (s *Service) transfer(ctx context.Context, d delivery) error {
	var who team.Subject
	var list []Attachment
	err := s.files.db.Read(ctx, func(tx *store.Tx) (err error) {
		if who, err = team.Find(tx, d.agent); err != nil {
			return err
		}
		list, err = sorted(tx.Query(`SELECT id, name, kind, size FROM attachments WHERE delivery=? ORDER BY position`, d.message))
		return err
	})
	if errors.Is(err, problem.NotFound) {
		return nil // The recipient was removed, and the delivery with it.
	}
	if err != nil {
		return err
	}
	failure := s.copy(ctx, who.Machine, folder(d.message), list, true)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	fault.Point("messages/delivery/copied")
	return s.files.db.Write(ctx, func(tx *store.Tx) error {
		r, err := tx.Exec(`DELETE FROM deliveries WHERE message=?`, d.message)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n == 0 {
			return err
		}
		tx.AfterCommit(s.settled.wake)
		if failure == nil {
			return nil
		}
		slog.Warn("attachments could not be delivered", "message", d.message, "agent", d.agent, "error", failure)
		text := "The attachments of a message could not be copied to your Machine. The message no longer exists."
		var there bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM messages WHERE number=?)`, d.number).Scan(&there); err != nil {
			return err
		}
		if there {
			text = fmt.Sprintf("The attachments of %[1]s could not be copied to your Machine. Check your Machine, then get them with: tools message download %[1]s --output /new/directory", ref(d.number))
		}
		return s.loop.Enqueue(tx, d.agent, loop.Input{Key: "attachments:" + string(d.message), Kind: loop.KindSystem, Delivery: team.Notice, Text: text})
	})
}

// acquire wakes a Machine that sleeps. It gives up after a while if the Machine
// stays offline, which is no fault of ctx.
func (s *Service) acquire(ctx context.Context, m id.Machine) (machines.Lease, error) {
	l, err := s.machines.AcquireReady(ctx, m)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		err = link.ErrOffline
	}
	return l, err
}

// copy puts attachments into a new directory on a Machine, with a single rename at
// the end.
//
// A delivery has a directory of its own. If it exists, an earlier attempt got
// through and only its answer was lost. The agent may have changed the files since.
func (s *Service) copy(ctx context.Context, to id.Machine, dir string, list []Attachment, delivery bool) error {
	m, err := s.acquire(ctx, to)
	if err != nil {
		return err
	}
	defer m.Release()
	there := func() bool {
		info, err := m.Machine.Stat(ctx, dir)
		return delivery && err == nil && info.IsDir()
	}
	if there() {
		return nil
	}
	if delivery {
		if err := makeInbox(ctx, m.Machine); err != nil {
			return err
		}
	}
	r, w := io.Pipe()
	packed := make(chan error, 1)
	go func() {
		err := s.files.pack(w, dir, list)
		w.CloseWithError(err)
		packed <- err
	}()
	err = importTree(ctx, m.Machine, dir, r)
	r.Close()
	if failed := <-packed; err == nil {
		err = failed
	}
	if err != nil && there() {
		return nil
	}
	return err
}

func makeInbox(ctx context.Context, m link.Files) error {
	for _, dir := range []string{path.Dir(inbox), inbox} {
		if err := m.Mkdir(ctx, dir); err != nil {
			info, e := m.Stat(ctx, dir)
			if e != nil {
				return errors.Join(err, e)
			}
			if !info.IsDir() {
				return fmt.Errorf("%w: %s is not a directory", link.ErrDenied, dir)
			}
		}
	}
	return nil
}

// pack writes the attachments as one tar archive, with their paths below dir.
func (f *files) pack(w io.Writer, dir string, list []Attachment) error {
	tw := tar.NewWriter(w)
	entry := func(name string, kind byte, size int64, r io.Reader) error {
		err := tw.WriteHeader(&tar.Header{Name: name, Typeflag: kind, Size: size})
		if err == nil && kind == tar.TypeReg {
			_, err = io.Copy(tw, r)
		}
		return err
	}
	for i, target := range paths(dir, list) {
		name := strings.TrimPrefix(target, dir+"/")
		if err := func() error {
			src, err := f.open(list[i].ID)
			if err != nil {
				return err
			}
			defer src.Close()
			if list[i].Kind == File {
				return entry(name, tar.TypeReg, list[i].Size, src)
			}
			if err := entry(name, tar.TypeDir, 0, nil); err != nil {
				return err
			}
			return walkTree(src, func(child string, h *tar.Header, r io.Reader) error {
				return entry(name+"/"+child, h.Typeflag, h.Size, r)
			})
		}(); err != nil {
			return err
		}
	}
	return tw.Close()
}

// ErrDestination means that nothing was copied, because there is something already.
var ErrDestination = problem.Conflict.Errorf("the output directory must be new")

// Fetch copies the original attachments of a message to a new directory on the
// Machine of an agent that has sent or received it, and returns their paths.
func (s *Service) Fetch(ctx context.Context, who team.Subject, ref, dir string) ([]string, error) {
	dir = strings.TrimRight(dir, "/")
	if link.ValidatePath(dir) != nil || dir == "~" || !validFilename(path.Base(dir)) {
		return nil, problem.Invalid.Errorf("the output directory must be absolute or start with ~/")
	}
	var m Message
	err := s.files.db.Read(ctx, func(tx *store.Tx) (err error) { m, err = Get(tx, who, ref); return err })
	if err != nil {
		return nil, err
	}
	if len(m.Attachments) == 0 {
		return nil, problem.NotFound.Errorf("%s has no attachments", ref)
	}
	err = s.copy(ctx, who.Machine, dir, m.Attachments, false)
	if errors.Is(err, link.ErrConflict) {
		return nil, ErrDestination
	}
	return paths(dir, m.Attachments), err
}

// ErrCapture means that a file or directory of an agent could not be read.
var ErrCapture = problem.Invalid.Errorf("could not read the attachment")

// Capture reads the attachments of a draft, which are paths on the Machine of the
// agent that sends it. For a retry it reads nothing, because Append returns the first
// message. Call Discard at the end, whether the message was sent or not.
func (s *Service) Capture(ctx context.Context, d Draft) (out Files) {
	from, sent := d.From, false
	if out.err = s.files.db.Read(ctx, func(tx *store.Tx) (err error) { _, sent, err = Replay(tx, d); return err }); out.err != nil || sent {
		return out
	}
	if len(d.Attachments) > maxAttachments {
		out.err = problem.Invalid.Errorf("a message can have up to %d attachments", maxAttachments)
		return out
	}
	// It may want to pass on what it has only just received.
	if out.err = errors.Join(s.machines.WaitReady(ctx, from.Machine), s.Settled(ctx, from.Agent)); out.err != nil {
		return out
	}
	m, err := s.acquire(ctx, from.Machine)
	if err != nil {
		out.err = err
		return out
	}
	defer m.Release()
	for _, src := range d.Attachments {
		a, err := s.files.capture(ctx, m.Machine, from.Project, src)
		if err != nil {
			out.err = err
			if ctx.Err() == nil && !errors.Is(err, link.ErrOffline) {
				out.err = fmt.Errorf("%w: %w", ErrCapture, err)
			}
			return out
		}
		out.list = append(out.list, a)
	}
	out.images, out.err = s.files.images(ctx, out.list)
	return out
}

// Discard removes what Capture has read and no message has used.
func (s *Service) Discard(ctx context.Context, f Files) error {
	if len(f.list) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var gone []string
	if err := s.files.db.Write(ctx, func(tx *store.Tx) error {
		for _, a := range f.list {
			r, err := tx.Exec(`DELETE FROM attachments WHERE id=? AND message IS NULL AND delivery IS NULL AND expires>0`, a.ID)
			if err != nil {
				return err
			}
			if n, err := r.RowsAffected(); err != nil {
				return err
			} else if n == 1 {
				gone = append(gone, string(a.ID))
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return s.files.remove(gone)
}

// capture reads one file or directory. A file must not change meanwhile.
func (f *files) capture(ctx context.Context, m link.Files, p id.Project, src string) (Attachment, error) {
	src = strings.TrimRight(src, "/")
	if link.ValidatePath(src) != nil || src == "~" || !validFilename(path.Base(src)) {
		return Attachment{}, link.ErrInvalid
	}
	before, err := m.Stat(ctx, src)
	switch {
	case err != nil:
		return Attachment{}, err
	case before.IsDir():
		return f.add(ctx, p, path.Base(src), Directory, func(w io.Writer) error { return exportTree(ctx, m, src, w) })
	case !before.Mode.IsRegular():
		return Attachment{}, link.ErrInvalid
	}
	return f.add(ctx, p, path.Base(src), File, func(w io.Writer) error {
		r, err := m.OpenFile(ctx, src, 0)
		if err != nil {
			return err
		}
		defer r.Close()
		n, err := io.Copy(w, r)
		if err != nil {
			return err
		}
		after, err := m.Stat(ctx, src)
		if err != nil {
			return err
		}
		if !after.Mode.IsRegular() || before.Size != n || after.Size != n || !after.ModTime.Equal(before.ModTime) {
			return fmt.Errorf("%w: it changed while it was read", link.ErrConflict)
		}
		return nil
	})
}
