// Package bash implements the native, model-facing Bash tool on top of
// Commands. The agent's Machine and invocation identity come from Core.
package bash

import (
	"context"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/commands"
	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/store"
	"github.com/acentricai/projects/internal/link"
)

const Name = "bash"
const Description = `Execute a Bash script on your Machine. Each call runs in a fresh, non-interactive shell. Files and running processes persist between calls.

Use tools --help to discover additional capabilities. Run show FILE ... to include local PNG, JPEG or WebP images in this Bash result.

Commands that outlast the wait continue in the background. The result includes a command reference and the log path when available. You automatically receive the final result when the command finishes. Use ordinary shell commands to inspect logs and manage processes. Verify a PID or process group before signaling it.`
const InputSchema = `{
  "type": "object",
  "properties": {
    "command": {"type":"string","minLength":1,"description":"Bash script to execute."},
    "cwd": {"type":"string","description":"Working directory, relative to your workspace or starting with / or ~/."},
    "wait": {"type":"number","minimum":0,"description":"Seconds to wait after launch, default 10. Zero immediately backgrounds the command."},
    "timeout": {"type":"number","minimum":0,"description":"Maximum runtime in seconds, default 1800. Zero disables the runtime limit."}
  },
  "required": ["command"],
  "additionalProperties": false
}`

type Scope struct {
	Machine id.Machine
	Agent   id.Agent
	Cwd     string
	Run     id.Run
}

type Service struct{ jobs *commands.Service }

func New(jobs *commands.Service) *Service { return &Service{jobs: jobs} }

type arguments struct {
	Command string   `json:"command"`
	Cwd     string   `json:"cwd"`
	Wait    *float64 `json:"wait"`
	Timeout *float64 `json:"timeout"`
}

func duration(seconds *float64, fallback time.Duration) (time.Duration, bool) {
	if seconds == nil {
		return fallback, true
	}
	if *seconds < 0 || *seconds > float64(math.MaxInt64/int64(time.Second)) {
		return 0, false
	}
	// A positive sub-millisecond timeout must never become unlimited.
	return time.Duration(math.Ceil(*seconds*1000)) * time.Millisecond, true
}

func parse(scope Scope, call string, raw []byte) (commands.Spec, time.Duration, error) {
	var a arguments
	var q commands.Spec
	if json.Unmarshal(raw, &a, json.RejectUnknownMembers(true)) != nil ||
		scope.Machine == "" || scope.Agent == "" || call == "" || scope.Run == "" || strings.TrimSpace(a.Command) == "" || !utf8.ValidString(string(scope.Agent)) || !utf8.ValidString(call) {
		return q, 0, link.ErrInvalid
	}
	wait, ok := duration(a.Wait, 10*time.Second)
	timeout, valid := duration(a.Timeout, 30*time.Minute)
	if !ok || !valid {
		return q, 0, link.ErrInvalid
	}
	cwd := a.Cwd
	if cwd == "" {
		cwd = scope.Cwd
	} else if cwd != "~" && !strings.HasPrefix(cwd, "~/") && !strings.HasPrefix(cwd, "/") {
		base := scope.Cwd
		if base == "" {
			base = "~"
		}
		cwd = strings.TrimSuffix(base, "/") + "/" + cwd
	}
	// The same provider call ID can occur in several sessions. The runtime
	// supplies a stable run-qualified call key for each invocation.
	q = commands.Spec{Kind: commands.AgentBash, Agent: scope.Agent, Machine: scope.Machine, Key: CommandKey(scope, call), Script: a.Command, Cwd: cwd, Timeout: timeout}
	return q, wait, nil
}

// CommandKey permits a read-only lookup after losing a callback.
func CommandKey(scope Scope, call string) string {
	key, _ := json.Marshal([]string{string(scope.Machine), string(scope.Agent), string(scope.Run), call})
	return fmt.Sprintf("bash-%x", sha256.Sum256(key))
}

// Invoke waits only for this caller. Cancel ctx to steer the model. Once
// dispatch is durable, cancellation releases the wait without issuing Stop.
func (s *Service) Invoke(ctx context.Context, scope Scope, call string, raw []byte, claim func(*store.Tx) error) (commands.Receipt, error) {
	q, wait, err := parse(scope, call, raw)
	if err != nil {
		return commands.Receipt{}, err
	}
	// The Host launches Bash as a new process group leader. Its private
	// result directory is available during foreground execution too.
	q.Script = `printf '%s\n' "$$" > "$REMOTE_MACHINE_FILES_DIR/bash.pid"
` + q.Script
	st, err := s.jobs.Start(ctx, q, claim)
	if st.ID == "" {
		return commands.Receipt{}, err
	}
	// Preserve the dispatch ID on later errors: the caller must not
	// mistake failure to observe a claimed command for a rejected launch.
	claimed := commands.Receipt{ID: st.ID}
	if st.Mode == "" {
		if err == nil && !st.Done() && st.Problem != commands.OutcomeUnknown && wait > 0 {
			_, err = s.jobs.Wait(ctx, st.ID, wait)
		}
		mode := commands.WaitElapsed
		switch {
		case ctx.Err() != nil:
			mode = commands.Interrupted
		case err != nil:
			return claimed, err
		case wait == 0:
			mode = commands.Immediate
		}
		st, err = s.jobs.ResolveTool(st.ID, mode)
		if err != nil {
			return claimed, err
		}
	}
	if st.Background() {
		return s.jobs.Running(ctx, st), nil
	}
	return s.jobs.Finished(ctx, st), nil
}
