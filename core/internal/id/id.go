package id

import (
	"crypto/rand"
	"strings"

	"github.com/acentricai/projects/core/internal/problem"
)

type (
	Account    string
	Agent      string // Every agent, including the first agent of a member.
	Attachment string
	Automation string
	Command    string
	Firing     string
	Host       string // An enrolled Host program.
	Input      string
	Machine    string
	Member     string
	Message    string
	Project    string
	Resource   string
	Run        string // One turn of an agent.
	Template   string
)

func (Account) Prefix() string    { return "a-" }
func (Agent) Prefix() string      { return "ag-" }
func (Attachment) Prefix() string { return "att-" }
func (Automation) Prefix() string { return "au-" }
func (Command) Prefix() string    { return "cmd-" }
func (Firing) Prefix() string     { return "fire-" }
func (Host) Prefix() string       { return "h-" }
func (Input) Prefix() string      { return "in-" }
func (Machine) Prefix() string    { return "m-" }
func (Member) Prefix() string     { return "mb-" }
func (Message) Prefix() string    { return "msg-" }
func (Project) Prefix() string    { return "pr-" }
func (Resource) Prefix() string   { return "rs-" }
func (Run) Prefix() string        { return "run-" }
func (Template) Prefix() string   { return "tp-" }

// Kind is any of the types above.
type Kind interface {
	~string
	Prefix() string
}

// New returns a random ID that cannot be guessed.
func New[T Kind]() T {
	var zero T
	return T(zero.Prefix() + strings.ToLower(rand.Text()))
}

// Parse checks an ID that came from outside. It does not say that the object exists.
func Parse[T Kind](s string) (T, error) {
	var zero T
	rest, ok := strings.CutPrefix(s, zero.Prefix())
	if !ok || len(rest) != 26 || strings.Trim(rest, "abcdefghijklmnopqrstuvwxyz234567") != "" {
		return "", problem.Invalid.Errorf("not an ID of the form %s…", zero.Prefix())
	}
	return T(s), nil
}
