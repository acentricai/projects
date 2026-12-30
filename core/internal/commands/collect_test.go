package commands

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/linktest"
)

type imageHost struct {
	*linktest.Machine
	files   map[string][]byte
	symlink string
}

func (h imageHost) Stat(_ context.Context, file string) (link.FileInfo, error) {
	if file == h.symlink {
		return link.FileInfo{Mode: fs.ModeSymlink}, nil
	}
	if b, ok := h.files[file]; ok {
		return link.FileInfo{Size: int64(len(b))}, nil
	}
	return link.FileInfo{Mode: fs.ModeDir}, nil
}
func (h imageHost) OpenFile(_ context.Context, file string, _ int64) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(h.files[file])), nil
}

func TestShow(t *testing.T) {
	ctx := t.Context()
	var pngBytes bytes.Buffer
	check(t, png.Encode(&pngBytes, image.NewGray(image.Rect(0, 0, 2, 2))))
	webp, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	check(t, err)
	const a = "/cmd/files/.tools-show-01/01.png"
	const b = "/cmd/files/.tools-show-02/01.webp"
	host := &imageHost{Machine: &linktest.Machine{}, files: map[string][]byte{a: pngBytes.Bytes(), b: webp}}
	f := open(t, host, Handlers{})
	r := &link.CommandResult{ExitCode: new(0), Files: []link.CommandFile{{Path: a, Size: int64(pngBytes.Len())}, {Path: b, Size: int64(len(webp))}}}
	st := Status{Machine: f.m, Number: 1, Command: link.Command{LogPath: "/cmd/output", Result: r, State: link.Exited}}
	result := f.s.Finished(ctx, st).Result
	if result.IsError || len(result.Images) != 2 || !bytes.Equal(result.Images[0].Data, pngBytes.Bytes()) || !bytes.Equal(result.Images[1].Data, webp) {
		t.Fatal(result.Text)
	}
	for _, file := range []string{"/cmd/files", path.Dir(b), b} {
		host.symlink = file
		result = f.s.Finished(ctx, st).Result
		if !result.IsError || len(result.Images) != 0 || !strings.Contains(result.Text, "Could not retrieve") {
			t.Fatal("accepted changed result or returned partial batch")
		}
	}
	host.symlink = ""
	r.Files[1].Size--
	if images, err := collect(ctx, host, st.Command); err == nil || len(images) != 0 {
		t.Fatal("accepted resized image")
	}
	r.Files[1].Size++
	r.Files[1].Path = "/other/files/.tools-show-01/01.webp"
	if _, err := collect(ctx, host, st.Command); err == nil {
		t.Fatal("collected another command's image")
	}
}

func TestUnmarkedFilesDoNotAcquire(t *testing.T) {
	// No Machine service: even a lookup would panic.
	r := &link.CommandResult{ExitCode: new(0), Files: []link.CommandFile{{Path: "/files/bash.pid"}, {Path: "/files/.staging/01.png"}, {Path: "/files/random.webp"}}}
	st := Status{Command: link.Command{State: link.Exited, Result: r}}
	if result := new(Service).Finished(t.Context(), st).Result; result.IsError || len(result.Images) != 0 {
		t.Fatal(result.Text)
	}
}

// The saved listing, not a new walk of files/, defines what can be shown.
func (h imageHost) WaitCommand(ctx context.Context, c link.CommandID, wait time.Duration) (link.Command, error) {
	st, err := h.Machine.WaitCommand(ctx, c, wait)
	if err == nil && st.Result != nil {
		st.LogPath = "/cmd/output"
		r := *st.Result
		for _, p := range slices.Sorted(maps.Keys(h.files)) {
			r.Files = append(r.Files, link.CommandFile{Path: p, Size: int64(len(h.files[p]))})
		}
		st.Result = &r
	}
	return st, err
}

func TestNoticeImages(t *testing.T) {
	ctx := t.Context()
	var pngBytes bytes.Buffer
	check(t, png.Encode(&pngBytes, image.NewGray(image.Rect(0, 0, 2, 2))))
	host := &imageHost{Machine: &linktest.Machine{}, files: map[string][]byte{"/cmd/files/bash.pid": []byte("123"), "/cmd/files/.tools-show-01/01.png": pngBytes.Bytes()}}
	notices := make(chan Notice, 2)
	h := Handlers{Deliver: func(tx *store.Tx, st Status, n Notice) error { tx.AfterCommit(func() { notices <- n }); return nil }}
	f := open(t, host, h)
	st, err := f.s.Start(ctx, Spec{Key: "images", Kind: AgentBash, Machine: f.m, Agent: "a", Script: "show"}, allow)
	check(t, err)
	f.stop()
	host.Finish(st.Command.ID, 0, "shown")
	f.start(t, h)
	n := receive(t, notices)
	if n.Ref != "b1" || n.Output != "shown" || len(n.Images) != 1 || !bytes.Equal(n.Images[0].Data, pngBytes.Bytes()) || !slices.Equal(n.Paths, []string{"show:b1/image-1.png"}) {
		t.Fatal("wrong image notice")
	}
	result, err := f.s.Wait(ctx, st.ID, 0)
	check(t, err)
	if !result.Acked {
		t.Fatal("lost acknowledgement")
	}
}
