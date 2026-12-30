package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"io"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/loop"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/core/internal/team"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/protocol"
)

const (
	transcriptArgs = "[--last N] [--after POSITION] [--format markdown|jsonl] [--output NEW_FILE]"
	transcriptHelp = "Read entries in chronological order. Use --last N for the newest N entries, --after POSITION for entries after a transcript position, or both. Defaults to all entries in Markdown. For large exports use --output with a new absolute or ~/ path on your Machine."
)

// RegisterTranscripts lets agents read their own conversation and those of the
// agents below them.
func RegisterTranscripts(r *Registry, c Callers, l *loop.Service) error {
	for _, cmd := range []struct {
		path, args, summary, details string
		role                         team.Role // Empty is everybody.
	}{
		{"transcript", "", "Read your own transcript.", "", ""},
		{"member transcript", "ID [--agent AGENT_ID] ", "Read the transcript of a member.", " Use --agent for a subagent of the member.", team.Manager},
		{"subagent transcript", "NAME|ID ", "Read the transcript of a subagent.", "", team.Member},
	} {
		permitted := func(who team.Subject) bool { return cmd.role == "" || who.Role == cmd.role }
		err := r.Register(Command{
			Path: cmd.path, Args: cmd.args + transcriptArgs, Summary: cmd.summary, Details: transcriptHelp + cmd.details,
			Allowed: func(ctx context.Context, h id.Host) bool {
				who, err := c.Lookup(ctx, h)
				return err == nil && permitted(who)
			},
			Run: func(ctx context.Context, call Call) (protocol.Result, error) {
				q, ok := parseTranscript(call.Args, cmd.role)
				if !ok {
					return transcriptFailure(problem.Invalid), nil
				}
				var who, target team.Subject
				err := c.DB.Read(ctx, func(tx *store.Tx) (err error) {
					if who, err = c.Resolve(tx, call.Host, Invocation(ctx)); err != nil {
						return err
					}
					if !permitted(who) {
						return problem.Denied
					}
					target, err = q.find(tx, who)
					return err
				})
				if err != nil {
					return transcriptFailure(err), nil
				}
				write := func(dst io.Writer) error { return l.Export(ctx, target.Agent, q.window, q.last, q.format, dst) }
				if q.output == "" {
					var out limited
					if err := write(&out); err != nil {
						return transcriptFailure(err), nil
					}
					return protocol.Result{Stdout: out.Bytes()}, nil
				}
				// The Machine of the caller. That of the target can stay asleep.
				lease, err := c.Machines.AcquireReady(ctx, who.Machine)
				if err != nil {
					return transcriptFailure(away(err)), nil
				}
				defer lease.Release()
				n, err := saveNew(ctx, lease.Machine, q.output, write)
				if err != nil {
					return transcriptFailure(away(err)), nil
				}
				return jsonResult(map[string]any{"path": q.output, "bytes": n})
			},
		})
		if err != nil {
			return err
		}
	}
	return nil
}

type transcriptQuery struct {
	of, agent string // The member or subagent, and a subagent of that member.
	window    loop.Window
	last      int
	format    loop.Format
	output    string
}

// parseTranscript expects a name first if the command is for one role only.
func parseTranscript(args []string, role team.Role) (q transcriptQuery, ok bool) {
	if role != "" {
		if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
			return q, false
		}
		q.of, args = args[0], args[1:]
	}
	f := flag.NewFlagSet("transcript", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.IntVar(&q.last, "last", 0, "")
	f.Int64Var(&q.window.After, "after", 0, "")
	format := f.String("format", string(loop.Markdown), "")
	f.StringVar(&q.output, "output", "", "")
	if role == team.Manager {
		f.StringVar(&q.agent, "agent", "", "")
	}
	if f.Parse(args) != nil || f.NArg() != 0 {
		return q, false
	}
	ok = true
	f.Visit(func(arg *flag.Flag) {
		if arg.Value.String() == "" || arg.Name == "last" && q.last < 1 {
			ok = false
		}
	})
	q.format = loop.Format(*format)
	return q, ok && q.window.After >= 0 && (q.format == loop.Markdown || q.format == loop.JSONL)
}

func (q transcriptQuery) find(tx *store.Tx, who team.Subject) (team.Subject, error) {
	var target team.Subject
	var err error
	switch who.Role {
	case team.Manager:
		if q.of == "" {
			return who, nil
		}
		if target, err = team.Primary(tx, who.Project, id.Member(q.of)); err != nil || q.agent == "" {
			break
		}
		member := target.Member
		if target, err = team.Find(tx, id.Agent(q.agent)); err == nil && target.Member != member {
			err = problem.NotFound
		}
	case team.Member:
		if q.of == "" {
			return who, nil
		}
		var to team.Recipient
		to, err = team.Route(tx, who, q.of)
		if target = to.Subject; err == nil && target.Parent != who.Agent {
			err = problem.NotFound
		}
	default:
		return who, nil
	}
	if err == nil && target.Role == team.Manager {
		err = problem.NotFound
	}
	return target, err
}

func transcriptFailure(err error) protocol.Result {
	text := "The export failed. Check the output path before retrying."
	switch {
	case errors.Is(err, problem.Invalid), errors.Is(err, link.ErrInvalid):
		text = "Invalid arguments. Check tools help."
	case errors.Is(err, problem.TooLarge):
		text = "Transcript too large to print. Use --last or --output."
	case errors.Is(err, problem.Conflict):
		text = "The output file exists already. Choose a new path."
	case errors.Is(err, problem.Denied), errors.Is(err, problem.NotFound):
		text = "Unknown or unavailable agent."
	case errors.Is(err, link.ErrNotFound), errors.Is(err, link.ErrDenied):
		text = "The output directory does not exist or cannot be written."
	case errors.Is(err, problem.Offline), errors.Is(err, problem.Unavailable):
		text = "Your Machine is unavailable. Check the output path before retrying."
	}
	return protocol.Result{ExitCode: 1, Stderr: []byte("tools: " + text + "\n")}
}

