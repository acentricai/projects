//go:build darwin || linux

package connection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/acentricai/projects/host/internal/daemon"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/computer"
)

func TestFoldersAndPorts(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dir := filepath.Join(t.TempDir(), "state")
	base, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	realHome := os.Getenv("HOME")
	t.Setenv("HOME", base)
	base = filepath.Join(base, "Acentric")
	c := open(t, ctx, dir)
	id := core(t)
	check(t, c.Allow(ctx, id.Peer(), "core"))
	defer func() { _ = c.Quit(context.Background()) }()
	s := service{c, id.Peer()}
	bin, err := os.Executable()
	check(t, err)
	ports := map[computer.Ref]uint16{}
	for i := range 3 {
		ref := computer.Ref(fmt.Sprint(i))
		path := filepath.Join(base, string(ref))
		state, err := s.Start(ctx, computer.Start{Ref: ref, Folder: string(ref), For: time.Minute})
		check(t, err)
		if !state.CanRemoveFolder || state.Folder != path {
			t.Fatal("new folder not recognized")
		}
		for _, port := range ports {
			if d := int(port) - int(state.Port); d < 10 && d > -10 {
				t.Fatal("overlapping ports")
			}
		}
		ports[ref] = state.Port
		h := client(t, ctx, id, c.members[key(id.Peer().ID, string(ref))])
		want := strconv.Itoa(int(state.Port))
		result, err := h.Bash(ctx, `printf %s "$PORT" > check; printf '%s' "$HOME"`, link.RunOptions{ID: "shell", Wait: 5 * time.Second})
		check(t, err)
		if result.Result == nil || string(result.Result.Tail) != realHome {
			t.Fatal("changed HOME")
		}
		data, err := os.ReadFile(filepath.Join(path, "check"))
		check(t, err)
		if string(data) != want {
			t.Fatal("wrong command port")
		}
		term, err := h.OpenTerminal(ctx, link.TerminalOptions{Command: `printf %s "$PORT"; exec cat`})
		check(t, err)
		buf := make([]byte, len(want))
		_, err = io.ReadFull(term, buf)
		check(t, err)
		if term.Info().Cwd != path || string(buf) != want {
			t.Fatal("wrong terminal defaults")
		}
		term.Close()
		if i == 2 {
			continue
		}
		_, err = h.Exec(ctx, bin, []string{"__serve"}, link.RunOptions{ID: "server", Timeout: time.Minute})
		check(t, err)
		output, err := h.OpenOutput(ctx, "server", link.OutputOptions{Stream: link.Combined, Follow: true})
		check(t, err)
		ready := make([]byte, 5)
		_, err = io.ReadFull(output, ready)
		check(t, err)
		output.Close()
		if string(ready) != "ready" {
			t.Fatal("server failed to start")
		}
	}
	check(t, c.Close())
	c = open(t, ctx, dir)
	s.c = c
	for ref, port := range ports {
		m := c.members[key(id.Peer().ID, string(ref))]
		if m.Port != port {
			t.Fatal("changed port after update")
		}
		h := client(t, ctx, id, m)
		list, err := h.ListPorts(ctx)
		check(t, err)
		if ref == "2" {
			if len(list) != 0 {
				t.Fatal("saw other Hosts' ports")
			}
			continue
		}
		if len(list) != 1 || list[0].Number != port || list[0].Command != "server" {
			t.Fatal("wrong port ownership")
		}
		want := strconv.Itoa(int(port))
		req, err := http.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:"+want, nil)
		check(t, err)
		r, err := http.DefaultClient.Do(req)
		check(t, err)
		body, err := io.ReadAll(r.Body)
		r.Body.Close()
		check(t, err)
		if string(body) != want {
			t.Fatal("wrong server after update")
		}
	}
	for ref := range ports {
		check(t, s.Remove(ctx, ref))
		if _, err := os.Stat(filepath.Join(base, string(ref))); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("owned folder left behind")
		}
	}
}

func TestNeverOwnHome(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	t.Setenv("HOME", filepath.Join(base, "home"))
	for _, raw := range []string{"", "~", "~/"} {
		path, err := folderPath(raw)
		check(t, err)
		owner, err := createFolder(path, raw)
		check(t, err)
		if path != os.Getenv("HOME") || owner != nil {
			t.Fatal("claimed home directory")
		}
	}
}

