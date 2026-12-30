package tools

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/acentricai/projects/core/internal/id"
	"github.com/acentricai/projects/internal/link/protocol"
)

type Call struct {
	Host  id.Host
	Args  []string // everything after the command path, including any --
	Stdin []byte
}

// Command contains public help text and Core callbacks. Allowed
// checks the current grant on every discovery and every invocation. Run
// returns intentional output in Result. Go errors stay private to Core.
type Command struct {
	Path    string `json:"path"`
	Summary string `json:"summary"`
	Args    string `json:"args,omitempty"`
	Details string `json:"details,omitempty"`
	Stdin   bool   `json:"stdin"`

	// Internal operations are for installed Host helpers only. They have no
	// help entry and still require an explicit Allowed check.
	Internal bool `json:"-"`

	// HelpFor customizes the request-local copy for text and JSON discovery.
	HelpFor func(context.Context, id.Host, *Command)             `json:"-"`
	Allowed func(context.Context, id.Host) bool                  `json:"-"`
	Run     func(context.Context, Call) (protocol.Result, error) `json:"-"`

	// A dynamic group returns only its caller's visible children, with
	// full paths. The optional next token lets a group fetch only one
	// match. Resolve on each request, outside the registry lock.
	// A nil list means unavailable. An empty list is a valid group.
	Children func(context.Context, id.Host, string) ([]Command, error) `json:"-"`
}

type Registry struct {
	mu       sync.RWMutex
	commands map[string]Command
}

func New() *Registry {
	ping := Command{
		Path: "ping", Internal: true,
		Allowed: func(context.Context, id.Host) bool { return true },
		Run: func(_ context.Context, call Call) (protocol.Result, error) {
			if len(call.Args) != 0 {
				return usage("ping takes no arguments"), nil
			}
			return protocol.Result{Stdout: []byte(protocol.Pong)}, nil
		},
	}
	return &Registry{commands: map[string]Command{"ping": ping}}
}

var commandPath = regexp.MustCompile(`^[a-z][a-z0-9-]*( [a-z][a-z0-9-]*)*$`)

// Register rejects ambiguous paths so a new command cannot silently capture
// an existing command's arguments. A group consists of its visible children.
func (r *Registry) Register(cmd Command) error {
	root, _, _ := strings.Cut(cmd.Path, " ")
	if !commandPath.MatchString(cmd.Path) || root == "help" || root == "daemon" ||
		strings.TrimSpace(cmd.Summary) == "" || (cmd.Run == nil) == (cmd.Children == nil) || cmd.Allowed == nil {
		return errors.New("invalid tools command")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for path := range r.commands {
		if path == cmd.Path || strings.HasPrefix(path, cmd.Path+" ") || strings.HasPrefix(cmd.Path, path+" ") {
			return fmt.Errorf("command %q conflicts with %q", cmd.Path, path)
		}
	}
	r.commands[cmd.Path] = cmd
	return nil
}

func (r *Registry) Remove(path string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if path != "ping" {
		delete(r.commands, path)
	}
}

func usage(msg string) protocol.Result {
	return protocol.Result{ExitCode: 2, Stderr: []byte("tools: " + msg + "\n")}
}

func unavailable() protocol.Result {
	// Unknown, removed and denied commands are indistinguishable.
	return usage("unknown or unavailable command. Run 'tools help' to list available commands.")
}

// match compares whole argument tokens. Paths cannot overlap, so a match
// is either one operation plus its arguments, or the children of a group.
func (r *Registry) match(args []string) (cmd Command, rest []string, group []Command) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for path, c := range r.commands {
		parts := strings.Split(path, " ")
		n := min(len(args), len(parts))
		if !slices.Equal(args[:n], parts[:n]) {
			continue
		}
		if n == len(parts) {
			return c, args[n:], nil
		}
		if !c.Internal {
			group = append(group, c)
		}
	}
	return
}

type invocationKey struct{}

// Invocation is an opaque correlation value, never an actor or permission.
func Invocation(ctx context.Context) string {
	key, _ := ctx.Value(invocationKey{}).(string)
	return key
}

// Execute never holds the registry lock across a policy check or a handler.
// A command can call back into Core, including while Core waits on Bash.
func (r *Registry) Execute(ctx context.Context, host id.Host, req protocol.Request) (protocol.Result, error) {
	if err := ctx.Err(); err != nil {
		return protocol.Result{}, err
	}
	ctx = context.WithValue(ctx, invocationKey{}, req.Invocation)
	args, help, asJSON := helpArgs(req.Args)
	cmd, rest, group := r.match(args)
	if cmd.Internal && help || cmd.Allowed != nil && !cmd.Allowed(ctx, host) {
		return unavailable(), nil
	}
	for cmd.Children != nil {
		var next string
		if len(rest) > 0 {
			next = rest[0]
			if next == "" || strings.Contains(next, " ") {
				return unavailable(), nil
			}
		}
		children, err := cmd.Children(ctx, host, next)
		if err != nil {
			return protocol.Result{}, err
		}
		if children == nil {
			return unavailable(), nil
		}
		children = slices.DeleteFunc(slices.Clone(children), func(c Command) bool {
			return c.Internal || c.Allowed == nil || !c.Allowed(ctx, host)
		})
		if len(rest) == 0 {
			if req.Stdin != nil {
				return usage("expected a command that accepts stdin"), nil
			}
			slices.SortFunc(children, func(a, b Command) int { return strings.Compare(a.Path, b.Path) })
			return describe(ctx, host, cmd.Path, children, asJSON)
		}
		want := cmd.Path + " " + rest[0]
		i := slices.IndexFunc(children, func(c Command) bool { return c.Path == want })
		if i < 0 {
			return unavailable(), nil
		}
		cmd, rest = children[i], rest[1:]
	}
	if cmd.Run != nil {
		if help {
			if len(rest) != 0 {
				return unavailable(), nil
			}
			return describe(ctx, host, cmd.Path, []Command{cmd}, asJSON)
		}
		if req.Stdin != nil && !cmd.Stdin {
			return usage("this command does not accept stdin"), nil
		}
		if err := ctx.Err(); err != nil {
			return protocol.Result{}, err
		}
		return cmd.Run(ctx, Call{Host: host, Args: rest, Stdin: req.Stdin})
	}
	visible := slices.DeleteFunc(group, func(cmd Command) bool { return !cmd.Allowed(ctx, host) })
	if len(visible) == 0 {
		if len(args) != 0 {
			return unavailable(), nil
		}
		// Root help remains available even on a Host with no grants.
		visible = []Command{}
	}
	if req.Stdin != nil {
		return usage("expected a command that accepts stdin"), nil
	}
	slices.SortFunc(visible, func(a, b Command) int { return strings.Compare(a.Path, b.Path) })
	return describe(ctx, host, strings.Join(args, " "), visible, asJSON)
}