// limited refuses what does not fit in one answer.
type limited struct{ bytes.Buffer }

func (b *limited) Write(p []byte) (int, error) {
	if b.Len()+len(p) > protocol.MaxData {
		return 0, problem.TooLarge
	}
	return b.Buffer.Write(p)
}

func (b *limited) WriteString(s string) (int, error) { return b.Write([]byte(s)) }

// away translates what can be tried again later into words that every module knows.
func away(err error) error {
	switch {
	case errors.Is(err, link.ErrOffline):
		return errors.Join(problem.Offline, err)
	case errors.Is(err, link.ErrUnavailable):
		return errors.Join(problem.Unavailable, err)
	}
	return err
}

// upload streams what write writes into a file. The file is not complete unless
// this returns without an error.
func upload(ctx context.Context, m link.Files, name string, opts link.WriteOptions, write func(io.Writer) error) (link.FileInfo, error) {
	r, w := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := write(w)
		w.CloseWithError(err)
		done <- err
	}()
	info, err := m.WriteFile(ctx, name, r, opts)
	r.Close() // Ends write if the Machine gave up.
	return info, errors.Join(<-done, err)
}

func discard(ctx context.Context, m link.Files, name string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = m.Remove(ctx, name)
}

// stages has the names of the unfinished files that exports of this Core write now.
// A Host works for one Core only, so all others are left from one that has stopped.
var stages sync.Map

var stageName = regexp.MustCompile(`^\.export-[A-Z2-7]{26}$`)

// removeStages deletes the unfinished files in a directory that nobody writes any
// more. If it cannot, the next export tries again.
func removeStages(ctx context.Context, m link.Files, dir string) {
	files, err := m.ReadDir(ctx, dir)
	if err != nil {
		return
	}
	for _, f := range files {
		if _, busy := stages.Load(f.Name); !busy && f.Mode.IsRegular() && stageName.MatchString(f.Name) {
			discard(ctx, m, dir+f.Name)
		}
	}
}

// saveNew writes a file that does not exist yet. It appears under its name only
// once it is complete.
func saveNew(ctx context.Context, m link.Files, dest string, write func(io.Writer) error) (int64, error) {
	dir, name := path.Split(dest)
	if link.ValidatePath(dest) != nil || dir == "" || slices.Contains([]string{"", ".", ".."}, name) {
		return 0, problem.Invalid
	}
	vacant := func() error {
		_, err := m.Stat(ctx, dest)
		if errors.Is(err, link.ErrNotFound) {
			return nil
		}
		if err == nil {
			err = problem.Conflict
		}
		return err
	}
	if err := vacant(); err != nil {
		return 0, err
	}
	stage := ".export-" + rand.Text()
	stages.Store(stage, true)
	defer stages.Delete(stage)
	removeStages(ctx, m, dir)
	stage = dir + stage
	defer discard(ctx, m, stage)
	info, err := upload(ctx, m, stage, link.WriteOptions{}, write)
	if err != nil {
		return 0, err
	}
	fault.Point("tools/transcript/after-write")
	if err := vacant(); err != nil {
		return 0, err
	}
	return info.Size, m.Rename(ctx, stage, dest)
}

// A Host gives a new file the permissions that its umask leaves. So a script makes
// the empty file first, for the user only. It also removes what a stopped Core has
// left. The transcript itself never gets near a shell.
const stageArchive = `set -eu
umask 077
cd "$HOME"
for dir in .agent .agent/transcripts; do
  test ! -L "$dir"
  mkdir -p "$dir"
done
cd .agent/transcripts
rm -f ".$AGENT-"*
set -C
: > "$STAGE"
`

// SaveTranscript implements loop.Tools.
func (n *Native) SaveTranscript(ctx context.Context, who team.Subject, write func(io.Writer) error) error {
	lease, err := n.Machines.AcquireReady(ctx, who.Machine)
	if err != nil {
		return away(err)
	}
	defer lease.Release()
	return away(saveArchive(ctx, lease.Machine, who.Agent, write))
}

func saveArchive(ctx context.Context, m link.Machine, a id.Agent, write func(io.Writer) error) error {
	dest := loop.ArchivePath(a)
	name := "." + string(a) + "-" + rand.Text()
	cmd, err := m.Bash(ctx, stageArchive, link.RunOptions{ID: link.CommandID("archive-" + rand.Text()), Timeout: 30 * time.Second, Wait: 35 * time.Second,
		Env: map[string]string{"AGENT": string(a), "STAGE": name}})
	if err != nil {
		return err
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = m.ForgetCommand(ctx, cmd.ID)
	}()
	if cmd.Result == nil {
		return problem.Unavailable
	}
	if code := cmd.Result.ExitCode; code == nil || *code != 0 {
		return errors.New("the transcript directory cannot be used")
	}
	stage := path.Dir(dest) + "/" + name
	defer discard(ctx, m, stage)
	fault.Point("tools/archive/after-stage")
	info, err := m.Stat(ctx, stage)
	if err != nil {
		return err
	}
	if !info.Mode.IsRegular() || info.Mode.Perm()&0077 != 0 || info.Size != 0 {
		return errors.New("the new transcript file is not private")
	}
	if _, err := upload(ctx, m, stage, link.WriteOptions{Unchanged: &info}, write); err != nil {
		return err
	}
	fault.Point("tools/archive/after-write")
	if err := m.Rename(ctx, stage, dest); err != nil {
		return err
	}
	fault.Point("tools/archive/after-rename")
	return nil
}
