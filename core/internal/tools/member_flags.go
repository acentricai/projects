package tools

import (
	"errors"
	"flag"
	"io"
	"strings"

	"github.com/acentricai/projects/core/internal/accounts"
	"github.com/acentricai/projects/core/internal/messages"
	"github.com/acentricai/projects/core/internal/problem"
	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/internal/link"
	"github.com/acentricai/projects/internal/link/protocol"
)

var errUsage = problem.Invalid.Errorf("Invalid arguments. Check tools help.")

// flags reads the options of a command. An option that is given must not be empty.
type flags struct {
	*flag.FlagSet
	set map[string]bool
}

func newFlags() *flags {
	f := flag.NewFlagSet("", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	return &flags{f, map[string]bool{}}
}

func (f *flags) read(args []string) error {
	if f.Parse(args) != nil || f.NArg() != 0 {
		return errUsage
	}
	valid := true
	f.Visit(func(v *flag.Flag) {
		f.set[v.Name] = true
		valid = valid && strings.TrimSpace(v.Value.String()) != ""
	})
	if !valid {
		return errUsage
	}
	return nil
}

// target splits off the ID or name that a command starts with.
func target(args []string) (string, []string, error) {
	if len(args) == 0 || args[0] == "" || strings.HasPrefix(args[0], "-") {
		return "", nil, errUsage
	}
	return args[0], args[1:], nil
}

// persistent is one of the reasoning levels for agents. Only providers tell it from
// a fixed effort.
const persistent = "persistent"

// withReasoning applies the option --reasoning to a choice.
func withReasoning(c accounts.Choice, level string) accounts.Choice {
	c.Persistent, c.Reasoning = level == persistent, ""
	if !c.Persistent {
		c.Reasoning = provider.Reasoning(level)
	}
	return c
}

func reasoning(c accounts.Choice) string {
	if c.Persistent {
		return persistent
	}
	return string(c.Reasoning)
}

// refused tells an agent why nothing was done. Problems are written for agents too.
// Other errors can contain something private.
func refused(err error) protocol.Result {
	text := "The outcome is unknown. Check before you retry."
	switch _, ok := problem.Of(err); {
	case errors.Is(err, messages.ErrCapture): // With the reason, which is not for agents.
		text = messageError(err)
	case ok:
		text = err.Error()
	case errors.Is(err, link.ErrOffline):
		text = "Your Machine does not answer. Nothing was changed."
	}
	code := 1
	if errors.Is(err, errUsage) {
		code = 2
	}
	return protocol.Result{ExitCode: code, Stderr: []byte("tools: " + text + "\n")}
}
