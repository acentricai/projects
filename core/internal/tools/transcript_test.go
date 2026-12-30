package tools

import (
	"context"
	"crypto/rand"
	"errors"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/events"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider/scripted"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/store/storetest"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/protocol"
)

func TestTranscriptArguments(t *testing.T) {
	for _, args := range []string{"--last 0", "--last -1", "--last x", "--after -1", "--format raw", "--format=", "--output=", "--kind input", "--through 1", "--agent ag-x", "extra", "--last"} {
		if _, ok := parseTranscript(strings.Fields(args), ""); ok {
			t.Errorf("accepted %q", args)
		}
	}
	for _, args := range []string{"", "--last 1", "--agent ag-x"} {
		if _, ok := parseTranscript(strings.Fields(args), team.Manager); ok {
			t.Errorf("accepted %q without a member", args)
		}
	}
	q, ok := parseTranscript(strings.Fields("mb-x --agent ag-x --last 3 --after 7 --format jsonl --output ~/new"), team.Manager)
	if want := (transcriptQuery{"mb-x", "ag-x", loop.Window{After: 7}, 3, loop.JSONL, "~/new"}); !ok || q != want {
		t.Fatal(q)
	}
}

// The Manager reads the agents of its project, a member its own subagents, and a
// subagent only itself.
func TestTranscriptTarget(t *testing.T) {
	db := storetest.Open(t, events.Schema, accounts.Schema, team.Schema)
	people := team.New(events.New())
	ac := accounts.New(db, events.New(), map[string]accounts.Factory{"scripted": scripted.New(nil).Open})
	t.Cleanup(ac.Close)
	account, err := ac.Register(t.Context(), "scripted", "Test", storetest.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	choice := accounts.Choice{Account: account.ID, Model: "m"}
	var manager, member, other, helper, foreign team.Subject
	err = db.Write(t.Context(), func(tx *store.Tx) (err error) {
		person := func(name string) team.NewMember {
			return team.NewMember{Name: name, Machine: id.New[id.Machine](), Choice: choice}
		}
		grants := accounts.Grants{account.ID: {"m": {}}}
		if manager, err = people.CreateProject(tx, team.NewProject{Name: "One", Grants: grants, Manager: person("")}); err != nil {
			return err
		}
		if foreign, err = people.CreateProject(tx, team.NewProject{Name: "Two", Grants: grants, Manager: person("")}); err != nil {
			return err
		}
		if member, err = people.CreateMember(tx, manager, person("Ada")); err != nil {
			return err
		}
		if other, err = people.CreateMember(tx, manager, person("Bob")); err != nil {
			return err
		}
		helper, err = people.CreateSubagent(tx, member, team.NewSubagent{Name: "helper"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		who       team.Subject
		of, agent string
		want      id.Agent // Empty if there is none for the caller.
	}{
		{manager, "", "", manager.Agent},
		{manager, string(member.Member), "", member.Agent},
		{manager, string(member.Member), string(helper.Agent), helper.Agent},
		{manager, string(member.Member), string(member.Agent), member.Agent},
		{manager, string(member.Member), string(other.Agent), ""},
		{manager, string(other.Member), string(helper.Agent), ""},
		{manager, string(manager.Member), "", ""},
		{manager, string(foreign.Member), "", ""},
		{manager, "Ada", "", ""},
		{member, "", "", member.Agent},
		{member, "helper", "", helper.Agent},
		{member, string(helper.Agent), "", helper.Agent},
		{member, "manager", "", ""},
		{member, "self", "", ""},
		{member, "human", "", ""},
		{member, string(other.Agent), "", ""},
		{other, "helper", "", ""},
		{other, string(helper.Agent), "", ""},
		{helper, "", "", helper.Agent},
	} {
		var got team.Subject
		err := db.Read(t.Context(), func(tx *store.Tx) (err error) {
			got, err = transcriptQuery{of: x.of, agent: x.agent}.find(tx, x.who)
			return err
		})
		if x.want == "" && !errors.Is(err, problem.NotFound) || x.want != "" && (err != nil || got.Agent != x.want) {
			t.Errorf("%s asks for %q %q: %v %v", x.who.Name, x.of, x.agent, got, err)
		}
	}
}

// disk is a Machine that only has files.
type disk struct {
	link.Files
	files    map[string]int64
	links    map[string]bool
	written  func() // After a file has arrived.
	err      error  // Of the next write, which leaves a part.
	unlisted error  // Of reading a directory.
}

func (d *disk) Stat(_ context.Context, path string) (link.FileInfo, error) {
	size, ok := d.files[path]
	if !ok {
		return link.FileInfo{}, link.ErrNotFound
	}
	return link.FileInfo{Size: size, Mode: fs.FileMode(0600)}, nil
}

func (d *disk) WriteFile(_ context.Context, path string, src io.Reader, _ link.WriteOptions) (link.FileInfo, error) {
	if d.err != nil {
		d.files[path] = 1
		return link.FileInfo{}, d.err
	}
	n, err := io.Copy(io.Discard, src)
	if err != nil {
		return link.FileInfo{}, err
	}
	d.files[path] = n
	if d.written != nil {
		d.written()
	}
	return link.FileInfo{Size: n}, nil
}

func (d *disk) Rename(_ context.Context, from, to string) error {
	d.files[to] = d.files[from]
	delete(d.files, from)
	return nil
}

func (d *disk) Remove(_ context.Context, path string) error { delete(d.files, path); return nil }

func (d *disk) ReadDir(_ context.Context, dir string) (all []link.FileInfo, err error) {
	for file := range d.files {
		if name, ok := strings.CutPrefix(file, dir); ok && !strings.Contains(name, "/") {
			mode := fs.FileMode(0600)
			if d.links[file] {
				mode |= fs.ModeSymlink
			}
			all = append(all, link.FileInfo{Name: name, Mode: mode})
		}
	}
	return all, d.unlisted
}

func (d *disk) names() []string { return slices.Sorted(maps.Keys(d.files)) }

// A file may be larger than an answer. It replaces nothing, and whatever goes wrong
// leaves nothing.
func TestSaveNew(t *testing.T) {
	large := func(dst io.Writer) error {
		for range 17 {
			if _, err := dst.Write(make([]byte, 1<<20)); err != nil {
				return err
			}
		}
		return nil
	}
	if err := large(&limited{}); !errors.Is(err, problem.TooLarge) {
		t.Fatal(err)
	}
	d := &disk{files: map[string]int64{}}
	if n, err := saveNew(t.Context(), d, "~/large.md", large); err != nil || n <= protocol.MaxData || d.files["~/large.md"] != n || len(d.files) != 1 {
		t.Fatal(n, err, d.files)
	}
	if _, err := saveNew(t.Context(), d, "~/large.md", large); !errors.Is(err, problem.Conflict) {
		t.Fatal(err)
	}
	for _, path := range []string{"", "~", "relative", "~/", "/", "~/..", "/a/.", "/a\x00b"} {
		if _, err := saveNew(t.Context(), d, path, large); !errors.Is(err, problem.Invalid) {
			t.Fatal(path, err)
		}
	}
	if _, err := saveNew(t.Context(), d, "/new", func(dst io.Writer) error { dst.Write([]byte("part")); return io.ErrUnexpectedEOF }); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	d.err = link.ErrOffline
	if _, err := saveNew(t.Context(), d, "/new", large); !errors.Is(away(err), problem.Offline) {
		t.Fatal(err)
	}
	d.err, d.written = nil, func() { d.files["/new"] = 3 } // Somebody else was faster.
	if _, err := saveNew(t.Context(), d, "/new", large); !errors.Is(err, problem.Conflict) || d.files["/new"] != 3 {
		t.Fatal(err)
	}
	if got := d.names(); !slices.Equal(got, []string{"/new", "~/large.md"}) {
		t.Fatal("left behind", got)
	}
}

// The next export into a directory removes what a stopped Core has left there. It
// touches no other file, and none that another export is writing.
func TestRemoveStages(t *testing.T) {
	left, link := ".export-"+rand.Text(), ".export-"+rand.Text()
	kept := []string{"/a/" + link, "/a/.export-notes", "/a/export-" + rand.Text(), "/a/" + left + ".md", "/b/" + left}
	d := &disk{files: map[string]int64{"/a/" + left: 1}, links: map[string]bool{"/a/" + link: true}, unlisted: problem.Offline}
	for _, name := range kept {
		d.files[name] = 1
	}
	small := func(dst io.Writer) error { _, err := dst.Write([]byte("text")); return err }
	if _, err := saveNew(t.Context(), d, "/a/one", small); err != nil || d.files["/a/"+left] != 1 {
		t.Fatal("a directory that cannot be listed", err, d.names())
	}
	d.unlisted = nil
	started := false
	d.written = func() {
		if started {
			return
		}
		started = true
		during := len(d.files)
		if _, err := saveNew(t.Context(), d, "/a/three", small); err != nil || len(d.files) != during+1 {
			t.Error("an export during another one", err, d.names())
		}
	}
	if _, err := saveNew(t.Context(), d, "/a/two", small); err != nil {
		t.Fatal(err)
	}
	want := append(kept, "/a/one", "/a/two", "/a/three")
	slices.Sort(want)
	if got := d.names(); !slices.Equal(got, want) {
		t.Fatal(got)
	}
}
