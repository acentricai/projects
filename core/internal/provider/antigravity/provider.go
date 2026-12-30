// Package antigravity runs native Antigravity CLI agent turns over ACP.
package antigravity

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/adapter"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

var (
	ErrProfileBusy   = provider.ErrProfileBusy
	ErrLogin         = provider.ErrLogin
	ErrConfigChanged = provider.ErrConfigChanged
	ErrSessionLost   = provider.ErrSessionLost
	ErrClosed        = provider.ErrClosed
	ErrIsolation     = fmt.Errorf("antigravity: unexpected tool or permission request: %w", provider.ErrIsolation)
	ErrProtocol      = fmt.Errorf("antigravity: unexpected ACP response: %w", provider.ErrProtocol)
	ErrWorkerLost    = fmt.Errorf("antigravity: ACP worker stopped: %w", provider.ErrWorkerLost)
	ErrModel         = fmt.Errorf("antigravity: requested model or standard speed unavailable: %w", provider.ErrModel)
	ErrToolTimeout   = errors.New("antigravity: direct MCP call exceeded safe wait")
	ErrVersion       = errors.New("antigravity: requires agy " + provider.AntigravityVersion)
)

const agent = `---
name: projects
description: Answer requests using application tools.
mainAgent: true
subagent: false
excludeDefaultComponents: true
tools: []
---
Follow the application's instructions. Only call tools provided by the app MCP server (mcp_app_<name>). Never call manage_task, list_resources, read_resource or other native tools.
`

type Options struct {
	Runtime provider.RuntimeOptions
	provider.Profile
	BinaryPath string // Defaults to agy on PATH.
}

type Provider struct {
	managed                              *lifecycle.Sessions
	sessions                             *session.Store
	binary, version, work, home, account string
	env                                  []string
}

var _ provider.Provider = (*Provider)(nil)
var _ adapter.Adapter = (*Provider)(nil)

