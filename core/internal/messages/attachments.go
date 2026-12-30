package messages

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/machines"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link/show"
)

// Attachment is a file or directory in a message.
type Attachment struct {
	ID   id.Attachment
	Name string
	Kind AttachmentKind
	Size int64 // Bytes. Of the tar archive, for a directory.
}

type AttachmentKind string

const (
	File      AttachmentKind = "file"
	Directory AttachmentKind = "directory"
)

const (
	maxAttachments = 256
	maxUpload      = 64 << 20
	unusedFor      = 24 * time.Hour // How long an upload waits for its message.
)

// files keeps the contents, one file each. Only our IDs become file names.
type files struct {
	db  *store.DB
	dir string
}

// Open returns a service that keeps attachments in the state directory of Core.
// It removes what an interrupted upload has left there, so nothing else may use
// the directory yet.
func Open(ctx context.Context, db *store.DB, log *events.Log, l *loop.Service, ms *machines.Service, state string) (*Service, error) {
	f := &files{db, filepath.Join(state, "attachments")}
	if err := os.Mkdir(f.dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, err
	}
	if info, err := os.Lstat(f.dir); err != nil {
		return nil, err
	} else if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return nil, errors.New("the directory of the attachments must be private")
	}
	known := map[string]bool{}
	if err := db.Read(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT id FROM attachments`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a string
			if err := rows.Scan(&a); err != nil {
				return err
			}
			known[a] = true
		}
		return rows.Err()
	}); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(f.dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), id.Attachment("").Prefix()) && !known[e.Name()] {
			if err := os.Remove(filepath.Join(f.dir, e.Name())); err != nil {
				return nil, err
			}
		}
	}
	return &Service{log: log, loop: l, files: f, machines: ms, pending: make(chan struct{}, 1)}, nil
}

// sweep removes rows and then their files. If Core stops in between, Open
// removes the files.
func (f *files) sweep(ctx context.Context, now time.Time) error {
	var gone []string
	if err := f.db.Write(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`DELETE FROM attachments WHERE message IS NULL AND delivery IS NULL AND expires<=? RETURNING id`, now.UnixMilli())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var a string
			if err := rows.Scan(&a); err != nil {
				return err
			}
			gone = append(gone, a)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	return f.remove(gone)
}

func (f *files) remove(ids []string) error {
	var errs []error
	for _, a := range ids {
		errs = append(errs, os.Remove(filepath.Join(f.dir, a)))
	}
	return errors.Join(errs...)
}

// The name is shown to people and becomes a file name on a Machine.
func validFilename(name string) bool {
	return valid(name) && strings.TrimSpace(name) != "" && name != "." && name != ".." && len(name) <= 255 &&
		!strings.ContainsAny(name, `/\`) && strings.IndexFunc(name, unicode.IsControl) < 0
}

// Upload keeps a file of the owner until a message uses it, for up to 24 hours.
func (s *Service) Upload(ctx context.Context, p id.Project, name string, r io.Reader) (Attachment, error) {
	if !validFilename(name) {
		return Attachment{}, problem.Invalid.Errorf("a file name has up to 255 bytes, without slashes and control characters")
	}
	return s.files.add(ctx, p, name, File, func(w io.Writer) error {
		n, err := io.Copy(w, io.LimitReader(r, maxUpload+1))
		if err == nil && n > maxUpload {
			err = problem.TooLarge.Errorf("a file can have up to 64 MiB")
		}
		return err
	})
}

// add writes and syncs the content before its row, so every row has its content.
func (f *files) add(ctx context.Context, p id.Project, name string, kind AttachmentKind, write func(io.Writer) error) (_ Attachment, err error) {
	a := Attachment{ID: id.New[id.Attachment](), Name: name, Kind: kind}
	file, err := os.OpenFile(filepath.Join(f.dir, string(a.ID)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return a, err
	}
	defer func() {
		err = errors.Join(err, file.Close())
		if err != nil {
			_ = os.Remove(file.Name())
		}
	}()
	if err := write(file); err != nil {
		return a, err
	}
	if a.Size, err = file.Seek(0, io.SeekCurrent); err != nil {
		return a, err
	}
	if err := file.Sync(); err != nil {
		return a, err
	}
	dir, err := os.Open(f.dir)
	if err != nil {
		return a, err
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return a, err
	}
	fault.Point("messages/attachment/written")
	return a, f.db.Write(ctx, func(tx *store.Tx) error {
		if _, err := team.Resolve(tx, team.Owner(p)); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO attachments(id, project, name, kind, size, expires) VALUES(?, ?, ?, ?, ?, ?)`,
			a.ID, p, a.Name, a.Kind, a.Size, time.Now().Add(unusedFor).UnixMilli())
		return err
	})
}

