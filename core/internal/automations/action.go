package automations

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/problem"
)

var (
	ErrInvalid   = problem.Invalid.Errorf("invalid automation")
	ErrMissing   = problem.NotFound.Errorf("automation or owner unavailable")
	ErrConflict  = problem.Conflict.Errorf("conflicting automation request")
	ErrSuspended = problem.Conflict.Errorf("automation disabled or owner archived")
)

type Action struct {
	Wake      string `json:"wake,omitempty"`
	Bash      string `json:"bash,omitempty"`
	Path      string `json:"path,omitempty"`
	TimeoutMS int64  `json:"timeout_ms,omitempty"`
}

func (a Action) kind() string {
	if a.Wake != "" {
		return "wake"
	}
	if a.Bash != "" {
		return "bash"
	}
	return "path"
}

func text(v string, n int) bool {
	return len(v) <= n && utf8.ValidString(v) && !strings.ContainsRune(v, 0) && strings.TrimSpace(v) != ""
}

func (a *Action) normalize() bool {
	if a.Wake != "" {
		return text(a.Wake, 256<<10) && a.Bash == "" && a.Path == "" && a.TimeoutMS == 0
	}
	if a.TimeoutMS < 0 || a.TimeoutMS > maxMS {
		return false
	}
	if a.TimeoutMS == 0 {
		a.TimeoutMS = (30 * time.Minute).Milliseconds()
	}
	if a.Bash != "" {
		return a.Path == "" && text(a.Bash, 96<<10)
	}
	return text(a.Path, 4096) && (strings.HasPrefix(a.Path, "~/") || strings.HasPrefix(a.Path, "/"))
}
