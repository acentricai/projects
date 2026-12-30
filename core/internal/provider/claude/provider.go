// Package claude runs application tools inside native Claude Agent SDK turns.
package claude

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
	"runtime"
	"strings"

	"github.com/acentricai/projects/core/internal/provider"
	"github.com/acentricai/projects/core/internal/provider/internal/checkpoint"
	"github.com/acentricai/projects/core/internal/provider/internal/contextusage"
	"github.com/acentricai/projects/core/internal/provider/internal/lifecycle"
	"github.com/acentricai/projects/core/internal/provider/internal/session"
	"github.com/acentricai/projects/core/internal/provider/internal/turn"
)

var (
	ErrProfileBusy   = provider.ErrProfileBusy
	ErrLogin         = provider.ErrLogin
	ErrSessionLost   = provider.ErrSessionLost
	ErrConfigChanged = provider.ErrConfigChanged
	ErrClosed        = provider.ErrClosed
	ErrIsolation     = fmt.Errorf("claude: unexpected native session or tool configuration: %w", provider.ErrIsolation)
	ErrWorkerLost    = fmt.Errorf("claude: %w", provider.ErrWorkerLost)
	ErrTurn          = errors.New("claude: native turn failed")
)

type Options struct {
	Runtime provider.RuntimeOptions
	provider.Profile
	SDKDir   string // Directory containing host.mjs and node_modules. Defaults to this package.
	NodePath string // Defaults to node on PATH.
}

type Provider struct {
	managed                        *lifecycle.Sessions
	account, home, node, cli, host string
	env                            []string
	fixture                        bool
	sessions                       *session.Store
}

var _ provider.Subscription = (*Provider)(nil)

const sdkVersion = "0.3.355"

// New checks the pinned installation and subscription before accepting turns.
func New(ctx context.Context, o Options) (*Provider, error) { return open(ctx, o, "") }

func open(ctx context.Context, o Options, fixtureURL string) (*Provider, error) {
	p, err := setupProvider(ctx, o, fixtureURL)
	if err != nil {
		return nil, err
	}
	p.sessions, err = session.Open(ctx, p.home, filepath.Dir(p.work()), o.AccountID, o.Runtime, p.identity)
	if err != nil {
		return nil, err
	}
	p.managed = p.sessions.Sessions(p, validateTarget)
	return p, nil
}

func setupProvider(ctx context.Context, o Options, fixtureURL string) (*Provider, error) {
	if err := lifecycle.Validate(o.Runtime); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := o.Profile.Validate(); err != nil {
		return nil, err
	}
	if o.SDKDir == "" {
		_, file, _, _ := runtime.Caller(0)
		o.SDKDir = filepath.Dir(file)
	}
	dir, err := filepath.Abs(o.SDKDir)
	if err != nil {
		return nil, err
	}
	node, err := exec.LookPath(cmp.Or(o.NodePath, "node"))
	if err != nil {
		return nil, err
	}
	node, err = filepath.Abs(node)
	if err != nil {
		return nil, err
	}
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	sdk := filepath.Join(dir, "node_modules", "@anthropic-ai", "claude-agent-sdk")
	native := sdk + "-" + runtime.GOOS + "-" + arch
	for _, pkg := range []string{sdk, native} {
		var meta struct{ Version string }
		b, err := os.ReadFile(filepath.Join(pkg, "package.json"))
		if err != nil || json.Unmarshal(b, &meta) != nil || meta.Version != sdkVersion {
			return nil, errors.New("claude: install Agent SDK " + sdkVersion + " and its native binary with make claude-install")
		}
	}
	home, err := filepath.EvalSymlinks(o.Home)
	if err != nil {
		return nil, err
	}
	user, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	if home == user || home == filepath.Join(user, ".claude") || home == "/" {
		return nil, ErrIsolation
	}
	p := &Provider{
		account: o.AccountID, home: home,
		node: node, cli: filepath.Join(native, "claude"), host: filepath.Join(dir, "host.mjs"),
		fixture: fixtureURL != "",
	}
	if _, err := os.Stat(p.host); err != nil {
		return nil, err
	}
	for _, key := range []string{"PATH", "LANG", "TMPDIR", "USER", "LOGNAME", "SHELL"} {
		if v, ok := os.LookupEnv(key); ok {
			p.env = append(p.env, key+"="+v)
		}
	}
	p.env = append(p.env, "BROWSER=true", "DISABLE_AUTOUPDATER=1", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "ENABLE_TOOL_SEARCH=false")
	if o.Mode == provider.ProfileDevice && !p.fixture {
		p.env = append(p.env, "HOME="+user)
	} else {
		// macOS resolves the login Keychain relative to HOME. Use the
		// user's actual home there, but scope both Claude's files and
		// its Keychain service name to this managed profile.
		processHome := home
		if runtime.GOOS == "darwin" && !p.fixture {
			processHome = user
		}
		p.env = append(p.env, "HOME="+processHome, "CLAUDE_CONFIG_DIR="+home, "CLAUDE_SECURESTORAGE_CONFIG_DIR="+home)
	}
	if p.fixture {
		p.env = append(p.env, "ANTHROPIC_BASE_URL="+fixtureURL, "ANTHROPIC_API_KEY=fixture")
	}
	return p, nil
}

