package messages

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/fault/faulttest"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
)

func (o *office) upload(name, content string) id.Attachment {
	o.t.Helper()
	a, err := o.s.Upload(o.t.Context(), o.person.Project, name, strings.NewReader(content))
	check(o.t, err)
	return a.ID
}

func (o *office) attach(key string, ids ...id.Attachment) (Message, error) {
	d := Draft{From: o.person, To: "manager", Content: "Look", Key: key, Files: o.s.Uploads(o.t.Context(), o.person.Project, ids)}
	for _, a := range ids {
		d.Attachments = append(d.Attachments, string(a))
	}
	return o.send(d)
}

// stored returns the names in the directory of the attachments.
func (o *office) stored() (names []string) {
	o.t.Helper()
	entries, err := os.ReadDir(filepath.Join(o.state, "attachments"))
	check(o.t, err)
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func (o *office) download(p id.Project, a id.Attachment) (string, error) {
	_, r, err := o.s.Download(o.t.Context(), p, a)
	if err != nil {
		return "", err
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	return string(data), err
}

func picture(t *testing.T, side int) string {
	t.Helper()
	var b bytes.Buffer
	check(t, png.Encode(&b, image.NewGray(image.Rect(0, 0, side, side))))
	return b.String()
}

// The answer to a send got lost after the message had used up its uploads.
func TestUploadRetry(t *testing.T) {
	o := newOffice(t)
	text, pic := o.upload("report.pdf", "%PDF"), o.upload("a.png", picture(t, 8))
	first, err := o.attach("k", text, pic, text)
	check(t, err)
	if len(first.Attachments) != 2 || first.Attachments[0] != (Attachment{text, "report.pdf", File, 4}) || first.Attachments[1].ID != pic {
		t.Fatal(first.Attachments)
	}
	again, err := o.attach("k", text, pic, text)
	check(t, err)
	if !reflect.DeepEqual(first, again) {
		t.Fatal(again)
	}
	_, err = o.attach("k", pic)
	want(t, err, problem.Conflict)
	_, err = o.attach("k", make([]id.Attachment, maxAttachments+1)...)
	want(t, err, problem.Conflict)
	_, err = o.attach("other", text)
	want(t, err, problem.Invalid)
	if in := o.inputs(o.manager); len(in) != 1 || in[0].Digest == "" {
		t.Fatal("the agent does not get the message once and with its image", in)
	}
}

// Both have prepared the same upload. Only one message may have it, and the other
// must leave nothing behind.
func TestAttachmentConcurrentSends(t *testing.T) {
	o := newOffice(t)
	a := o.upload("a", "x")
	files := o.s.Uploads(t.Context(), o.person.Project, []id.Attachment{a})
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, key := range []string{"a", "b"} {
		wg.Go(func() {
			results <- o.db.Write(context.Background(), func(tx *store.Tx) error {
				_, err := o.s.Append(tx, Draft{From: o.person, To: "manager", Content: key, Key: key, Attachments: []string{string(a)}, Files: files})
				return err
			})
		})
	}
	wg.Wait()
	one, two := <-results, <-results
	if (one == nil) == (two == nil) || !errors.Is(errors.Join(one, two), problem.Invalid) {
		t.Fatal(one, two)
	}
	if n := len(o.inputs(o.manager)); n != 1 {
		t.Fatal(n)
	}
}

func TestAttachmentScope(t *testing.T) {
	o := newOffice(t)
	var other id.Project
	check(t, o.write(func(tx *store.Tx) error {
		who, err := o.people.CreateProject(tx, o.project)
		other = who.Project
		return err
	}))
	a := o.upload("a", "secret")
	if text, err := o.download(o.person.Project, a); err != nil || text != "secret" {
		t.Fatal(text, err)
	}
	_, err := o.download(other, a)
	want(t, err, problem.NotFound)
	want(t, o.s.Uploads(t.Context(), other, []id.Attachment{a}).err, problem.Invalid)
	_, err = o.s.Upload(t.Context(), "pr-none", "a", strings.NewReader("x"))
	want(t, err, problem.NotFound)
	for _, name := range []string{"", " ", "..", "a/b", `a\b`, "a\nb", "a\x00", "\xff", strings.Repeat("x", 256)} {
		_, err := o.s.Upload(t.Context(), o.person.Project, name, strings.NewReader("x"))
		want(t, err, problem.Invalid)
	}
	_, err = o.s.Upload(t.Context(), o.person.Project, "large", io.LimitReader(zeros{}, maxUpload+1))
	want(t, err, problem.TooLarge)
	want(t, o.s.Uploads(t.Context(), other, make([]id.Attachment, maxAttachments+1)).err, problem.Invalid)
	if left := o.stored(); len(left) != 1 {
		t.Fatal("a refused upload was kept", left)
	}

	// What agents send each other is not for people.
	_, err = o.attach("k", a)
	check(t, err)
	check(t, o.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE messages SET sender=?`, o.member.Member)
		return err
	}))
	_, err = o.download(o.person.Project, a)
	want(t, err, problem.NotFound)
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// A file lives as long as its message or delivery, or 24 hours without one.
func TestAttachmentLifetime(t *testing.T) {
	o := newOffice(t)
	ctx := t.Context()
	kept, unused := o.upload("kept", "1"), o.upload("unused", "2")
	m, err := o.attach("k", kept)
	check(t, err)
	check(t, o.s.files.sweep(ctx, time.Now().Add(23*time.Hour)))
	if len(o.stored()) != 2 {
		t.Fatal(o.stored())
	}
	check(t, o.s.files.sweep(ctx, time.Now().Add(25*time.Hour)))
	if left := o.stored(); len(left) != 1 || left[0] != string(kept) {
		t.Fatal(left)
	}
	_, err = o.attach("l", unused)
	want(t, err, problem.Invalid)
	stop := o.deliver()
	o.settled(o.manager)
	stop()
	check(t, o.write(func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM messages WHERE number=?`, m.Number)
		return err
	}))
	check(t, o.s.files.sweep(ctx, time.Now()))
	if left := o.stored(); len(left) != 0 {
		t.Fatal(left)
	}
	late := o.upload("late", "3")
	check(t, o.write(func(tx *store.Tx) error { _, err := tx.Exec(`UPDATE attachments SET expires=1`); return err }))
	_, err = o.attach("m", late)
	want(t, err, problem.Invalid)

	// Core stops after the content is written and before anybody knows of it.
	reached, release := faulttest.Block(t, "messages/attachment/written")
	done := make(chan error)
	go func() {
		_, err := o.s.Upload(ctx, o.person.Project, "lost", strings.NewReader("4"))
		done <- err
	}()
	receive(t, reached)
	if len(o.stored()) != 2 {
		t.Fatal(o.stored())
	}
	_, err = Open(ctx, o.db, events.New(), o.loop, o.machines, o.state)
	check(t, err)
	if left := o.stored(); len(left) != 1 || left[0] != string(late) {
		t.Fatal(left)
	}
	release()
	check(t, receive(t, done))
}

// The model sees as many images as fit. The others are only files.
func TestInlineImages(t *testing.T) {
	o := newOffice(t)
	pic := picture(t, 8)
	ids := []id.Attachment{o.upload("no.png", "no image"), o.upload("huge.png", pic+strings.Repeat("x", 5<<20))}
	for range 17 {
		ids = append(ids, o.upload("a.png", pic))
	}
	files := o.s.Uploads(t.Context(), o.person.Project, ids)
	check(t, files.err)
	if len(files.list) != 19 || len(files.images) != 16 || files.images[0].MIMEType != "image/png" || string(files.images[0].Data) != pic {
		t.Fatal(len(files.list), len(files.images))
	}
}
