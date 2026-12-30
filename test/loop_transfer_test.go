package test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/acentricai/projects/core/api"
)

// newHome gives the Host a home directory of its own, so that no test writes into
// that of the developer.
func (l *lab) newHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(l.dir, "home")
	check(t, os.Mkdir(home, 0755))
	l.shell = filepath.Join(l.dir, "shell")
	check(t, os.WriteFile(l.shell, fmt.Appendf(nil, "#!/bin/sh\nexport HOME=%s\nexec /bin/sh -c \"$2\"\n", home), 0700))
	return home
}

// archives lists the files with conversations on the Host, without unfinished ones.
func archives(t *testing.T, home string) (whole, unfinished []string) {
	t.Helper()
	all, err := os.ReadDir(filepath.Join(home, ".agent", "transcripts"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	check(t, err)
	for _, f := range all {
		if path := filepath.Join(home, ".agent", "transcripts", f.Name()); strings.HasPrefix(f.Name(), ".") {
			unfinished = append(unfinished, path)
		} else {
			whole = append(whole, path)
		}
	}
	return whole, unfinished
}

func (l *lab) archive(t *testing.T, home, want string) string {
	t.Helper()
	var text string
	eventually(t, func() error {
		whole, _ := archives(t, home)
		if len(whole) != 1 {
			return fmt.Errorf("%d archives", len(whole))
		}
		data, err := os.ReadFile(whole[0])
		if text = string(data); err == nil && !strings.Contains(text, want) {
			err = fmt.Errorf("the archive has no %q", want)
		}
		return err
	})
	return text
}

const compacting = `[{"when":"first","steps":[{"finish":"first answer"}]},
 {"when":"second","steps":[{"say":"before the summary"},{"compact":true},{"finish":"after the summary"}]}]`

// Core dies at each step of writing the file. Before the last one there is the file
// from before, or none. Afterwards it is whole, and nothing else is left.
func TestArchiveCrash(t *testing.T) {
	for _, point := range []string{"tools/archive/after-stage", "tools/archive/after-write", "tools/archive/after-rename", "loop/archive/after-save"} {
		t.Run(filepath.Base(point), func(t *testing.T) {
			t.Parallel()
			l := newLab(t)
			home := l.newHome(t)
			l.script(t, compacting)
			path := l.create(t, l.attach(t, l.install(t)))
			l.send(t, path, "one", "first")
			l.waitFor(t, path, "committed", "first answer")
			l.crash(t)
			l.script(t, compacting, "-stop-at", point)
			l.waitForHost(t)
			_ = l.request(t, "POST", path+"/messages", "two", api.SendMessage{Content: "second"}, nil)
			l.stopped(t)
			published := strings.HasSuffix(point, "after-rename") || strings.HasSuffix(point, "after-save")
			whole, unfinished := archives(t, home)
			if (len(whole) == 1) != published || (len(unfinished) == 1) == published {
				t.Fatal(whole, unfinished)
			}
			for _, file := range unfinished {
				info, err := os.Lstat(file)
				check(t, err)
				if info.Mode().Perm() != 0600 {
					t.Fatal("others can read an unfinished file", info.Mode())
				}
			}
			l.script(t, compacting)
			text := l.archive(t, home, "before the summary")
			if !strings.Contains(text, "first answer") || strings.Contains(text, "after the summary") || strings.Count(text, "**Compaction**") != 1 {
				t.Fatal(text)
			}
			eventually(t, func() error {
				if _, left := archives(t, home); len(left) != 0 {
					return fmt.Errorf("left behind: %v", left)
				}
				return nil
			})
			whole, _ = archives(t, home)
			info, err := os.Lstat(whole[0])
			check(t, err)
			if info.Mode() != 0600 {
				t.Fatal("others can read the archive", info.Mode())
			}
		})
	}
}

// A link that somebody has put in the way is never followed.
func TestArchiveSymlink(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	home := l.newHome(t)
	elsewhere := filepath.Join(l.dir, "elsewhere")
	check(t, errors.Join(os.Mkdir(elsewhere, 0755), os.Symlink(elsewhere, filepath.Join(home, ".agent"))))
	l.script(t, compacting)
	path := l.create(t, l.attach(t, l.install(t)))
	l.send(t, path, "one", "second")
	l.waitFor(t, path, "committed", "after the summary")
	l.crash(t)
	check(t, errors.Join(os.Remove(filepath.Join(home, ".agent")), os.Mkdir(filepath.Join(home, ".agent"), 0755)))
	l.script(t, compacting)
	l.archive(t, home, "before the summary")
	if files, err := os.ReadDir(elsewhere); err != nil || len(files) != 0 {
		t.Fatal(files, err)
	}
}

// An agent reads its own conversation in Bash, also into a new file. A file that
// exists stays, and so does everything if Core dies in between.
func TestTranscriptCommand(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.newHome(t)
	check(t, os.WriteFile(filepath.Join(l.dir, "look.sh"), []byte(`set -e
tools transcript --last 1 | grep -q look.sh
tools transcript --format jsonl --last 100 > all.jsonl
tools transcript --output "$PWD/own.md" > receipt
cp own.md first.md
for bad in "--last 0" "--last x" "--after -1" "--format raw" "--agent ag-x" "--output relative.md" "--output /nowhere/at/all.md" "--output $PWD/own.md" extra; do
  if tools transcript $bad 2>>refused.log; then echo "accepted $bad"; exit 3; fi
done
if tools member transcript mb-x 2>>refused.log; then exit 4; fi
if tools subagent transcript helper 2>>refused.log; then exit 5; fi
cmp own.md first.md
if ls -A | grep '^.export-'; then exit 6; fi
echo all-good`), 0600))
	scenes := fmt.Sprintf(`[{"when":"look","steps":[{"calls":[{"id":"look","name":"bash","arguments":{"cwd":%q,"wait":15,"timeout":20,"command":"sh look.sh"}}]},{"finish":"looked"}]}]`, l.dir)
	l.script(t, scenes)
	path := l.create(t, l.attach(t, l.install(t)))
	l.send(t, path, "one", "look")
	l.waitFor(t, path, "committed", "looked")
	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(l.dir, name))
		check(t, err)
		return string(data)
	}
	l.waitFor(t, path, "committed", "all-good")
	own, all := read("own.md"), read("all.jsonl")
	if !strings.HasPrefix(own, "## Input · message · human · ") || !strings.Contains(own, "## Tool call · bash · look") || strings.Count(all, "\n") != 2 || !strings.Contains(all, `"outcome":"active"`) {
		t.Fatal(own, all)
	}
	if receipt := read("receipt"); !strings.Contains(receipt, fmt.Sprintf(`"bytes":%d`, len(own))) || !strings.Contains(receipt, "/own.md") {
		t.Fatal(receipt)
	}
}

// Core dies when the whole export is on the Machine, but not under its name yet.
func TestTranscriptCommandCrash(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.newHome(t)
	scenes := fmt.Sprintf(`[{"when":"look","steps":[{"calls":[{"id":"look","name":"bash","arguments":{"cwd":%q,"wait":15,"timeout":20,"command":"tools transcript --output \"$PWD/own.md\""}}]},{"finish":"looked"}]}]`, l.dir)
	l.script(t, scenes, "-stop-at", "tools/transcript/after-write")
	path := l.create(t, l.attach(t, l.install(t)))
	_ = l.request(t, "POST", path+"/messages", "one", api.SendMessage{Content: "look"}, nil)
	l.stopped(t)
	if _, err := os.Lstat(filepath.Join(l.dir, "own.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a file from an export that did not finish", err)
	}
	if left, err := filepath.Glob(filepath.Join(l.dir, ".export-*")); err != nil || len(left) != 1 {
		t.Fatal("the stop came at another place", left, err)
	}
}
