package resources

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/team"
)

const (
	maxData = 16 << 20
	MaxWire = 24 << 20
)

var (
	ErrInvalid     = problem.Invalid.Errorf("invalid resource configuration or arguments")
	ErrMissing     = problem.NotFound.Errorf("resource or project member unavailable")
	ErrConflict    = problem.Conflict.Errorf("resource name taken or revision changed")
	ErrUnavailable = problem.Unavailable.Errorf("resource unavailable")
	ErrAuth        = problem.Denied.Errorf("resource authentication rejected")
	ErrResponse    = problem.Unavailable.Errorf("invalid resource response")
	ErrDenied      = problem.Denied.Errorf("resource access denied")
)

// Result is a process exit, including a nonzero exit, not a transport error.
type Result struct {
	ExitCode       int
	Stdout, Stderr []byte
}

type Tool struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
	Args    string `json:"args,omitempty"`
	Details string `json:"details,omitempty"`
	Stdin   bool   `json:"stdin"`
}

type catalog struct {
	Tools []Tool `json:"tools"`
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

func validText(s string, n int, multiline bool) bool {
	if len(s) > n || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\t')) {
			return false
		}
	}
	return true
}

func (c catalog) valid() bool {
	if c.Tools == nil || len(c.Tools) > 1024 {
		return false
	}
	seen := map[string]bool{}
	for _, t := range c.Tools {
		if !namePattern.MatchString(t.Name) || seen[t.Name] || strings.TrimSpace(t.Summary) == "" ||
			!validText(t.Summary, 1024, false) || !validText(t.Args, 4096, false) || !validText(t.Details, 64<<10, true) {
			return false
		}
		seen[t.Name] = true
	}
	return true
}

type caller struct {
	ProjectID id.Project `json:"project_id"`
	MemberID  id.Member  `json:"member_id,omitempty"`
	AgentID   id.Agent   `json:"agent_id,omitempty"`
	Role      team.Role  `json:"role"`
}

type call struct {
	ID         string      `json:"id"`
	ResourceID id.Resource `json:"resource_id"`
	Caller     caller      `json:"caller"`
	GrantID    string      `json:"grant_id,omitempty"`
	Tool       string      `json:"tool"`
	Args       []string    `json:"args"`
	// A missing stdin and an explicitly empty stream are different.
	Stdin       *string `json:"stdin,omitempty"`
	StdinBase64 []byte  `json:"stdin_base64,omitempty"`
}

type result struct {
	ExitCode     *int    `json:"exit_code"`
	Stdout       *string `json:"stdout"`
	Stderr       *string `json:"stderr"`
	StdoutBase64 []byte  `json:"stdout_base64"`
	StderrBase64 []byte  `json:"stderr_base64"`
}

func stream(text *string, data []byte) ([]byte, error) {
	if text == nil {
		return data, nil
	}
	if data != nil {
		return nil, ErrResponse
	}
	return []byte(*text), nil
}

func (r result) decode() (Result, error) {
	var out Result
	if r.ExitCode == nil {
		return out, ErrResponse
	}
	out.ExitCode = *r.ExitCode
	var err error
	if out.Stdout, err = stream(r.Stdout, r.StdoutBase64); err != nil {
		return Result{}, err
	}
	if out.Stderr, err = stream(r.Stderr, r.StderrBase64); err != nil || out.ExitCode < 0 || out.ExitCode > 255 || len(out.Stdout)+len(out.Stderr) > maxData {
		return Result{}, ErrResponse
	}
	return out, nil
}

type revocation struct {
	ID         string      `json:"id"`
	ResourceID id.Resource `json:"resource_id"`
	ProjectID  id.Project  `json:"project_id"`
	MemberID   id.Member   `json:"member_id"`
	GrantID    string      `json:"grant_id,omitempty"`
}