func TestKeepFolder(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	c := open(t, ctx, filepath.Join(t.TempDir(), "state"))
	id := core(t)
	check(t, c.Allow(ctx, id.Peer(), "core"))
	s := service{c, id.Peer()}
	for _, mode := range []string{"existing", "absolute", "legacy", "alias", "inside", "outbound", "shared", "replaced", "moved"} {
		t.Run(mode, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			check(t, err)
			t.Setenv("HOME", base)
			base = filepath.Join(base, "Acentric")
			check(t, os.Mkdir(base, 0700))
			path := filepath.Join(base, "work")
			aside := filepath.Join(base, "aside")
			if mode == "existing" {
				check(t, os.Mkdir(path, 0700))
			}
			name := "work"
			if mode == "absolute" {
				name = path
			}
			_, err = s.Start(ctx, computer.Start{Ref: "a", Folder: name})
			check(t, err)
			switch mode {
			case "legacy":
				// Older records have an ownership mark but do not say
				// whether the person supplied an absolute path. Keep it.
				m := c.members[key(id.Peer().ID, "a")]
				if m.Owner == nil {
					t.Fatal("expected an ownership mark")
				}
				m.Name = ""
			case "moved", "replaced":
				check(t, os.Rename(path, aside))
				if mode == "replaced" {
					check(t, os.Mkdir(path, 0700))
				} else {
					check(t, os.Symlink(aside, path))
				}
			case "alias", "inside", "outbound", "shared":
				other := path
				if mode == "alias" {
					check(t, os.Symlink(path, aside))
					other = aside
				}
				if mode == "outbound" {
					other = filepath.Join(path, "shortcut")
					check(t, os.Mkdir(aside, 0700))
					check(t, os.Symlink(aside, other))
				}
				if mode == "inside" {
					other = filepath.Join(path, "nested")
				}
				_, err = s.Start(ctx, computer.Start{Ref: "b", Folder: other})
				check(t, err)
				defer func() { check(t, s.Remove(ctx, "b")) }()
			}
			view, err := s.State(ctx, "a")
			check(t, err)
			if view.CanRemoveFolder {
				t.Fatal("unsafe deletion offered")
			}
			check(t, s.Remove(ctx, "a"))
			_, err = os.Stat(path)
			check(t, err)
		})
	}
}

func TestLease(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dir := filepath.Join(t.TempDir(), "state")
	c := open(t, ctx, dir)
	id := core(t)
	check(t, c.Allow(ctx, id.Peer(), "core"))
	arg := computer.Start{Ref: "a", Folder: t.TempDir(), For: time.Hour}
	s := service{c, id.Peer()}
	_, err := s.Start(ctx, arg)
	check(t, err)
	m := c.members[key(id.Peer().ID, "a")]
	initial := m.Until
	arg.For = time.Minute
	_, err = s.Start(ctx, arg)
	check(t, err)
	if !m.Until.Before(initial) {
		t.Fatal("renewal did not shorten a lease")
	}
	h := client(t, ctx, id, m)
	_, err = h.Bash(ctx, "exec sleep 60", link.RunOptions{ID: "work"})
	check(t, err)
	// A Host update must not lose the inherited activity lock.
	check(t, c.Close())
	c = open(t, ctx, dir)
	m = c.members[key(id.Peer().ID, "a")]
	h = client(t, ctx, id, m)
	expireNow := func() {
		c.mu.Lock()
		m.timer.Stop()
		m.Until = time.Now().Add(-time.Minute)
		c.mu.Unlock()
		c.expire(m)
	}
	child := m.child
	expireNow()
	if _, err = h.WaitCommand(ctx, "work", 0); err != nil {
		t.Fatal("expired during command", err)
	}
	term, err := h.OpenTerminal(ctx, link.TerminalOptions{Command: "exec cat"})
	check(t, err)
	defer term.Close()
	check(t, h.StopCommand(ctx, "work"))
	done, err := h.WaitCommand(ctx, "work", 8*time.Second)
	check(t, err)
	if done.State != link.Stopped {
		t.Fatal("command still running")
	}
	expireNow()
	check(t, h.CloseTerminal(ctx, term.Info().ID))
	select {
	case <-child.done:
	case <-ctx.Done():
		t.Fatal("idle Host never expired")
	}
	s.c = c
	st, err := s.State(ctx, arg.Ref)
	check(t, err)
	if st.Running {
		t.Fatal("expired Host still running")
	}
	check(t, c.setAwake(true))
	check(t, c.Close())
	c = open(t, ctx, dir)
	if !c.awake || c.release != nil {
		t.Fatal("wake preference lost or active while idle")
	}
	check(t, c.setAwake(false))
}

func TestOlderConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	dir := filepath.Join(t.TempDir(), "state")
	c := open(t, ctx, dir)
	id := core(t)
	check(t, c.Allow(ctx, id.Peer(), "core"))
	m := start(t, ctx, c, id, "a")
	check(t, c.Close())
	// Before folders and ranges, an existing Host started in the home directory.
	old, err := daemon.OpenEmbedded(m.dir)
	check(t, err)
	opts := link.RunOptions{ID: "before", Wait: 5 * time.Second}
	before, err := old.Bash(ctx, "true", opts)
	check(t, old.Close())
	check(t, err)
	data, err := json.Marshal(map[string]any{"core": m.Core, "ref": m.Ref, "host": m.Host, "running": true})
	check(t, err)
	check(t, os.WriteFile(filepath.Join(m.dir, record), data, 0600))
	c = open(t, ctx, dir)
	migrated := start(t, ctx, c, id, "a")
	if migrated.Port == 0 || migrated.Folder != os.Getenv("HOME") || migrated.Owner != nil || migrated.Host.ID != m.Host.ID {
		t.Fatal("wrong migration")
	}
	h := client(t, ctx, id, migrated)
	after, err := h.Bash(ctx, "true", opts)
	check(t, err)
	if !after.StartedAt.Equal(before.StartedAt) {
		t.Fatal("repeated a command after update")
	}
}
