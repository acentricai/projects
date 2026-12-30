package test

import (
	"database/sql"
	"encoding/json"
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

// Core dies when the whole export is on the Machine, but not under its name yet. The
// next export into the directory removes what is left.
func TestTranscriptCommandCrash(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.newHome(t)
	scenes := fmt.Sprintf(`[{"when":"look","steps":[{"calls":[{"id":"look","name":"bash","arguments":{"cwd":%q,"wait":15,"timeout":20,"command":"tools transcript --output \"$PWD/own.md\""}}]},{"finish":"looked"}]}]`, l.dir)
	l.script(t, scenes, "-stop-at", "tools/transcript/after-write")
	path := l.create(t, l.attach(t, l.install(t)))
	_ = l.request(t, "POST", path+"/messages", "one", api.SendMessage{Content: "look"}, nil)
	l.stopped(t)
	unfinished := func() []string {
		left, err := filepath.Glob(filepath.Join(l.dir, ".export-*"))
		check(t, err)
		return left
	}
	if _, err := os.Lstat(filepath.Join(l.dir, "own.md")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a file from an export that did not finish", err)
	}
	if left := unfinished(); len(left) != 1 {
		t.Fatal("the stop came at another place", left)
	}
	l.script(t, scenes)
	l.waitForHost(t)
	l.send(t, path, "two", "look again")
	eventually(t, func() error { _, err := os.Lstat(filepath.Join(l.dir, "own.md")); return err })
	if left := unfinished(); len(left) != 0 {
		t.Fatal("left behind", left)
	}
}

// addMember gives a Machine to a new member. Core must be stopped. A member that is
// created in the usual way gets a sandbox, and there are none here.
func (l *lab) addMember(t *testing.T, project string, m api.AttachedMachine, cwd string) (path string) {
	t.Helper()
	account, err := os.ReadFile(filepath.Join(l.dir, "scripted", "account-id"))
	check(t, err)
	db, err := sql.Open("sqlite", filepath.Join(l.dir, "core.db"))
	check(t, err)
	defer db.Close()
	letters := strings.TrimPrefix(string(m.ID), "m-") // As good as any.
	member, agent := "mb-"+letters, "ag-"+letters
	_, err = db.Exec(`INSERT INTO members(id, project, role, name, creator, machine, account, created) VALUES(?, ?, 'member', 'Ada', 'manager', ?, ?, 1)`, member, project, m.ID, string(account))
	check(t, err)
	_, err = db.Exec(`INSERT INTO agents(id, member, model, reasoning, persistent, instructions, cwd, created) VALUES(?, ?, 'scripted', '', 0, '', ?, 1)`, agent, member, cwd)
	check(t, err)
	return "/projects/" + project + "/members/" + member
}

// A member reads its subagent. The Manager reads both on its own Machine, also when
// theirs is away. Nobody reads anybody else.
func TestTranscriptOfOthers(t *testing.T) {
	t.Parallel()
	l := newLab(t)
	l.newHome(t)
	other := &lab{dir: filepath.Join(l.dir, "b"), address: l.address, operator: l.operator} // The same Core.
	check(t, os.Mkdir(other.dir, 0755))
	other.newHome(t)
	write := func(dir, name, text string) {
		check(t, os.WriteFile(filepath.Join(dir, name), []byte("set -e\n"+text+"\necho passed "+name), 0600))
	}
	call := func(when, dir, name string) string {
		return fmt.Sprintf(`{"when":%q,"steps":[{"calls":[{"id":%q,"name":"bash","arguments":{"cwd":%q,"wait":15,"timeout":20,"command":"sh %s"}}]},{"finish":"ended"}]}`, when, name, dir, name)
	}
	scenes := "[" + strings.Join([]string{`{"when":"scout-input","steps":[{"finish":"scout-answer"}]}`,
		call("ask-scout", other.dir, "ask.sh"), call("read-scout", other.dir, "read.sh"), call("read-both", l.dir, "both.sh")}, ",") + "]"
	l.script(t, scenes)
	manager := l.create(t, l.attach(t, l.install(t)))
	project, _, _ := strings.Cut(strings.TrimPrefix(manager, "/projects/"), "/")
	machine := l.attach(t, other.install(t))
	l.crash(t)
	member := l.addMember(t, project, machine, other.dir)
	id := filepath.Base(member)
	l.script(t, scenes)
	l.waitForHost(t)

	read := func(dir, name string) string {
		data, err := os.ReadFile(filepath.Join(dir, name))
		check(t, err)
		return string(data)
	}
	write(other.dir, "ask.sh", `tools subagent create --name Scout --message scout-input > scout.json`)
	l.send(t, member, "one", "ask-scout")
	l.waitFor(t, member, "committed", "passed ask.sh")
	var created struct{ ID string }
	check(t, json.Unmarshal([]byte(read(other.dir, "scout.json")), &created))
	scout := created.ID
	eventually(t, func() error {
		var all []api.Entry
		if err := l.request(t, "GET", member+"/transcript?agent="+scout, "", nil, &all); err != nil {
			return err
		}
		if len(all) < 2 || all[len(all)-1].Outcome != "committed" {
			return fmt.Errorf("the subagent has not answered: %d entries", len(all))
		}
		return nil
	})
	write(other.dir, "read.sh", fmt.Sprintf(`tools subagent transcript Scout > name.md
tools subagent transcript %[1]s --output "$PWD/id.md"
for bad in "member transcript %[2]s" "transcript --agent %[1]s" "subagent transcript %[2]s" "subagent transcript manager" "subagent transcript Nobody"; do
  if tools $bad 2>>refused.log; then echo "accepted $bad"; exit 3; fi
done`, scout, id))
	l.send(t, member, "two", "read-scout")
	l.waitFor(t, member, "committed", "passed read.sh")

	check(t, other.host.Process.Kill())
	_ = other.host.Wait()
	write(l.dir, "both.sh", fmt.Sprintf(`tools member transcript %[2]s --output "$PWD/member.md"
tools member transcript %[2]s --agent %[1]s > scout.md
for bad in "subagent transcript Scout" "member transcript Ada" "member transcript %[1]s" "member transcript %[3]s" "member transcript %[2]s --agent ag-nobody" "member transcript"; do
  if tools $bad 2>>refused.log; then echo "accepted $bad"; exit 3; fi
done`, scout, id, filepath.Base(manager)))
	l.send(t, manager, "three", "read-both")
	l.waitFor(t, manager, "committed", "passed both.sh")

	want := read(other.dir, "name.md")
	if !strings.Contains(want, "scout-input") || !strings.Contains(want, "scout-answer") || strings.Contains(want, "ask-scout") {
		t.Fatal(want)
	}
	if read(other.dir, "id.md") != want || read(l.dir, "scout.md") != want {
		t.Fatal("the same transcript differs")
	}
	if text := read(l.dir, "member.md"); !strings.Contains(text, "ask-scout") || !strings.Contains(text, "read-scout") || strings.Contains(text, "read-both") {
		t.Fatal(text)
	}
	if whole, _ := archives(t, filepath.Join(other.dir, "home")); len(whole) != 0 {
		t.Fatal("an export wrote an archive", whole)
	}
}