// Download opens an attachment that the owner has uploaded or that is part of a
// message from or to the owner. The caller closes it.
func (s *Service) Download(ctx context.Context, p id.Project, which id.Attachment) (Attachment, io.ReadCloser, error) {
	none := problem.NotFound.Errorf("there is no such attachment")
	a := Attachment{ID: which}
	err := s.files.db.Read(ctx, func(tx *store.Tx) error {
		return tx.QueryRow(`SELECT a.name, a.kind, a.size FROM attachments a LEFT JOIN messages m ON m.number=a.message
 WHERE a.id=? AND a.project=? AND (a.message IS NULL AND a.expires>? OR m.sender='human' OR m.recipient='human')`, which, p, time.Now().UnixMilli()).
			Scan(&a.Name, &a.Kind, &a.Size)
	})
	if errors.Is(err, sql.ErrNoRows) {
		err = none
	}
	if err != nil {
		return a, nil, err
	}
	r, err := s.files.open(a.ID)
	if errors.Is(err, fs.ErrNotExist) {
		err = none // It expired just now.
	}
	if err != nil {
		return a, nil, err
	}
	return a, r, nil
}

func (f *files) open(a id.Attachment) (*os.File, error) {
	return os.Open(filepath.Join(f.dir, string(a)))
}

// Files are the attachments of a Draft. They are prepared before the transaction,
// because that reads whole files. If it failed, only Append says so: the same request
// may have used up the uploads just now, and then Append returns its message.
type Files struct {
	list   []Attachment
	images []loop.Image
	err    error
}

// Uploads prepares files that the owner has uploaded. One that is named twice is
// attached once.
func (s *Service) Uploads(ctx context.Context, p id.Project, ids []id.Attachment) Files {
	if len(ids) == 0 {
		return Files{}
	}
	if len(ids) > maxAttachments {
		return Files{err: problem.Invalid.Errorf("a message can have up to %d attachments", maxAttachments)}
	}
	var out Files
	seen := map[id.Attachment]bool{}
	out.err = s.files.db.Read(ctx, func(tx *store.Tx) error {
		for _, which := range ids {
			if seen[which] {
				continue
			}
			seen[which] = true
			a := Attachment{ID: which}
			err := tx.QueryRow(`SELECT name, kind, size FROM attachments WHERE id=? AND project=? AND message IS NULL AND expires>?`,
				which, p, time.Now().UnixMilli()).Scan(&a.Name, &a.Kind, &a.Size)
			if errors.Is(err, sql.ErrNoRows) {
				err = errUsed
			}
			if err != nil {
				return err
			}
			out.list = append(out.list, a)
		}
		return nil
	})
	if out.err == nil {
		out.images, out.err = s.files.images(ctx, out.list)
	}
	return out
}

var errUsed = problem.Invalid.Errorf("an attachment has expired or was sent already")

// images reads those that the model can see directly. What is no image, or does
// not fit any more, is only a file.
func (f *files) images(ctx context.Context, list []Attachment) (out []loop.Image, _ error) {
	var used show.Budget
	for _, a := range list {
		if a.Kind != File {
			continue
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file, err := f.open(a.ID)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, errUsed
		}
		if err != nil {
			return nil, err
		}
		try := used // What is no image costs nothing.
		im, err := try.Read(file, a.Size)
		file.Close()
		if err != nil {
			continue
		}
		used = try
		out = append(out, loop.Image{MIMEType: im.MIMEType, Data: im.Data})
	}
	return out, nil
}

// claim makes prepared files part of m, and queues them for an agent. Another
// message may have used them since, or they may have expired.
func (s *Service) claim(tx *store.Tx, m *Message, to team.Recipient, list []Attachment) error {
	if len(list) == 0 {
		return nil
	}
	var delivery any
	if to.Agent != "" {
		delivery = m.ID
		if _, err := tx.Exec(`INSERT INTO deliveries(message, number, agent) VALUES(?, ?, ?)`, m.ID, m.Number, to.Agent); err != nil {
			return err
		}
		tx.AfterCommit(s.deliver)
	}
	for i, a := range list {
		r, err := tx.Exec(`UPDATE attachments SET message=?, position=?, delivery=?, expires=0 WHERE id=? AND project=? AND message IS NULL AND expires>?`,
			m.Number, i, delivery, a.ID, m.Project, time.Now().UnixMilli())
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return errUsed
		}
	}
	m.Attachments = list
	return nil
}

func sorted(rows *sql.Rows, err error) (list []Attachment, _ error) {
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var a Attachment
		if err := rows.Scan(&a.ID, &a.Name, &a.Kind, &a.Size); err != nil {
			return nil, err
		}
		list = append(list, a)
	}
	return list, rows.Err()
}

// attachments fills in those of each message.
func attachments(tx *store.Tx, list []Message) error {
	if len(list) == 0 {
		return nil
	}
	at := map[int64]*Message{}
	var numbers []int64
	for i := range list {
		at[list[i].Number] = &list[i]
		numbers = append(numbers, list[i].Number)
	}
	wanted, err := json.Marshal(numbers)
	if err != nil {
		return err
	}
	rows, err := tx.Query(`SELECT message, id, name, kind, size FROM attachments WHERE message IN (SELECT value FROM json_each(?)) ORDER BY message, position`, string(wanted))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var number int64
		var a Attachment
		if err := rows.Scan(&number, &a.ID, &a.Name, &a.Kind, &a.Size); err != nil {
			return err
		}
		at[number].Attachments = append(at[number].Attachments, a)
	}
	return rows.Err()
}