// New checks the installation and locks the application profile. ACP verifies
// the login when opening a native session.
func New(ctx context.Context, o Options) (provider.Provider, error) {
	p, err := open(ctx, o, provider.AntigravityVersion)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// Only the upgrade test opens a profile with a different version.
func open(ctx context.Context, o Options, version string) (*Provider, error) {
	p, err := setupProvider(ctx, o, version)
	if err != nil {
		return nil, err
	}
	p.sessions, err = session.Open(ctx, p.home, o.AccountID, o.Runtime, p.identity)
	if err != nil {
		return nil, err
	}
	agents := filepath.Join(p.work, ".agents", "agents")
	if err = os.MkdirAll(agents, 0700); err == nil {
		err = os.WriteFile(filepath.Join(agents, "projects.md"), []byte(agent), 0600)
	}
	if err != nil {
		p.Close()
		return nil, err
	}
	p.managed = p.sessions.Sessions(p, validateTarget)
	return p, nil
}

var namePattern = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,56}$`)
var commands = regexp.MustCompile(`(^|\s)/(plan|learn|usage|compact)\b`)

func setupProvider(ctx context.Context, o Options, version string) (*Provider, error) {
	if err := lifecycle.Validate(o.Runtime); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := o.Profile.Validate(); err != nil {
		return nil, err
	}
	home, err := filepath.EvalSymlinks(o.Home)
	if err != nil {
		return nil, err
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if home == user || home == "/" || home == filepath.Join(user, ".gemini") {
		return nil, ErrIsolation
	}
	binary, err := exec.LookPath(cmp.Or(o.BinaryPath, "agy"))
	if err != nil {
		return nil, err
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return nil, err
	}
	p := &Provider{work: session.Work(home), binary: binary, version: version}
	p.env = []string{"AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1", "HOME=" + home, "USERPROFILE=" + home, "BROWSER=true", "AGY_CLI_DISABLE_AUTO_UPDATE=true"}
	for _, key := range []string{"PATH", "USER", "LOGNAME", "TMPDIR", "LANG", "LC_ALL", "TZ", "SSL_CERT_FILE", "SSL_CERT_DIR"} {
		if v, ok := os.LookupEnv(key); ok {
			p.env = append(p.env, key+"="+v)
		}
	}
	p.home, p.account = home, o.AccountID
	return p, nil
}

func (p *Provider) identity(ctx context.Context) (string, error) {
	if err := p.connected(); err != nil {
		return "", err
	}
	return p.checkCLI(ctx)
}

func (p *Provider) checkCLI(ctx context.Context) (string, error) {
	check, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(check, p.binary, "--version")
	cmd.Dir, cmd.Env = p.work, p.env
	out, err := cmd.Output()
	if check.Err() != nil {
		return "", check.Err()
	}
	if err != nil || strings.TrimSpace(string(out)) != p.version {
		return "", ErrVersion
	}
	// ACP provides a tier but no stable account identity. Bind to the
	// application label and login location, without reading OAuth secrets.
	return session.Digest(p.account + "\x00" + p.home), nil
}

func validateTarget(r adapter.Request) error {
	if r.Settings.Persistent || r.Settings.Verbosity != "" {
		return provider.ErrUnsupported
	}
	if r.Compaction != (provider.CompactionSettings{}) {
		return fmt.Errorf("antigravity: compaction is provider managed: %w", provider.ErrInvalidRequest)
	}
	if commands.MatchString(r.Input) {
		return fmt.Errorf("antigravity: ACP command in user input: %w", provider.ErrInvalidRequest)
	}
	for _, tool := range r.Tools {
		if !namePattern.MatchString(tool.Name) || !validSchema(tool.InputSchema) {
			return fmt.Errorf("antigravity: invalid tool declaration: %w", provider.ErrInvalidRequest)
		}
	}
	return nil
}

// agy drops a simple object tool at discovery if it requires an undeclared
// field. Report this before saving a session, not as a missing tool mid-turn.
func validSchema(raw json.RawMessage) bool {
	var s struct {
		Type                 string
		Properties           map[string]json.RawMessage
		Required             []string
		Ref                  string `json:"$ref"`
		AllOf, AnyOf, OneOf  []json.RawMessage
		AdditionalProperties json.RawMessage
	}
	if json.Unmarshal(raw, &s) != nil || s.Type != "object" || s.Properties["toolSummary"] != nil {
		return false
	}
	// Composition and explicitly open objects can supply the other fields.
	extra := s.AdditionalProperties
	if s.Ref != "" || len(s.AllOf)+len(s.AnyOf)+len(s.OneOf) > 0 || string(extra) == "true" || (len(extra) > 0 && extra[0] == '{') {
		return true
	}
	for _, name := range s.Required {
		if v := s.Properties[name]; v == nil || string(v) == "null" {
			return false
		}
	}
	return true
}

func (p *Provider) PrepareHandoff(r adapter.Request, h provider.History, opts provider.HandoffOptions) (*provider.Handoff, error) {
	if err := validateTarget(r); err != nil {
		return nil, err
	}
	return p.sessions.Target("antigravity").Prepare(r, h, opts)
}

func (p *Provider) PrepareReturn(ctx context.Context, r adapter.Request, h provider.History, opts provider.HandoffOptions) (*provider.Handoff, error) {
	if err := validateTarget(r); err != nil {
		return nil, err
	}
	return p.sessions.Target("antigravity").Return(ctx, p, r, h, opts)
}

// Run drives one prompt through every application tool and native follow-up.
func (p *Provider) Run(ctx context.Context, r adapter.Request, h provider.Handlers) (provider.Result, error) {
	if err := validateTarget(r); err != nil {
		return provider.Result{}, err
	}
	if err := p.sessions.Target("antigravity").Check(r); err != nil {
		return provider.Result{}, err
	}
	bridge, err := turn.New(r, h)
	if err != nil {
		return provider.Result{}, err
	}
	return p.sessions.Run(ctx, r, bridge, func(ctx context.Context, b session.Checkpoint, begin *session.Begin) (session.Checkpoint, provider.Result, error) {
		next, answer, err := p.execute(ctx, r, b, bridge, begin)
		if err != nil {
			return b, provider.Result{}, err
		}
		answer, err = bridge.Finish(ctx, answer)
		return next, answer, err
	})
}

// Rollback forks through the last committed assistant message. Reconcile
// external effects before discarding an interrupted turn.
func (p *Provider) Rollback(ctx context.Context, id string) error {
	return p.sessions.Rollback(ctx, id, func(ctx context.Context, b session.Checkpoint) (session.Checkpoint, error) {
		next, _, err := p.execute(ctx, adapter.Request{}, b, nil, nil)
		return next, err
	})
}

func (p *Provider) Steer(ctx context.Context, r provider.SteerRequest) (provider.SteerReceipt, error) {
	if commands.MatchString(r.Text) {
		return provider.SteerReceipt{AttemptID: r.Run.AttemptID, MessageID: r.MessageID, State: provider.SteerUnsent}, provider.ErrInvalidRequest
	}
	return p.sessions.Steer(ctx, r)
}

func (p *Provider) Close() error { return p.sessions.Close() }

func (p *Provider) Stats() provider.RuntimeStats { return p.sessions.Stats() }

func (p *Provider) SessionStatus(ctx context.Context, id string) (provider.SessionStatus, error) {
	return p.sessions.SessionStatus(ctx, id)
}

func (p *Provider) Shutdown(ctx context.Context) error { return p.sessions.Shutdown(ctx) }

// CreateSession saves a new configuration. The first Run opens native history.
func (p *Provider) CreateSession(ctx context.Context, config provider.SessionConfig) (provider.Session, error) {
	return p.managed.CreateSession(ctx, config)
}

// OpenSession returns a handle to a previously created SDK-managed session.
func (p *Provider) OpenSession(ctx context.Context, id string) (provider.Session, error) {
	return p.managed.OpenSession(ctx, id)
}