func (p *Provider) identity(ctx context.Context) (string, error) {
	if p.fixture {
		return session.Digest("fixture\x00" + p.account), nil
	}
	_, owner, err := p.readAccount(ctx)
	return owner, err
}

func (p *Provider) work() string { return filepath.Join(p.home, ".provider-sdk-claude", "work") }

// Reserve ten characters for the mcp__app__ prefix.
var toolName = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,54}$`)

func validateTarget(r provider.Request) error {
	if r.Settings.Persistent || r.Settings.Verbosity != "" {
		return provider.ErrUnsupported
	}
	w := r.Compaction.ClaudeAutoCompactWindow
	if r.Compaction.CodexAutoCompactAt != 0 || w != 0 && (w < 100000 || w > 1<<53-1) {
		return fmt.Errorf("claude: invalid compaction settings: %w", provider.ErrInvalidRequest)
	}
	for _, t := range r.Tools {
		if !toolName.MatchString(t.Name) {
			return fmt.Errorf("%w: invalid Claude tool name", provider.ErrInvalidRequest)
		}
	}
	return nil
}

func (p *Provider) PrepareHandoff(r provider.Request, h provider.History, opts provider.HandoffOptions) (*provider.Handoff, error) {
	if err := validateTarget(r); err != nil {
		return nil, err
	}
	return p.sessions.Target("claude").Prepare(r, h, opts)
}

func (p *Provider) PrepareReturn(ctx context.Context, r provider.Request, h provider.History, opts provider.HandoffOptions) (*provider.Handoff, error) {
	if err := validateTarget(r); err != nil {
		return nil, err
	}
	return p.sessions.Target("claude").Return(ctx, p, r, h, opts)
}

// Run sends new input only. The same account, model, instructions and
// ordered tools must be supplied on every turn of a session.
func (p *Provider) Run(ctx context.Context, r provider.Request, h provider.Handlers) (provider.Result, error) {
	if err := validateTarget(r); err != nil {
		return provider.Result{}, err
	}
	if err := p.sessions.Target("claude").Check(r); err != nil {
		return provider.Result{}, err
	}
	bridge, err := turn.New(r, h)
	if err != nil {
		return provider.Result{}, err
	}
	return p.sessions.Run(ctx, r, bridge, func(ctx context.Context, b session.Checkpoint, begin *session.Begin) (session.Checkpoint, provider.Result, error) {
		native := b.Session
		if native == "" {
			native = checkpoint.UUID()
		}
		prompt := checkpoint.UUID()
		// Managed sessions wait for native settings validation before arming.
		if r.ConfigRevision == 0 {
			if err := begin.Start(native, prompt); err != nil {
				return b, provider.Result{}, err
			}
		}
		r.Layout = session.PromptLayout(r)
		r.Input = session.Prompt(r)
		reply, err := p.run(ctx, request{Summary: b.Summary, begin: begin, Request: r, NativeID: native, PromptID: prompt, Resume: b.Session, Last: b.Last}, bridge)
		if err != nil {
			return b, provider.Result{}, err
		}
		if reply.Compacted {
			reply.Usage = compactUsage(reply.Totals, b)
		}
		measurement := reply.Context
		answer, err := bridge.Finish(ctx, provider.Result{
			Text: reply.Text, Usage: reply.Usage, EffectiveSettings: reply.EffectiveSettings,
			Context: contextusage.Snapshot(provider.ContextSessionEstimate, measurement.Used, measurement.Window, measurement.Threshold),
		})
		return session.Checkpoint{Session: reply.Session, Last: reply.Last, Totals: reply.Totals}, answer, err
	})
}

// On a compaction boundary only the native cumulative counters cover
// both the main loop and summarization. Never attribute old usage to a run.
func compactUsage(total *provider.Usage, b session.Checkpoint) *provider.Usage {
	if total == nil {
		return nil
	}
	if b.Session == "" {
		return total
	}
	if b.Totals == nil {
		return nil
	}
	delta := func(now, then *int64) *int64 {
		if now == nil || then == nil || *now < *then {
			return nil
		}
		return new(*now - *then)
	}
	return &provider.Usage{
		InputTokens:       delta(total.InputTokens, b.Totals.InputTokens),
		CachedInputTokens: delta(total.CachedInputTokens, b.Totals.CachedInputTokens),
		CacheWriteTokens:  delta(total.CacheWriteTokens, b.Totals.CacheWriteTokens),
		OutputTokens:      delta(total.OutputTokens, b.Totals.OutputTokens),
	}
}

var _ provider.Compactor = (*Provider)(nil)

func (p *Provider) Compact(ctx context.Context, req provider.CompactRequest) (provider.CompactResult, error) {
	if err := validateTarget(req.Config); err != nil {
		return provider.CompactResult{}, err
	}
	return p.sessions.Compact(ctx, req, func(ctx context.Context, b session.Checkpoint) (session.Checkpoint, provider.CompactResult, error) {
		e, err := p.run(ctx, request{Request: req.Config, Resume: b.Session, Last: b.Last, Summary: b.Summary, PromptID: checkpoint.UUID(), Compact: true, notify: req.OnCompaction}, nil)
		c := e.Context
		return session.Checkpoint{Session: e.Session, Last: e.Last, Summary: true, Totals: e.Usage}, provider.CompactResult{
			Usage: e.Usage, Context: contextusage.Snapshot(provider.ContextSessionEstimate, c.Used, c.Window, c.Threshold),
		}, err
	})
}

// Rollback forks at the last committed answer, discarding the interrupted turn
// from future context. Reconcile external effects first. This never runs a model.
func (p *Provider) Rollback(ctx context.Context, account, id string) error {
	return p.sessions.Rollback(ctx, account, id, func(ctx context.Context, b session.Checkpoint) (session.Checkpoint, error) {
		reply, err := p.run(ctx, request{Resume: b.Session, Last: b.Last, Summary: b.Summary, Rollback: true}, nil)
		return session.Checkpoint{Session: reply.Session, Last: reply.Last, Summary: b.Summary}, err
	})
}

var _ provider.Steering = (*Provider)(nil)

func (p *Provider) Steer(ctx context.Context, r provider.SteerRequest) (provider.SteerReceipt, error) {
	return p.sessions.Steer(ctx, r)
}

// Close waits for handlers to return. Call it outside callbacks.
func (p *Provider) Close() error { return p.sessions.Close() }

func (p *Provider) Stats() provider.RuntimeStats { return p.sessions.Stats() }

func (p *Provider) SessionStatus(ctx context.Context, id string) (provider.SessionStatus, error) {
	return p.sessions.SessionStatus(ctx, id)
}

func (p *Provider) Shutdown(ctx context.Context) error { return p.sessions.Shutdown(ctx) }

// CreateSession saves a new configuration. The first Run opens native history.
func (p *Provider) CreateSession(ctx context.Context, config provider.SessionConfig) (provider.Session, error) {
	// Resolve native aliases once. A future change to "default" must not
	// silently retarget an existing conversation after a restart.
	if !p.fixture && config.Model != "" && !strings.HasPrefix(config.Model, "claude-") {
		models, err := p.Models(ctx)
		if err != nil {
			return nil, err
		}
		m, ok := models.Find(config.Model)
		if !ok || m.ResolvedID == "" {
			return nil, provider.ErrModel
		}
		config.Model = m.ResolvedID
	}
	return p.managed.CreateSession(ctx, config)
}

// OpenSession returns a handle to a previously created SDK-managed session.
func (p *Provider) OpenSession(ctx context.Context, id string) (provider.Session, error) {
	return p.managed.OpenSession(ctx, id)
}
