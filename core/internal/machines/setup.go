package machines

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/fault"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/machines/boat"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

type SetupRunner interface {
	RunSetup(context.Context, id.Machine, string, string, time.Duration) (link.Command, error)
	SetupLogs(context.Context, id.Command) (string, error)
}

const defaultSetupTimeout = 30 * time.Minute

// Snapshot the script at reservation. Its version cannot drift while a
// caller is waiting to allocate compute or recovering a lost reply.
func validateSetup(script string, timeoutMS int64) error {
	if strings.ContainsRune(script, 0) || len(script) > 1<<20 || timeoutMS < 0 || timeoutMS > int64((1<<63-1)/time.Millisecond) {
		return problem.Invalid
	}
	return nil
}

// Check existing packages first. Only a managed Boat sandbox gets the
// system package step. Existing service accounts retain their own tools.
const standardTools = `(
    set -e
    packages=()
    for tool in git gh curl python3 jq rg; do
        if ! command -v "$tool" >/dev/null; then
            if [[ "$tool" == rg ]]; then packages+=(ripgrep); else packages+=("$tool"); fi
        fi
    done
    if (( ${#packages[@]} )); then
        root=()
        if (( EUID )); then root=(sudo -n); fi
        "${root[@]}" apt-get -o Acquire::Retries=2 update -qq
        "${root[@]}" env DEBIAN_FRONTEND=noninteractive apt-get install -qqy --no-install-recommends "${packages[@]}"
    fi
    for tool in bash tools show git gh curl python3 jq rg; do
        command -v "$tool" >/dev/null || exit 1
    done
)
status=$?
if (( status )); then exit "$status"; fi
unset status
`

func (s *Service) beginSetup(tx *store.Tx, r *record) error {
	r.State, r.Problem = SettingUp, ""
	r.Setup = SetupStatus{Attempt: r.Setup.Attempt + 1, State: "running"}
	r.setupKey = "setup-" + rand.Text()
	if _, err := tx.Exec(`UPDATE machines SET attempt=?,setup_key=?,setup_command=NULL WHERE id=?`, r.Setup.Attempt, r.setupKey, r.ID); err != nil {
		return err
	}
	return s.save(tx, *r)
}

// BindSetup runs in the commands transaction that claims this attempt.
// A crash can leave a claim with no Host result, never a second dispatch.
func (s *Service) BindSetup(tx *store.Tx, m id.Machine, key string, c id.Command) error {
	result, err := tx.Exec(`UPDATE machines SET setup_command=? WHERE id=? AND setup_key=? AND setup_state='running' AND setup_command IS NULL`, c, m, key)
	if err != nil {
		return err
	}
	if n, _ := result.RowsAffected(); n != 1 {
		// An already attached Machine can run an independent setup command.
		ready, err := s.Ready(tx, m)
		if err != nil {
			return err
		}
		if ready {
			return nil
		}
		return problem.Conflict
	}
	return nil
}

func (s *Service) PendingSetup(tx *store.Tx, c id.Command) (bool, error) {
	var pending bool
	err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM machines WHERE setup_command=? AND setup_state='running')`, c).Scan(&pending)
	return pending, err
}

func (s *Service) runSetup(r record) {
	fault.Point("machines/setup/before-start")
	script := r.script
	if r.token != "" {
		script = standardTools + script
	}
	if strings.TrimSpace(script) == "" {
		script = ":"
	}
	timeout := time.Duration(r.timeoutMS) * time.Millisecond
	if timeout == 0 {
		timeout = defaultSetupTimeout
	}
	if s.handlers.Commands == nil {
		r.Setup.State, r.Setup.Reason = "failed", "dispatch"
		setupFailure(r.ID, "dispatch", problem.Unavailable)
		s.settle(r, "setup")
		return
	}
	cmd, err := s.handlers.Commands.RunSetup(s.life, r.ID, r.setupKey, script, timeout)
	if s.life.Err() != nil {
		return
	}
	if err != nil {
		// A failed observation is not a failed script. If dispatch committed,
		// the next pass must rejoin that command, not authorize a fresh retry.
		current, readErr := s.read(s.life, r.ID)
		if readErr != nil || current.Setup.Command != "" {
			return
		}
	}
	if cmd.Result != nil {
		r.Setup.ExitCode = cmd.Result.ExitCode
	}
	if err == nil && cmd.State == link.Exited && r.Setup.ExitCode != nil && *r.Setup.ExitCode == 0 {
		r.Setup.State = "succeeded"
		s.settle(r, "")
		return
	}
	r.Setup.State = "failed"
	r.Setup.Reason = string(cmd.State)
	if cmd.Result != nil && cmd.Result.StoppedBy != "" {
		r.Setup.Reason = string(cmd.Result.StoppedBy)
	}
	if err != nil {
		r.Setup.Reason = "dispatch"
		setupFailure(r.ID, "dispatch", err)
	} else {
		attrs := []any{"machine", r.ID, "step", "script", "kind", cmd.State}
		if r.Setup.ExitCode != nil {
			attrs = append(attrs, "exit", *r.Setup.ExitCode)
		}
		if cmd.Result != nil {
			if text := boat.Excerpt(string(cmd.Result.Tail)); text != "" {
				attrs = append(attrs, "excerpt", text)
			}
		}
		slog.Warn("Machine setup failed", attrs...)
	}
	s.settle(r, "setup")
}

// RetrySetup is an explicit decision to rerun potentially side-effecting
// code after failure. A stale request may not repeat a later failed attempt.
func (s *Service) RetrySetup(tx *store.Tx, m id.Machine, attempt int, latest bool) error {
	r, err := load(tx, m)
	if err != nil {
		return err
	}
	if r.updating || r.State != SettingUp || r.Setup.State != "failed" || r.Setup.Attempt != attempt {
		return problem.Conflict
	}
	if latest {
		if s.handlers.Setup == nil || r.Project == "" {
			return problem.Invalid
		}
		r.script, err = s.handlers.Setup(tx, m)
		if err != nil {
			return err
		}
		if err := validateSetup(r.script, r.timeoutMS); err != nil {
			return err
		}
	}
	tx.AfterCommit(s.signal)
	return s.beginSetup(tx, &r)
}

func (s *Service) SetupLogs(ctx context.Context, m id.Machine) (string, error) {
	r, err := s.read(ctx, m)
	if err != nil {
		return "", err
	}
	if r.Setup.Command == "" || s.handlers.Commands == nil {
		return "", problem.NotFound
	}
	text, err := s.handlers.Commands.SetupLogs(ctx, r.Setup.Command)
	if errors.Is(err, link.ErrNotFound) || errors.Is(err, problem.NotFound) {
		return "", problem.NotFound.Errorf("The setup output is no longer available.")
	}
	return text, err
}
